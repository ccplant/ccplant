package sessionstate

import (
	"archive/tar"
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxSessionIDBytes = 1024

// ReadSessionID reads the workspace marker without following symlinks or
// blocking on a pipe in a repository writable by the executor.
func ReadSessionID(cwd string) (string, error) {
	return readSessionMarker(filepath.Join(cwd, ".acp-session-id"))
}

func readSessionMarker(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("invalid ACP session marker")
	}
	return readMarker(f)
}

// Keep this evidence on the PVC outside the backup. Restoring an older
// checkpoint must never bring back a marker cleared by the first prompt.
func UnpromptedCodexPath(volume string) string {
	return filepath.Join(filepath.Dir(volume), ".session-state-unprompted-codex")
}

// Codex creates the rollout on the first turn. Only a matching, positive
// indication from session/new can justify falling back to a new thread.
func UnpromptedCodex(volume, home, cwd string) bool {
	if volume == "" {
		return false
	}
	id, err := readSessionMarker(UnpromptedCodexPath(volume))
	if err != nil || id == "" {
		return false
	}
	live, err := ReadSessionID(cwd)
	if err != nil || live != id {
		return false
	}
	if !onlyStartupEvents(filepath.Join(home, ".session", "acp-history.jsonl")) {
		return false
	}
	found, err := HasTranscript(home, "codex-acp", id)
	return err == nil && !found
}

// A new thread can publish commands and model settings before any user
// input. These events can span multiple unused thread IDs after repeated
// pod replacements. Unknown, damaged or oversized events require resume.
func onlyStartupEvents(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return os.IsNotExist(err)
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var event struct {
			Method string
			Params struct {
				SessionID string
				Update    struct{ SessionUpdate string }
			}
		}
		if json.Unmarshal(lines.Bytes(), &event) != nil || event.Method != "session/update" || event.Params.SessionID == "" {
			return false
		}
		switch event.Params.Update.SessionUpdate {
		case "available_commands_update", "config_option_update", "current_mode_update":
		default:
			return false
		}
	}
	return lines.Err() == nil
}

func readMarker(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxSessionIDBytes+1))
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if len(data) > maxSessionIDBytes || id == "." || id == ".." || strings.ContainsAny(id, "/\\\r\n\x00") {
		return "", fmt.Errorf("invalid ACP session ID")
	}
	return id, nil
}

// HasTranscript checks for a primary rollout, not just subagent files or a
// partially initialized thread. Both supported adapters persist JSONL.
func HasTranscript(home, agentType, sessionID string) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	var root string
	switch agentType {
	case "claude-acp":
		root = filepath.Join(home, ".claude", "projects")
	case "codex-acp":
		root = filepath.Join(home, ".codex", "sessions")
	default:
		return false, nil
	}
	found := false
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		codexRollout := agentType == "codex-acp" && strings.HasSuffix(d.Name(), "-"+sessionID+".jsonl")
		if d.Name() != sessionID+".jsonl" && !codexRollout {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > 0 {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// UnpackVolume checks the complete archive before restoring missing files.
// A newer live thread takes precedence over an older checkpoint. In that
// case retain connection and delivery markers, never attach the old history.
func UnpackVolume(r io.ReadSeeker, home, cwd string) error {
	live, err := ReadSessionID(cwd)
	if err != nil {
		return err
	}
	saved, err := volumeArchiveID(r)
	if err != nil {
		return err
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return err
	}
	// A crash can leave a zero-length ID. O_EXCL would otherwise preserve
	// that empty file and prevent the archived ID from being restored.
	if live == "" {
		if err := os.Remove(filepath.Join(cwd, ".acp-session-id")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return unpack(r, home, cwd, unpackOptions{keepWorkspace: true, skipConversation: live != "" && live != saved})
}

func volumeArchiveID(r io.Reader) (string, error) {
	stream, err := openArchive(r)
	if err != nil {
		return "", err
	}
	defer func() { _ = stream.Close() }()
	tr := tar.NewReader(stream)
	var id string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if h.Size > maxRestoredFileBytes {
			return "", fmt.Errorf("oversized volume archive entry %q", h.Name)
		}
		if filepath.ToSlash(filepath.Clean(h.Name)) != "cwd/.acp-session-id" {
			continue
		}
		if id != "" || h.Typeflag != tar.TypeReg {
			return "", fmt.Errorf("invalid volume session marker")
		}
		id, err = readMarker(tr)
		if err != nil || id == "" {
			return "", fmt.Errorf("invalid volume session ID")
		}
	}
	// Read the compression trailer too. tar EOF alone does not verify it.
	if _, err = io.Copy(io.Discard, stream); err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("missing volume session ID")
	}
	return id, nil
}
