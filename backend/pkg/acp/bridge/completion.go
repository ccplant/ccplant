package bridge

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

const completionClientPrefix = "ccplant-completion:"

// Bridges without a transcript need only the initial result and receipt IDs.
type completionState struct {
	SessionID string              `json:"session_id"`
	Outcome   string              `json:"initial_outcome"`
	Received  map[string]struct{} `json:"received,omitempty"`
}

// SetCompletionFile restores private metadata before the bridge starts. A
// runtime can retain its public session across adapter conversation changes.
func (b *Bridge) SetCompletionFile(path, runtimeID string) error {
	if runtimeID == "" {
		runtimeID = b.sessionId
	}
	b.completionFile, b.completionSessionID = path, runtimeID
	root, err := os.OpenRoot(filepath.Dir(path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return errors.New("completion state requires a private regular file")
	}
	raw, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	var state completionState
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	if state.SessionID != runtimeID {
		return nil
	}
	switch state.Outcome {
	case "completed", "failed", "cancelled", "interrupted":
	default:
		return errors.New("invalid initial outcome")
	}
	for id := range state.Received {
		if parsed, err := uuid.Parse(id); err != nil || parsed == uuid.Nil || parsed.String() != id {
			return errors.New("invalid completion receipt")
		}
	}
	b.initialOutcome = state.Outcome
	if state.Received != nil {
		b.completionIDs = state.Received
	}
	return nil
}

func (b *Bridge) persistCompletionLocked() error {
	if b.completionFile == "" {
		return nil
	}
	outcome := b.initialOutcome
	if outcome == "pending" {
		// An accepted prompt without its terminal response is interrupted
		// on restart. It remains pending in the live process.
		outcome = "interrupted"
	}
	raw, err := json.Marshal(completionState{SessionID: b.completionSessionID, Outcome: outcome, Received: b.completionIDs})
	if err != nil {
		return err
	}
	return WriteSessionFile(b.completionFile, raw)
}

func completionRequestID(raw json.RawMessage) (string, bool) {
	var id string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &id) != nil {
		return "", false
	}
	return strings.CutPrefix(id, completionClientPrefix)
}

// recordPromptResultLocked projects the same terminal event on live delivery
// and history restore. Only the provisioner's initial numeric request 1 can
// establish success. Later interactive turns never change this outcome.
func (b *Bridge) recordPromptResultLocked(id json.RawMessage, result acp.PromptResult, failed bool) {
	if requestID, ok := completionRequestID(id); ok {
		b.completionIDs[requestID] = struct{}{}
	}
	if b.initialOutcome != "pending" {
		return
	}
	switch {
	case string(id) != "1" || len(b.userMessageIndices) > 1:
		b.initialOutcome = "interrupted"
	case failed || acp.SessionFailureSeverity(result.Meta) == "error":
		b.initialOutcome = "failed"
	case result.StopReason == acp.StopReasonEndTurn:
		b.initialOutcome = "completed"
	case result.StopReason == acp.StopReasonCancelled:
		b.initialOutcome = "cancelled"
	default:
		b.initialOutcome = "failed"
	}
}

type completionRequest struct {
	RequestID string `json:"request_id"`
	Content   string `json:"content"`
}

// handleSessionCompletion accepts a single plain text prompt from the
// control plane. It cannot configure another return address or interrupt work.
func (s *Server) handleSessionCompletion(c echo.Context) error {
	req := c.Request()
	media, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || media != echo.MIMEApplicationJSON {
		return c.NoContent(http.StatusUnsupportedMediaType)
	}
	var payload completionRequest
	dec := json.NewDecoder(http.MaxBytesReader(c.Response(), req.Body, 16<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&payload) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(payload.Content) == "" {
		return c.NoContent(http.StatusBadRequest)
	}
	id, err := uuid.Parse(payload.RequestID)
	if err != nil || id == uuid.Nil || len(payload.RequestID) != 36 {
		return c.NoContent(http.StatusBadRequest)
	}
	return c.NoContent(s.bridge.deliverCompletion(id.String(), payload.Content))
}

func (b *Bridge) deliverCompletion(id, content string) int {
	// Follow the same lock order as SendPrompt. The history marker is
	// published before releasing this fence, including while ACP is running.
	b.forkMu.Lock()
	defer b.forkMu.Unlock()
	b.histMu.RLock()
	_, duplicate := b.completionIDs[id]
	b.histMu.RUnlock()
	if duplicate {
		return http.StatusOK
	}

	b.gatewayMu.Lock()
	defer b.gatewayMu.Unlock()
	select {
	case <-b.runDone:
		return http.StatusServiceUnavailable
	default:
	}
	if !b.reserveCompletion() {
		return http.StatusConflict
	}
	if b.acp == nil || (b.serverCtx != nil && b.serverCtx.Err() != nil) {
		b.setPromptRunning(false)
		return http.StatusServiceUnavailable
	}
	clientID, _ := json.Marshal(completionClientPrefix + id)
	prompt := []acp.ContentBlock{{Type: acp.ContentBlockTypeText, Text: content}}
	if err := b.sendPromptLocked(clientID, prompt, id); err != nil {
		return http.StatusServiceUnavailable
	}
	return http.StatusAccepted
}

// reserveCompletion checks interactive requests and background activity in
// the same critical section that transitions the bridge to running.
func (b *Bridge) reserveCompletion() bool {
	b.statusMu.Lock()
	defer b.statusMu.Unlock()
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	if b.currentStatus != "stable" || len(b.pendingPermissions) != 0 || len(b.elicitations) != 0 ||
		b.gateway.Status == "submitting" {
		return false
	}
	b.setPromptActivityLocked(true, false)
	return true
}
