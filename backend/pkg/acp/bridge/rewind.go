package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

const (
	rewindEvent        = "_ccplant/rewind_result"
	rewindPendingEvent = "_ccplant/rewind_pending"
)

var discardedEvent = json.RawMessage(`{"jsonrpc":"2.0","method":"_ccplant/discarded"}`)

type rewindPoint struct {
	start        int
	checkpointID string
}

type rewindRecord struct {
	SessionID    string           `json:"sessionId"`
	CheckpointID string           `json:"checkpointId,omitempty"`
	CursorID     string           `json:"cursorId"`
	Confirmed    bool             `json:"confirmed"`
	Start        *int             `json:"start,omitempty"`
	Result       acp.RewindResult `json:"result"`
}

func (b *Bridge) rewindStart(update acp.SessionUpdate) *int {
	position := update.RewindAnchorPosition()
	if position == "" || (update.Replayed && b.restoredHistory) {
		return nil
	}
	if !update.Replayed {
		b.statusMu.RLock()
		active := b.activePrompts == 1
		b.statusMu.RUnlock()
		if !active {
			return nil
		}
	}
	b.histMu.RLock()
	defer b.histMu.RUnlock()
	// Live v1 cursors immediately follow our synthetic user prompt. Replay
	// cursors immediately follow the user message they are anchored before.
	// Skip ambiguous points rather than cutting at an unrelated prompt.
	if !b.lastHistoryWasUserChunk || (update.Replayed && position != "before") ||
		(!update.Replayed && position != "after") || len(b.userMessageIndices) < 2 {
		return nil
	}
	start := b.lastUserMessageIdx
	if !update.Replayed && start != b.liveRewindStart {
		return nil
	}
	return &start
}

func (b *Bridge) recordRewindPointLocked(params sessionUpdateParams, index int) {
	if b.rewindPoints == nil {
		b.rewindPoints = make(map[string]rewindPoint)
	}
	id := params.Update.CursorID
	checkpointID := params.Update.WorkspaceRewindCheckpoint()
	if checkpointID == "" || (params.RewindStart == nil && b.rewindPoints[id].checkpointID != checkpointID) {
		delete(b.rewindPoints, id)
		return
	}
	if params.RewindStart != nil && *params.RewindStart < index && slices.Contains(b.userMessageIndices, *params.RewindStart) {
		for cursor, point := range b.rewindPoints {
			if point.start == *params.RewindStart {
				delete(b.rewindPoints, cursor)
			}
		}
		b.rewindPoints[id] = rewindPoint{start: *params.RewindStart, checkpointID: checkpointID}
	}
}

func (b *Bridge) discardHistoryLocked(start int) {
	for i := start; i < len(b.history); i++ {
		b.history[i] = discardedEvent
	}
}

// Invalidate cached file reports so clients fetch current workspace diffs.
func (b *Bridge) clearHistoricalFileReportsLocked(end int) {
	for i, raw := range b.history[:end] {
		if !bytes.Contains(raw, []byte(`"fileChanges"`)) {
			continue
		}
		var message, params, update map[string]json.RawMessage
		if json.Unmarshal(raw, &message) != nil || string(message["method"]) != `"session/update"` ||
			json.Unmarshal(message["params"], &params) != nil ||
			json.Unmarshal(params["update"], &update) != nil || update["fileChanges"] == nil {
			continue
		}
		delete(update, "fileChanges")
		params["update"], _ = json.Marshal(update)
		message["params"], _ = json.Marshal(params)
		b.history[i], _ = json.Marshal(message)
	}
}

func (b *Bridge) supportsRewind() bool {
	return b.historyFile != "" && b.acp != nil && b.acp.SupportsRewind()
}

