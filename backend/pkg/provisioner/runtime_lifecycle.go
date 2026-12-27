package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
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
			return 204
		}
		if status != StatusReady || ref.Operation == "suspend" && w.localStatus(ctx) == "running" {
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
		if s.pauseAgent(ctx) != nil {
			return http.StatusInternalServerError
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
		s.runProvision(parent, &next)
		if s.GetStatus() != StatusReady {
			return 503
		}
		return 204
	default:
		return 403
	}
}
