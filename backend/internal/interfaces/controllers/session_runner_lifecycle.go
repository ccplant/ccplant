package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	esm "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	runner "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func (c *SessionController) runnerLifecycle(ctx context.Context, r *repositories.SessionRoute, op, id string) (*http.Response, error) {
	if c.esmControlTunnel == nil || r.Transport != repositories.SessionRouteTransportDirectRuntime || r.RemoteSessionID == "" || r.Generation <= 0 || !c.routeCurrent(ctx, r) {
		return nil, echo.ErrConflict
	}
	store, _ := c.sessionRunnerStore.(runner.Store)
	allocation, ok := currentRuntimeAssignment(ctx, store, r, time.Now())
	if !ok {
		return nil, echo.ErrForbidden
	}
	ref := sessionsettings.RuntimeLifecycle{Operation: op, RequestID: id, Generation: r.Generation, AllocationID: allocation}
	body, err := json.Marshal(ref)
	if err != nil {
		return nil, err
	}
	req, err := esm.NewLifecycleRequest(ctx, r.SessionID, r.RemoteSessionID, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.esmControlTunnel.Do(ctx, r.SessionID, r.SessionID, r.RemoteSessionID, req)
	if err != nil {
		return nil, echo.ErrBadGateway
	}
	current, lookupErr := freshSessionRoute(ctx, c.sessionRouteRepo, r.SessionID)
	if ctx.Err() != nil || !sameSessionRoute(current, r, lookupErr) || current.Transport != r.Transport {
		_ = resp.Body.Close()
		return nil, echo.ErrConflict
	}
	// The Runner only suspends an idle session. Its final stable report may
	// have advanced the revision while suspend was waiting for the checkpoint.
	// Commit against that observation, never against a new lifecycle transition.
	if op == "suspend" && resp.StatusCode == http.StatusNoContent &&
		r.Status == entities.SessionStatusRunning && current.Status == entities.SessionStatusActive {
		*r = *current
	}
	return resp, nil
}

// Re-resolve a queued action under the current assignment. A stale command
// must not reach a replacement, even when it owns the same public session ID.
func (c *SessionRuntimeController) prepareLifecycle(ctx context.Context, grant runtimeGrant, r *repositories.SessionRoute, cmd *esm.Command) bool {
	var ref sessionsettings.RuntimeLifecycle
	if cmd.Method != http.MethodPost || cmd.SessionID != r.SessionID || cmd.ManagerID != r.SessionID || cmd.RemoteSessionID != r.RemoteSessionID || cmd.RawQuery != "" || !time.Now().Before(cmd.Deadline) || json.Unmarshal(cmd.Body, &ref) != nil || ref.Settings != nil || ref.RequestID == "" || ref.Generation != grant.generation || ref.AllocationID != grant.allocation {
		return false
	}
	switch ref.Operation {
	case "resume":
		fresh, err := freshSessionRoute(ctx, c.routes, r.SessionID)
		if !sameSessionRoute(fresh, r, err) || fresh.Status != "resuming" {
			return false
		}
		if grant.allocation == "" {
			return true
		}
		reader, ok := c.store.(interface {
			ReadResume(context.Context, string, string, string) ([]byte, error)
		})
		if !ok {
			return false
		}
		data, err := reader.ReadResume(ctx, r.SessionID, ref.RequestID, bearerToken(grant.request))
		if err != nil || json.Unmarshal(data, &ref.Settings) != nil || ref.Settings == nil || ref.Settings.Session.ID != r.SessionID || ref.Settings.Session.UserID != r.UserID || ref.Settings.Session.TeamID != r.TeamID {
			return false
		}
		ref.Settings.ParentRuntime = nil
		cmd.Body, err = json.Marshal(ref)
		return err == nil
	case "suspend", "restart/validate", "stop":
		return true
	case "pause", "restart", "pause/reconcile", "restart/reconcile":
		store, ok := c.runners.(sessionConfigurationStore)
		if !ok {
			return false
		}
		cfg, err := store.GetConfiguration(ctx, r.SessionID)
		if err != nil || cfg == nil || cfg.RequestID != ref.RequestID || cfg.UserID != r.UserID || cfg.TeamID != r.TeamID || cfg.SessionID != r.SessionID || cfg.Scope != r.Scope {
			return false
		}
		if ref.Operation == "restart/reconcile" || ref.Operation == "pause/reconcile" {
			return cfg.Recovering && cfg.OperationExpiresAt.After(time.Now()) && ref.Operation == map[string]string{"pausing": "pause/reconcile", "restarting": "restart/reconcile"}[cfg.Phase]
		}
		if cfg.Recovering || (!cfg.OperationExpiresAt.IsZero() && !cfg.OperationExpiresAt.After(time.Now())) {
			return false
		}
		if ref.Operation == "pause" {
			return cfg.Phase == "pausing"
		}
		if cfg.Phase != "restarting" || json.Unmarshal(cfg.Settings, &ref.Settings) != nil || ref.Settings == nil || ref.Settings.Session.ID != r.SessionID {
			return false
		}
		ref.Settings.ParentRuntime = nil
		cmd.Body, err = json.Marshal(ref)
		return err == nil
	default:
		return false
	}
}
