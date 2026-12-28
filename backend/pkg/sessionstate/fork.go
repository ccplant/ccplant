package sessionstate

import (
	"archive/tar"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

// PromoteFork makes the selected conversation the default on restore. Git and
// workspace entries retain their snapshot-time contents.
func PromoteFork(dst io.Writer, src io.Reader, forkID string) error {
	id, err := uuid.Parse(forkID)
	if err != nil || id.String() != forkID {
		return fmt.Errorf("invalid fork ID")
	}
	zr, err := zstd.NewReader(src)
	if err != nil {
		return err
	}
	defer zr.Close()
	zw, err := zstd.NewWriter(dst, zstd.WithEncoderConcurrency(2))
	if err != nil {
		return err
	}
	defer zw.Close()
	tr, tw := tar.NewReader(zr), tar.NewWriter(zw)
	const history = "home/.session/acp-history.jsonl"
	const marker = "cwd/.acp-session-id"
	prefix := history + ".forks/" + forkID
	var child string
	var transcript bool
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch path.Clean(h.Name) {
		case marker, history, history + ".cursors.json":
			continue
		case prefix + ".id":
			if child != "" || h.Size < 1 || h.Size > 256 {
				return fmt.Errorf("invalid fork marker")
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			child = string(data)
			if strings.ContainsAny(child, "/\\\r\n") {
				return fmt.Errorf("invalid fork session ID")
			}
			if err := addBytes(tw, marker, data, 0600); err != nil {
				return err
			}
			continue
		case prefix + ".jsonl":
			h.Name = history
		case prefix + ".jsonl.cursors.json":
			h.Name = history + ".cursors.json"
		default:
			if strings.HasPrefix(h.Name, history+".forks/") {
				continue
			}
			// Pack writes the fork markers before the adapter transcripts.
			// Codex resolves fork ancestry through its SQLite index, so keep
			// the indexed rollouts, including the source conversation.
			if strings.HasPrefix(h.Name, "home/.codex/sessions/") || strings.HasPrefix(h.Name, "home/.claude/projects/") {
				if child == "" {
					return fmt.Errorf("missing fork marker")
				}
				if strings.HasSuffix(h.Name, child+".jsonl") && h.Size > 0 {
					transcript = true
				} else if strings.HasPrefix(h.Name, "home/.claude/projects/") && !strings.Contains(h.Name, "/"+child+"/") {
					continue
				}
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
	if !transcript {
		return fmt.Errorf("fork transcript unavailable")
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}
