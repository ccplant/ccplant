package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// The worker has a ten minute hard deadline. Leave time for manager cleanup.
// One absolute deadline across all phases, inside the UI's 11 minute poll window.
const parentRestartLease = 10*time.Minute + 15*time.Second

// A transport error after dispatch does not establish that the agent failed.
// Fence queued mutations, try a read-only confirmation immediately, and leave
// the original deadline intact if the manager has not returned yet.
func (c *SessionController) reconcileLostReply(ctx context.Context, store sessionConfigurationStore, cfg *core.Configuration, cause error) bool {
	var transport net.Error
	var response *echo.HTTPError
	gateway := errors.As(cause, &response) && (response.Code == http.StatusBadGateway || response.Code == http.StatusGatewayTimeout)
	if !gateway && !errors.As(cause, &transport) && !errors.Is(cause, repositories.ErrRestartOutcomeUnknown) && !errors.Is(cause, io.EOF) && !errors.Is(cause, io.ErrUnexpectedEOF) && !errors.Is(cause, context.Canceled) {
		return false
	}
	probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	cfg.Recovering = true
	if err := store.SaveConfiguration(probe, cfg); err != nil {
		log.Printf("[SESSION_RESTART] session=%s could not fence lost reply (%T)", cfg.SessionID, err)
		return true
	}
	pause := cfg.Phase == "pausing"
	if c.confirmRestart(probe, cfg, pause) == nil {
		cfg.Phase = "ready"
		if pause {
			cfg.Phase = "paused"
		}
		saveRestartResultAndLog(probe, store, cfg)
	}
	return true
}

func restartRoute(r *repositories.SessionRoute) string {
	if r == nil {
		return "local"
	}
	raw, _ := json.Marshal([]any{r.SessionID, r.ManagerID, r.RemoteSessionID, r.Generation, r.AllocationID, r.Transport})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func saveRestartResultAndLog(ctx context.Context, store sessionConfigurationStore, cfg *core.Configuration) {
	if err := saveRestartResult(ctx, store, cfg); err != nil {
		log.Printf("[SESSION_RESTART] generation=%d phase=%s terminal save unsuccessful (%T)", cfg.OperationGeneration, cfg.Phase, err)
	}
}

// Never refresh Version on conflict. A new owner may already have taken over.
func saveRestartResult(ctx context.Context, store sessionConfigurationStore, cfg *core.Configuration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	cfg.OperationOwner = ""
	cfg.Recovering = false
	cfg.OperationExpiresAt = time.Time{}
	var err error
	for range 3 {
		err = store.SaveConfiguration(ctx, cfg)
		if err == nil {
			return nil
		}
		log.Printf("[SESSION_RESTART] session=%s generation=%d phase=%s save failed (%T)", cfg.SessionID, cfg.OperationGeneration, cfg.Phase, err)
		if errors.Is(err, core.ErrConflict) || ctx.Err() != nil {
			break
		}
	}
	return err
}

func (c *SessionController) recoverRestart(ctx context.Context, store sessionConfigurationStore, cfg *core.Configuration) error {
	switch cfg.Phase {
	case "waiting_idle", "pausing", "restarting":
	default:
		return nil
	}
	expiry := cfg.OperationExpiresAt
	if expiry.IsZero() {
		expiry = cfg.UpdatedAt.Add(12 * time.Minute)
	}
	if time.Now().Before(expiry) {
		return nil
	}
	cfg.OperationOwner = uuid.NewString()
	cfg.OperationGeneration++
	cfg.OperationExpiresAt = time.Now().Add(30 * time.Second)
	cfg.Recovering = true
	if err := store.SaveConfiguration(ctx, cfg); err != nil {
		return err
	}
	phase := cfg.Phase
	cfg.Phase = "failed"
	cfg.Error = "Interrupted during " + phase + ". Check the session and retry with a new request."
	if phase == "waiting_idle" {
		switch cfg.PreviousPhase {
		case "", "ready", "paused":
			cfg.Phase = cfg.PreviousPhase
		}
	} else {
		probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		pause := phase == "pausing"
		err := c.confirmRestart(probe, cfg, pause)
		if errors.Is(err, repositories.ErrRestartOutcomeUnknown) {
			// The manager could not commit its repair. Keep the short recovery
			// lease so a later pass can observe the same request again.
			cfg.Phase = phase
			cfg.Error = ""
			return nil
		}
		if err == nil {
			cfg.Phase = "ready"
			cfg.Error = ""
			if pause {
				cfg.Phase = "paused"
			}
		}
	}
	return saveRestartResult(ctx, store, cfg)
}

func (c *SessionController) confirmRestart(ctx context.Context, cfg *core.Configuration, pause bool) error {
	unconfirmed := errors.New("restart completion not confirmed")
	if cfg.RequestID == "" {
		return unconfirmed
	}
	var saved sessionsettings.SessionSettings
	if !pause && (json.Unmarshal(cfg.Settings, &saved) != nil || saved.RestartID != cfg.RequestID || !saved.Restart || saved.Paused || saved.Session.ID == "" || saved.Session.ResumeFrom != saved.Session.ID) {
		return unconfirmed
	}
	if cfg.OperationRoute == "local" {
		manager, ok := c.getSessionManager().(repositories.RestartReconciler)
		if !ok {
			return unconfirmed
		}
		return manager.ReconcileRestart(ctx, cfg.SessionID, cfg.RequestID, pause)
	}
	if c.sessionRouteRepo == nil {
		return unconfirmed
	}
	route, err := c.sessionRouteRepo.Get(ctx, cfg.SessionID)
	if err != nil || route == nil || route.Transport != repositories.SessionRouteTransportDirectRuntime || route.UserID != cfg.UserID || route.TeamID != cfg.TeamID || restartRoute(route) != cfg.OperationRoute {
		return unconfirmed
	}
	action := "restart/reconcile"
	if pause {
		action = "pause/reconcile"
	}
	resp, err := c.runnerLifecycle(ctx, route, action, cfg.RequestID)
	if err != nil {
		return unconfirmed
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return unconfirmed
	}
	return nil
}