func (b *Bridge) Rewind(ctx context.Context, cursorID string) (acp.RewindResult, error) {
	if !b.operationMu.TryLock() {
		return acp.RewindResult{Reason: "busy"}, nil
	}
	defer b.operationMu.Unlock()
	b.gatewayMu.Lock()
	defer b.gatewayMu.Unlock()
	if b.gateway.Status == "submitting" {
		return acp.RewindResult{Reason: "busy"}, nil
	}
	if b.rewindUncertain {
		return acp.RewindResult{}, errors.New("session rewind outcome is unknown")
	}
	if b.acp != nil {
		b.drainUpdates()
	}
	b.histMu.RLock()
	point, known := b.rewindPoints[cursorID]
	b.cursorMu.RLock()
	advertised := slices.ContainsFunc(b.cursors, func(cursor Cursor) bool {
		return cursor.ID == cursorID && cursor.rewindCheckpoint == point.checkpointID
	})
	b.cursorMu.RUnlock()
	b.histMu.RUnlock()
	if !b.supportsRewind() || !known || !advertised {
		return acp.RewindResult{}, errors.New("rewind point is unavailable")
	}
	b.statusMu.RLock()
	busy := b.activePrompts > 0
	background := len(b.asyncTasks) > 0 || len(b.backgroundSubagents) > 0 || len(b.lifecycle.runningToolCallIDs()) > 0
	b.statusMu.RUnlock()
	if busy {
		return acp.RewindResult{Reason: "busy"}, nil
	}
	if background || b.acp.HasActiveSubagentWork() {
		return acp.RewindResult{Reason: "backgroundWork"}, nil
	}
	// A disconnected browser must not interrupt the destructive operation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	record := rewindRecord{SessionID: b.sessionId, CursorID: cursorID, CheckpointID: point.checkpointID, Confirmed: true}
	if err := b.publishRewind(rewindPendingEvent, record); err != nil {
		b.rewindUncertain = true
		return acp.RewindResult{}, err
	}
	result, err := b.acp.Rewind(ctx, cursorID, point.checkpointID)
	if err != nil {
		var rpcErr *jsonrpc.RPCError
		if !errors.As(err, &rpcErr) || (rpcErr.Code != -32602 && rpcErr.Code != -32601) {
			b.rewindUncertain = true
			return acp.RewindResult{}, err
		}
		result.Reason = "pointUnavailable"
	}
	record.Result = result
	if result.Rewound {
		record.Start = &point.start
	}
	if err := b.publishRewind(rewindEvent, record); err != nil {
		b.rewindUncertain = true
		return acp.RewindResult{}, err
	}
	return result, nil
}

func (b *Bridge) publishRewind(method string, record rewindRecord) error {
	b.updateMu.Lock()
	defer b.updateMu.Unlock()
	if method == rewindEvent {
		// Notifications queued before the adapter's response belong before the
		// cut. Process them before rebuilding the transcript and lifecycle.
		b.drainUpdatesLocked()
		b.flushChunkBuffer()
	}
	b.statusMu.Lock()
	defer b.statusMu.Unlock()
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	b.histMu.Lock()
	defer b.histMu.Unlock()

	raw, err := json.Marshal(jsonRPCMsg{JSONRPC: "2.0", Method: method, Params: record})
	if err != nil {
		return err
	}
	if method == rewindPendingEvent {
		if err := b.persistRewindIntent(raw); err != nil {
			return err
		}
	} else {
		if record.Start != nil {
			if err := b.pruneCursorsAfterRewind(*record.Start); err != nil {
				return err
			}
		}
		if err := b.persistRewind(raw); err != nil {
			return err
		}
		b.rewindResult = &record
	}
	if record.Start != nil {
		b.discardHistoryLocked(*record.Start)
		b.clearHistoricalFileReportsLocked(*record.Start)
		b.lastSuccessfulRewind = record.CursorID
		b.rebuildHistoryLocked()
		if b.acp != nil {
			b.acp.RetainSubagents(b.retainedSubagentsLocked())
		}
	}
	b.history = append(b.history, raw)
	b.lastHistoryWasUserChunk = false
	// A subscriber that falls behind must reconnect through the journal so
	// it receives the cut before continuing to apply conversation updates.
	b.subs = slices.DeleteFunc(b.subs, func(sub *subscriber) bool {
		select {
		case sub.ch <- raw:
			return false
		default:
			close(sub.ch)
			return true
		}
	})
	b.updateActivityStatusLocked()
	return nil
}

func (b *Bridge) retainedSubagentsLocked() map[string]struct{} {
	retained := make(map[string]struct{})
	for _, index := range b.subagentHistoryIndices {
		var envelope struct {
			Params sessionUpdateParams `json:"params"`
		}
		if json.Unmarshal(b.history[index], &envelope) != nil || envelope.Params.Update.Subagent == nil {
			continue
		}
		var patch struct {
			Kind string `json:"sessionUpdate"`
			ID   string `json:"sessionId"`
		}
		if json.Unmarshal(envelope.Params.Update.Subagent.Update, &patch) == nil &&
			patch.Kind == "subagent_update" && patch.ID != "" {
			retained[patch.ID] = struct{}{}
		}
	}
	return retained
}

func (b *Bridge) persistRewind(raw json.RawMessage) error {
	if b.historyFile == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(b.historyFile), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(b.historyFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(bytes.Join([][]byte{raw, nil}, []byte{'\n'}))
	return errors.Join(writeErr, file.Sync(), file.Close())
}

// Check that the local transcript can be persisted before calling the adapter.
// Use a full snapshot so offsets in the result match the persisted history.
func (b *Bridge) persistRewindIntent(raw json.RawMessage) error {
	if b.historyFile == "" {
		return nil
	}
	dir := filepath.Dir(b.historyFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".acp-rewind-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	for _, entry := range b.history {
		if _, err := file.Write(bytes.Join([][]byte{entry, nil}, []byte{'\n'})); err != nil {
			return err
		}
	}
	if _, err := file.Write(bytes.Join([][]byte{raw, nil}, []byte{'\n'})); err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), b.historyFile); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
