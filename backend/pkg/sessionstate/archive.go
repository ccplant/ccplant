package sessionstate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

const maxRestoredFileBytes = 1 << 30

// ImportedClaudeTranscriptMarker identifies a trusted archive assembled by the
// Claude JSONL import endpoint. Unlike a snapshot produced by ccplant, a local
// Claude transcript has no ccplant model-connection identity yet. The
// provisioner consumes this marker when it establishes that identity on the
// first start.
const ImportedClaudeTranscriptMarker = ".session/imported-claude-transcript"

// Pack writes the ACP state and workspace files required to resume a session.
func Pack(w io.Writer, agentType, sessionID, home, cwd string) error {
	return pack(w, agentType, sessionID, home, cwd, packOptions{workspace: true})
}

func PackConversation(w io.Writer, agentType, sessionID, home, cwd string) error {
	return pack(w, agentType, sessionID, home, cwd, packOptions{})
}

// PackClaudeTranscript writes the smallest trusted snapshot needed to resume a
// locally exported Claude conversation. Callers must validate the JSONL and
// session ID before invoking this function; the archive path itself is derived
// only from the validated session ID.
func PackClaudeTranscript(w io.Writer, sessionID string, transcript io.ReadSeeker) error {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\\`) {
		return fmt.Errorf("invalid Claude session id")
	}
	size, err := transcript.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := transcript.Seek(0, io.SeekStart); err != nil {
		return err
	}
	zw, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(2))
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	closeWithError := func(current error) error {
		if err := tw.Close(); current == nil {
			current = err
		}
		if err := zw.Close(); current == nil {
			current = err
		}
		return current
	}
	if err := addBytes(tw, "cwd/.acp-session-id", []byte(sessionID), 0o600); err != nil {
		return closeWithError(err)
	}
	if err := addBytes(tw, filepath.ToSlash(filepath.Join("home", ImportedClaudeTranscriptMarker)), []byte(sessionID), 0o600); err != nil {
		return closeWithError(err)
	}
	name := filepath.ToSlash(filepath.Join("home", ".claude", "projects", "-ccplant-import", sessionID+".jsonl"))
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, Typeflag: tar.TypeReg}); err != nil {
		return closeWithError(err)
	}
	if _, err := io.CopyN(tw, transcript, size); err != nil {
		return closeWithError(err)
	}
	return closeWithError(nil)
}

// PackVolumeRecovery saves bridge state only. The caller must first verify
// that the workspace and adapter home are on the session volume. In particular,
// never take a live file copy of the Codex SQLite database and WAL here.
func PackVolumeRecovery(w io.Writer, sessionID, home string) error {
	return pack(w, "", sessionID, home, "", packOptions{recovery: true})
}

type packOptions struct{ workspace, recovery bool }

func pack(w io.Writer, agentType, sessionID, home, cwd string, opts packOptions) (result error) {
	if sessionID == "" {
		return fmt.Errorf("ACP session id is empty")
	}
	zw, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(2))
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	defer func() {
		if err := tw.Close(); result == nil {
			result = err
		}
		if err := zw.Close(); result == nil {
			result = err
		}
	}()
	add := func(path, name string) error {
		required := opts.recovery && name == "home/.session/acp-history.jsonl"
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) && !required {
				return nil
			}
			return err
		}
		if opts.recovery && info.Size() > maxRestoredFileBytes {
			return fmt.Errorf("oversized recovery entry %q", name)
		}
		if required && (!info.Mode().IsRegular() || info.Size() == 0) {
			return fmt.Errorf("missing conversation data: %s", name)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		// Cursor files are replaced atomically. Never use the old path's
		// size to copy a newer inode.
		actual, err := f.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(actual, info) {
			return fmt.Errorf("file changed during backup: %s", name)
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(name)
		h.Mode = int64(info.Mode().Perm())
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		// A bridge event is appended with one write. Capture the prefix
		// observed at stat even if more events arrive during compression.
		if opts.recovery && strings.HasSuffix(name, ".jsonl") {
			_, err = io.CopyN(tw, f, info.Size())
		} else {
			_, err = io.Copy(tw, f)
		}
		return err
	}
	if err := add(filepath.Join(home, ".session", "model-connection.json"), "home/.session/model-connection.json"); err != nil {
		return err
	}
	if err := add(filepath.Join(home, ".session", "acp-history.jsonl"), "home/.session/acp-history.jsonl"); err != nil {
		return err
	}
	if err := add(filepath.Join(home, ".session", "acp-history.jsonl.cursors.json"), "home/.session/acp-history.jsonl.cursors.json"); err != nil {
		return err
	}
	sessionIDs := []string{sessionID}
	const forkPath = "home/.session/acp-history.jsonl.forks"
	forkDir := filepath.Join(home, ".session", "acp-history.jsonl.forks")
	forks, err := os.ReadDir(forkDir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, fork := range forks {
		id, ok := strings.CutSuffix(fork.Name(), ".id")
		parsed, parseErr := uuid.Parse(id)
		if !fork.Type().IsRegular() || !ok || parseErr != nil || parsed.String() != id {
			continue
		}
		childID, err := os.ReadFile(filepath.Join(forkDir, fork.Name()))
		if err != nil {
			return err
		}
		if len(childID) == 0 || strings.ContainsAny(string(childID), "/\\") {
			continue
		}
		if agentType == "claude-acp" || agentType == "codex-acp" {
			sessionIDs = append(sessionIDs, string(childID))
		}
		for _, suffix := range []string{".id", ".jsonl", ".jsonl.cursors.json"} {
			name := id + suffix
			if err := add(filepath.Join(forkDir, name), filepath.Join(forkPath, name)); err != nil {
				return err
			}
		}
	}
	markers, err := filepath.Glob(filepath.Join(home, ".session", "initial-message-sent-*"))
	if err != nil {
		return err
	}
	for _, marker := range markers {
		if err := add(marker, filepath.Join("home", ".session", filepath.Base(marker))); err != nil {
			return err
		}
	}
	if opts.recovery {
		return addBytes(tw, "cwd/.acp-session-id", []byte(sessionID), 0600)
	}
	if err := add(filepath.Join(cwd, ".acp-session-id"), "cwd/.acp-session-id"); err != nil {
		return err
	}
	gitSnapshot := false
	if opts.workspace {
		gitSnapshot, err = packGitWorkspace(tw, cwd, add)
		if err != nil {
			return err
		}
	}
	// Non-Git workspaces have no reproducible base, so preserve them in full.
	if opts.workspace && !gitSnapshot {
		if err := filepath.Walk(cwd, func(path string, info os.FileInfo, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if info.IsDir() || !info.Mode().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(cwd, path)
			if err != nil {
				return err
			}
			if rel == ".acp-session-id" {
				return nil
			}
			if excludedUntrackedPath(rel) {
				return nil
			}
			return add(path, filepath.Join("cwd", rel))
		}); err != nil {
			return err
		}
	}
	var root string
	switch agentType {
	case "claude-acp":
		root = filepath.Join(home, ".claude", "projects")
	case "codex-acp":
		root = filepath.Join(home, ".codex", "sessions")
	case "pi":
		root = filepath.Join(home, ".pi", "agent", "sessions")
	default:
		return fmt.Errorf("unsupported ACP agent type %q", agentType)
	}
	err = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		name := info.Name()
		matchesSession := func(id string) bool {
			if agentType == "claude-acp" {
				return name == id+".jsonl" || strings.Contains(filepath.ToSlash(path), "/"+id+"/")
			}
			return strings.HasSuffix(name, ".jsonl") && strings.Contains(name, id)
		}
		if !slices.ContainsFunc(sessionIDs, matchesSession) {
			return nil
		}
		rel, err := filepath.Rel(home, path)
		if err != nil {
			return err
		}
		return add(path, filepath.Join("home", rel))
	})
	if err != nil {
		return err
	}
	if agentType == "codex-acp" {
		// Current Codex app-server resolves thread/resume through its local index.
		// Keep the SQLite database and WAL pair together with the rollout.
		codexHome := filepath.Join(home, ".codex")
		entries, readErr := os.ReadDir(codexHome)
		if readErr != nil && !os.IsNotExist(readErr) {
			return readErr
		}
		for _, entry := range entries {
			name := entry.Name()
			if name != "session_index.jsonl" && (!strings.HasPrefix(name, "state_") || !strings.Contains(name, ".sqlite")) {
				continue
			}
			if err := add(filepath.Join(codexHome, name), filepath.Join("home", ".codex", name)); err != nil {
				return err
			}
		}
	}
	return nil
}

type gitManifest struct {
	Version int    `json:"version"`
	Base    string `json:"base"`
	Branch  string `json:"branch,omitempty"`
}

func gitOutput(cwd string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", cwd}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func addBytes(tw *tar.Writer, name string, data []byte, mode int64) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// packGitWorkspace stores only changes relative to Git's content-addressed
// HEAD. The repository clone supplies unchanged objects during restore.
func packGitWorkspace(tw *tar.Writer, cwd string, add func(string, string) error) (bool, error) {
	if info, err := os.Stat(filepath.Join(cwd, ".git")); err != nil || !info.IsDir() {
		return false, nil
	}
	base, err := gitOutput(cwd, "rev-parse", "HEAD")
	if err != nil {
		return false, nil
	}
	branch, _ := gitOutput(cwd, "symbolic-ref", "--quiet", "--short", "HEAD")
	manifest, err := json.Marshal(gitManifest{Version: 1, Base: strings.TrimSpace(string(base)), Branch: strings.TrimSpace(string(branch))})
	if err != nil {
		return false, err
	}
	if err := addBytes(tw, "git/manifest.json", manifest, 0o600); err != nil {
		return false, err
	}
	staged, err := gitOutput(cwd, "diff", "--cached", "--binary", "--full-index", "HEAD")
	if err != nil {
		return false, err
	}
	worktree, err := gitOutput(cwd, "diff", "--binary", "--full-index", "HEAD")
	if err != nil {
		return false, err
	}
	if err := addBytes(tw, "git/staged.patch", staged, 0o600); err != nil {
		return false, err
	}
	if err := addBytes(tw, "git/worktree.patch", worktree, 0o600); err != nil {
		return false, err
	}
	untracked, err := gitOutput(cwd, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return false, err
	}
	for _, raw := range bytes.Split(untracked, []byte{0}) {
		rel := string(raw)
		if rel == "" || rel == ".acp-session-id" || excludedUntrackedPath(rel) {
			continue
		}
		if err := add(filepath.Join(cwd, filepath.FromSlash(rel)), filepath.Join("cwd", filepath.FromSlash(rel))); err != nil {
			return false, err
		}
	}
	return true, nil
}

func excludedUntrackedPath(path string) bool {
	if filepath.ToSlash(path) == ".agentapi/session-state.tar.zst" || filepath.ToSlash(path) == ".agentapi/workspace-restored" || strings.HasPrefix(filepath.ToSlash(path), ".agentapi/.session-state-") {
		return true
	}
	excluded := map[string]bool{
		"node_modules": true, ".cache": true, ".venv": true, "venv": true,
		"dist": true, "build": true, "target": true, ".next": true,
		".turbo": true, ".pytest_cache": true, "__pycache__": true, "coverage": true,
	}
	for _, component := range strings.Split(filepath.ToSlash(path), "/") {
		if excluded[component] {
			return true
		}
	}
	return false
}

// Unpack restores a trusted backend snapshot without permitting path traversal.
func Unpack(r io.Reader, home, cwd string) error {
	return unpack(r, home, cwd, unpackOptions{})
}

func UnpackMissing(r io.Reader, home, cwd string) error {
	return unpack(r, home, cwd, unpackOptions{keepWorkspace: true})
}

func openArchive(r io.Reader) (io.ReadCloser, error) {
	buffered := newMagicReader(r)
	if bytes.Equal(buffered.magic, []byte{0x1f, 0x8b}) {
		return gzip.NewReader(buffered)
	}
	zr, err := zstd.NewReader(buffered)
	if err != nil {
		return nil, err
	}
	return zr.IOReadCloser(), nil
}

type unpackOptions struct{ keepWorkspace, skipConversation bool }

func unpack(r io.Reader, home, cwd string, opts unpackOptions) error {
	keepWorkspace := opts.keepWorkspace
	archiveReader, err := openArchive(r)
	if err != nil {
		return err
	}
	defer func() { _ = archiveReader.Close() }()
	tr := tar.NewReader(archiveReader)
	var manifest *gitManifest
	var stagedPatch, worktreePatch []byte
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if manifest != nil {
				return restoreGitWorkspace(cwd, *manifest, stagedPatch, worktreePatch)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("unsupported archive entry %q", h.Name)
		}
		clean := filepath.Clean(filepath.FromSlash(h.Name))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe archive entry %q", h.Name)
		}
		if clean == filepath.FromSlash("git/manifest.json") || clean == filepath.FromSlash("git/staged.patch") || clean == filepath.FromSlash("git/worktree.patch") {
			if keepWorkspace {
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(tr, maxRestoredFileBytes+1))
			if readErr != nil || len(data) > maxRestoredFileBytes {
				return fmt.Errorf("invalid git snapshot entry %q", h.Name)
			}
			switch clean {
			case filepath.FromSlash("git/manifest.json"):
				var value gitManifest
				if err := json.Unmarshal(data, &value); err != nil {
					return err
				}
				manifest = &value
			case filepath.FromSlash("git/staged.patch"):
				stagedPatch = data
			case filepath.FromSlash("git/worktree.patch"):
				worktreePatch = data
			}
			continue
		}
		if opts.skipConversation && clean != "home/.session/model-connection.json" && !strings.HasPrefix(clean, "home/.session/initial-message-sent-") {
			continue
		}
		var target string
		switch {
		case strings.HasPrefix(clean, "cwd"+string(filepath.Separator)):
			target = filepath.Join(cwd, strings.TrimPrefix(clean, "cwd"+string(filepath.Separator)))
		case strings.HasPrefix(clean, "home"+string(filepath.Separator)):
			target = filepath.Join(home, strings.TrimPrefix(clean, "home"+string(filepath.Separator)))
		default:
			return fmt.Errorf("unexpected archive entry %q", h.Name)
		}
		if keepWorkspace && strings.HasPrefix(clean, "cwd"+string(filepath.Separator)) && clean != filepath.Join("cwd", ".acp-session-id") {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		flags := os.O_CREATE | os.O_TRUNC | os.O_WRONLY
		if keepWorkspace {
			flags = os.O_CREATE | os.O_EXCL | os.O_WRONLY
		}
		f, err := os.OpenFile(target, flags, 0o600)
		if keepWorkspace && os.IsExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, io.LimitReader(tr, maxRestoredFileBytes))
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if err := os.Chmod(target, os.FileMode(h.Mode)&0o777); err != nil {
			return err
		}
	}
}

type magicReader struct {
	magic []byte
	r     io.Reader
}

func newMagicReader(r io.Reader) *magicReader {
	magic := make([]byte, 2)
	n, _ := io.ReadFull(r, magic)
	magic = magic[:n]
	return &magicReader{magic: magic, r: io.MultiReader(bytes.NewReader(magic), r)}
}
func (r *magicReader) Read(p []byte) (int, error) { return r.r.Read(p) }

func restoreGitWorkspace(cwd string, manifest gitManifest, staged, worktree []byte) error {
	if manifest.Version != 1 || manifest.Base == "" {
		return fmt.Errorf("unsupported git snapshot manifest")
	}
	if _, err := os.Stat(filepath.Join(cwd, ".git")); err != nil {
		return fmt.Errorf("git workspace base is unavailable: %w", err)
	}
	if err := runGit(cwd, nil, "fetch", "--depth=1", "origin", manifest.Base); err != nil {
		// The shallow clone often already contains the exact object.
		if _, checkErr := gitOutput(cwd, "cat-file", "-e", manifest.Base+"^{commit}"); checkErr != nil {
			return err
		}
	}
	if err := runGit(cwd, nil, "checkout", "--force", "--detach", manifest.Base); err != nil {
		return err
	}
	if manifest.Branch != "" {
		if err := runGit(cwd, nil, "check-ref-format", "--branch", manifest.Branch); err != nil {
			return fmt.Errorf("invalid git snapshot branch %q: %w", manifest.Branch, err)
		}
		// Recreate the local branch at the captured commit. This also handles
		// branches whose tip only existed in the suspended workspace.
		if err := runGit(cwd, nil, "checkout", "--force", "-B", manifest.Branch, manifest.Base); err != nil {
			return err
		}
	}
	if len(staged) > 0 {
		if err := runGit(cwd, staged, "apply", "--cached", "--binary", "-"); err != nil {
			return err
		}
	}
	if len(worktree) > 0 {
		if err := runGit(cwd, worktree, "apply", "--binary", "-"); err != nil {
			return err
		}
	}
	return nil
}

func runGit(cwd string, stdin []byte, args ...string) error {
	cmd := exec.Command("git", append([]string{"-C", cwd}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
