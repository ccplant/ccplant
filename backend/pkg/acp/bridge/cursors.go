package bridge

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

// Cursor is a position the adapter has advertised for this session.
type Cursor struct {
	ID               string `json:"cursorId"`
	Fork             bool   `json:"fork"`
	rewindCheckpoint string // re-advertised by this adapter process
}

type cursorState struct {
	SessionID string   `json:"sessionId"`
	Cursors   []Cursor `json:"cursors"`
}

// SavedCursor returns the last position saved for this particular ACP session.
func SavedCursor(path, sessionID string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var state cursorState
	if json.Unmarshal(data, &state) != nil || state.SessionID != sessionID || len(state.Cursors) == 0 {
		return ""
	}
	return state.Cursors[len(state.Cursors)-1].ID
}

// SetCursorFile resets the cursor set before accepting the adapter's replay.
// Successful load reconstructs only the positions the adapter still advertises.
func (b *Bridge) SetCursorFile(path string) error {
	b.cursorFile = path
	return b.persistCursors(nil)
}

func (b *Bridge) persistCursors(cursors []Cursor) error {
	if b.cursorFile == "" {
		return nil
	}
	data, err := json.Marshal(cursorState{SessionID: b.sessionId, Cursors: cursors})
	if err != nil {
		return err
	}
	return WriteSessionFile(b.cursorFile, data)
}

// WriteSessionFile atomically replaces a private runtime state file.
func WriteSessionFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".acp-state-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	defer func() { _ = file.Close() }()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (b *Bridge) Cursors() []Cursor {
	b.cursorMu.RLock()
	defer b.cursorMu.RUnlock()
	return slices.Clone(b.cursors)
}

func (b *Bridge) revokeCursor(id string) {
	b.cursorMu.Lock()
	defer b.cursorMu.Unlock()
	b.cursors = slices.DeleteFunc(b.cursors, func(cursor Cursor) bool { return cursor.ID == id })
	if err := b.persistCursors(b.cursors); err != nil {
		log.Printf("[bridge] failed to persist revoked ACP cursor: %v", err)
	}
}

// Ready closes after the startup replay has been consumed.
func (b *Bridge) Ready() <-chan struct{} {
	return b.ready
}

// pruneCursorsAfterRewind keeps positions advertised in the retained transcript.
// The caller holds updateMu and histMu while committing the rewind.
func (b *Bridge) pruneCursorsAfterRewind(start int) error {
	b.cursorMu.Lock()
	defer b.cursorMu.Unlock()
	if len(b.cursors) == 0 {
		return nil
	}
	retained := make(map[string]struct{})
	for _, raw := range b.history[:start] {
		var envelope struct {
			Params sessionUpdateParams `json:"params"`
		}
		if json.Unmarshal(raw, &envelope) == nil && envelope.Params.SessionId == b.sessionId &&
			envelope.Params.Update.Kind == acp.SessionUpdateKindCursorUpdate {
			retained[envelope.Params.Update.CursorID] = struct{}{}
		}
	}
	b.cursors = slices.DeleteFunc(b.cursors, func(cursor Cursor) bool {
		_, keep := retained[cursor.ID]
		return !keep
	})
	return b.persistCursors(b.cursors)
}
