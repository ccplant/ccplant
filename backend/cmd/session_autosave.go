package cmd

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

func runVolumeAutosave(ctx context.Context, path string, readyAgent func() (string, <-chan struct{})) {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/home/agentapi"
	}
	var last conversationVersion
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := last.check(ctx, path, readyAgent, home); err != nil && ctx.Err() == nil {
				log.Printf("[PROVISIONER] Conversation autosave failed: %v", err)
			}
		}
	}
}

// Check the actual bind mounts. A conversation-only recovery archive would
// be incomplete on a deployment with an ephemeral adapter home.
func volumeHoldsAdapter(path, agent, home string) bool {
	var source, target string
	switch agent {
	case "claude-acp":
		source, target = "claude-projects", filepath.Join(home, ".claude", "projects")
	case "codex-acp":
		source, target = "codex", filepath.Join(home, ".codex")
	default:
		return false
	}
	a, err := os.Stat(filepath.Join(filepath.Dir(path), "persistent-home", source))
	if err != nil || !a.IsDir() {
		return false
	}
	b, err := os.Stat(target)
	return err == nil && os.SameFile(a, b)
}

type conversationVersion struct {
	id       string
	metadata [sha256.Size]byte
}

// Include independent fork updates, cursor and delivery markers. Avoid reading
// or compressing the history itself on idle ticks.
func currentConversation(home, cwd string) (conversationVersion, error) {
	id, err := sessionstate.ReadSessionID(cwd)
	if err != nil || id == "" {
		return conversationVersion{}, err
	}
	root := filepath.Join(home, ".session")
	history := filepath.Join(root, "acp-history.jsonl")
	info, err := os.Stat(history)
	if os.IsNotExist(err) {
		return conversationVersion{}, nil
	}
	if err != nil {
		return conversationVersion{}, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return conversationVersion{}, nil
	}
	hash := sha256.New()
	for _, dir := range []string{root, history + ".forks"} {
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return conversationVersion{}, err
		}
		for _, e := range entries {
			name := e.Name()
			if dir == root && name != "acp-history.jsonl" && name != "acp-history.jsonl.cursors.json" && name != "model-connection.json" && !strings.HasPrefix(name, "initial-message-sent-") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				return conversationVersion{}, err
			}
			_, _ = fmt.Fprintf(hash, "%q:%d:%d\n", name, info.Size(), info.ModTime().UnixNano())
		}
	}
	return conversationVersion{id, [sha256.Size]byte(hash.Sum(nil))}, nil
}

func (last *conversationVersion) check(ctx context.Context, path string, readyAgent func() (string, <-chan struct{}), home string) error {
	agent, generation := readyAgent()
	runtimeID := sessionStateRuntimeID()
	if runtimeID == "" || !volumeHoldsAdapter(path, agent, home) {
		return nil
	}
	ready, err := sessionRestoreCompleted(runtimeID)
	if err != nil || !ready {
		return err
	}
	cwd, err := sessionStateCWD()
	if err != nil || !volumeHoldsWorkspace(path, cwd) {
		return err
	}
	next, err := currentConversation(home, cwd)
	if err != nil || next.id == "" || next == *last {
		return err
	}
	err = publishVolumeArchive(path, func(w io.Writer) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, current := readyAgent(); current != generation || current == nil {
			return fmt.Errorf("agent no longer ready")
		}
		found, err := sessionstate.HasTranscript(home, agent, next.id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("active ACP transcript unavailable")
		}
		if err := sessionstate.PackVolumeRecovery(w, next.id, home); err != nil {
			return err
		}
		id, err := sessionstate.ReadSessionID(cwd)
		if err != nil {
			return err
		}
		if _, current := readyAgent(); id != next.id || current != generation {
			return fmt.Errorf("session changed during autosave")
		}
		return ctx.Err()
	})
	// A concurrent append will change the next tick's version. Never advance it
	// on a failed save, even when there are no more messages to trigger a retry.
	if err == nil {
		*last = next
	}
	return err
}
