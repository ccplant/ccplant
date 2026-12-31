package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"time"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// The reverse connection and the provisioner survive agent shutdown. Keep
// settings inside the assigned Runner and never expose lifecycle RPC on the
// public agent listener or the Manager's command queue.
func (w *directRuntimeWorker) lifecycle(ctx context.Context, cmd core.Command) int {
	var ref sessionsettings.RuntimeLifecycle
	s := w.server
	if s == nil || w.cfg == nil || cmd.ManagerID != w.cfg.SessionID || cmd.SessionID != w.cfg.SessionID || cmd.RemoteSessionID != w.instanceID || cmd.Method != http.MethodPost || cmd.RawQuery != "" || json.Unmarshal(cmd.Body, &ref) != nil || ref.Generation != w.cfg.Generation || ref.RequestID == "" || ref.Operation != "restart" && ref.Operation != "resume" && ref.Settings != nil {
		return 403
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if ctx.Err() != nil || !time.Now().Before(cmd.Deadline) {
		return 409
	}
	s.mu.RLock()
	old, status, parent, previous := s.activeSettings, s.status, s.serverCtx, s.restartID
	s.mu.RUnlock()
	if old == nil || old.Session.ID != cmd.SessionID || old.ParentRuntime == nil || old.ParentRuntime.Generation != ref.Generation {
		return 403
	}
	switch ref.Operation {
	case "restart/reconcile":
		if status == StatusReady && previous == ref.RequestID {
			return http.StatusNoContent
		}
		return http.StatusConflict
	case "pause/reconcile":
		if status == "paused" && s.pauseRequestID == ref.RequestID {
			return http.StatusNoContent
		}
		return http.StatusConflict
	case "stop":
		if err := executeControlCommandAtBase(ctx, w.client, "acp", controlCommand{ID: cmd.ID, Type: "cancel"}, w.agentURL); err != nil {
			return 503
		}
		return 204
	case "restart/validate":
		if sessionsettings.ValidateRestart(old, old) != nil {
			return 422
		}
		return 204
	case "suspend", "pause":
		if status == "paused" {
			s.pauseRequestID = ref.RequestID
			return 204
		}
		if status != StatusReady || ref.Operation == "suspend" && !w.confirmIdle(ctx) {
			return 503
		}
		if old.Session.AgentType == "claude-acp" || old.Session.AgentType == "codex-acp" {
			if err := executeControlCommand(ctx, w.client, old.Session.AgentType, controlCommand{ID: cmd.ID, Type: "checkpoint_session_state", Payload: json.RawMessage("{}"), runtime: w.cfg}); err != nil {
				if code := sessionSetupCheckpointStatus(err); code != 0 {
					return code
				}
				return http.StatusBadGateway
			}
		}
		// Codex creates the durable thread on the first turn. Bind proof of
		// an empty thread to this suspension and invalidate it on late writes.
		var unprompted bool
		history := filepath.Join(runtimeHome, ".session", "acp-history.jsonl")
		var before os.FileInfo
		if ref.Operation == "suspend" && old.Session.AgentType == "codex-acp" {
			before, unprompted = w.unpromptedConversation(ctx, history)
		}
		// The checkpoint and thread probe can outlive the idle period.
		// Explicit pause is also used for a user-requested restart.
		if ref.Operation == "suspend" && !w.confirmIdle(ctx) {
			return http.StatusServiceUnavailable
		}
		if s.pauseAgent(ctx) != nil {
			return http.StatusInternalServerError
		}
		s.pauseRequestID = ref.RequestID
		s.unpromptedSuspend = nil
		if unprompted && unchangedHistory(history, before) {
			s.unpromptedSuspend = old
		}
		return 204
	case "resume", "restart":
		if status == StatusReady && (ref.Operation == "resume" || previous == ref.RequestID) {
			return 204
		}
		if status != "paused" || parent == nil {
			return 409
		}
		var next sessionsettings.SessionSettings
		if ref.Operation == "resume" && ref.Settings == nil {
			data, err := json.Marshal(old)
			if err != nil || json.Unmarshal(data, &next) != nil {
				return 500
			}
		} else {
			if ref.Settings == nil || ref.Settings.Session.ID != old.Session.ID || ref.Settings.Session.UserID != old.Session.UserID || ref.Settings.Session.TeamID != old.Session.TeamID || ref.Settings.Session.Scope != old.Session.Scope || ref.Settings.Session.AgentType != old.Session.AgentType || ref.Operation == "restart" && sessionsettings.ValidateRestart(old, ref.Settings) != nil || !reflect.DeepEqual(old.Sandbox, ref.Settings.Sandbox) || !reflect.DeepEqual(old.Docker, ref.Settings.Docker) {
				return 422
			}
			next = *ref.Settings
		}
		next.ParentRuntime = w.cfg
		next.InitialMessage = ""
		next.WebhookPayload = ""
		next.Startup.PreScript = ""
		next.Paused = false
		next.RestartInPlace = true
		next.RestartID = ref.RequestID
		next.Restart = next.Session.AgentType == "claude-acp" || next.Session.AgentType == "codex-acp"
		next.Session.ResumeFrom = ""
		if next.Restart {
			next.Session.ResumeFrom = next.Session.ID
		}
		unprompted := ref.Operation == "resume" && s.unpromptedSuspend == old
		s.unpromptedSuspend = nil
		s.runProvisionWithConversation(parent, &next, unprompted)
		if s.GetStatus() != StatusReady {
			return 503
		}
		return 204
	default:
		return 403
	}
}

// An unavailable bridge or missing status field cannot prove that a conversation
// is empty. Use the local agent socket, never a caller-supplied assertion.
func (w *directRuntimeWorker) unpromptedConversation(ctx context.Context, history string) (os.FileInfo, bool) {
	before, err := os.Stat(history)
	if err != nil && !os.IsNotExist(err) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.agentURL+"/status", nil)
	if err != nil {
		return nil, false
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	var status struct{ Status, Conversation string }
	return before, resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&status) == nil && status.Status == "stable" && status.Conversation == "unprompted"
}

func unchangedHistory(path string, before os.FileInfo) bool {
	after, err := os.Stat(path)
	if before == nil {
		return os.IsNotExist(err)
	}
	return err == nil && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}
