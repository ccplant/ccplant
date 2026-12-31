package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// RecoverRunnerAllocation reconnects an adopted stock Pod without claiming or
// requeueing work. Its registration credential alone is known to the Manager.
// The replacement must also hold the original runtime's allocation-bound proof.
func (c *SessionPoolController) RecoverRunnerAllocation(ec echo.Context) error {
	req := ec.Request()
	if req.Method != http.MethodPost || c.store == nil || c.routes == nil {
		return echo.ErrForbidden
	}
	var proof sessionsettings.RunnerRecovery
	decoder := json.NewDecoder(http.MaxBytesReader(ec.Response(), req.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&proof) != nil || decoder.Decode(new(any)) != io.EOF {
		return echo.ErrBadRequest
	}
	if proof.SessionID == "" || proof.SessionID != ec.Param("sessionId") || proof.RunnerID == "" || proof.RunnerID != req.Header.Get("X-Session-Runner-ID") {
		return echo.ErrForbidden
	}
	runner, err := c.authenticateRunner(ec)
	if err != nil {
		return err
	}
	grant := runnerServiceGrant[recoverRunnerOp]{request: req, identity: core.IdentityOf(runner)}
	snapshot, err := c.runnerRecoverySnapshot(ec, grant, proof)
	if err != nil {
		return err
	}
	if snapshot.binding.workload.Subject.Profile != "" {
		allowed, err := c.authorizeWorkloadIdentityGrant(req.Context(), snapshot.binding.workload)
		if err != nil {
			return echo.ErrServiceUnavailable
		}
		if !allowed {
			return echo.ErrForbidden
		}
	}

	// Recover only the assigned settings. Never accept settings or a parent
	// endpoint from the caller, or repeat launch actions from the old Pod.
	var settings sessionsettings.SessionSettings
	if json.Unmarshal(snapshot.settings, &settings) != nil || settings.Paused {
		return echo.ErrConflict
	}
	settings.ParentRuntime = nil
	settings.InitialMessage, settings.WebhookPayload, settings.Startup.PreScript = "", "", ""
	settings.Restart, settings.RestartID, settings.Session.ResumeFrom = false, "", ""
	settings.RemoveFiles = nil

	// WIF authorization can involve a round trip to a Manager. Re-read the
	// binding and immutable settings revision before releasing any credentials.
	current, err := c.runnerRecoverySnapshot(ec, grant, proof)
	if err != nil {
		return err
	}
	if snapshot.binding != current.binding || !bytes.Equal(snapshot.settings, current.settings) {
		return echo.ErrConflict
	}
	ec.Response().Header().Set("Cache-Control", "no-store")
	return ec.JSON(http.StatusOK, map[string]any{
		"allocation": map[string]any{
			"allocation_id": proof.AllocationID, "manager_id": proof.ManagerID,
			"session_id": proof.SessionID, "generation": proof.Generation,
		},
		"runtime_token": current.token,
		"settings":      &settings,
	})
}

type recoveryBinding struct {
	managerCredential, settingsID string
	configurationVersion          int64
	workload                      core.WorkloadIdentityGrant
}

type recoverySnapshot struct {
	binding  recoveryBinding
	settings []byte
	token    string
}

func recoveryReadError(err error) error {
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrUnauthorized) {
		return echo.ErrForbidden
	}
	return echo.ErrServiceUnavailable
}

func (c *SessionPoolController) runnerRecoverySnapshot(ec echo.Context, grant runnerServiceGrant[recoverRunnerOp], proof sessionsettings.RunnerRecovery) (*recoverySnapshot, error) {
	req := ec.Request()
	ctx := req.Context()
	runner, err := c.store.GetRunner(ctx, proof.RunnerID)
	if err != nil {
		return nil, recoveryReadError(err)
	}
	if !grant.matches(req, runner) || runner.ManagerID != proof.ManagerID || ec.Param("sessionId") != proof.SessionID {
		return nil, echo.ErrForbidden
	}
	manager, err := c.store.GetManager(ctx, runner.ManagerID)
	if err != nil {
		return nil, recoveryReadError(err)
	}
	if manager == nil || verifySessionRunnerToken(manager.ConnectionTokenHash, bearerToken(req)) {
		return nil, echo.ErrForbidden
	}
	a, err := c.store.GetAllocation(ctx, proof.SessionID)
	if err != nil {
		return nil, recoveryReadError(err)
	}
	if a == nil || a.SessionID != proof.SessionID || a.AllocationID != proof.AllocationID ||
		a.Generation != proof.Generation || (a.Status != core.AllocationClaimed && a.Status != core.AllocationRunning) ||
		!runtimeRegistrationMatches(a, runner) || !verifySessionRunnerToken(a.RuntimeTokenHash, a.RuntimeToken) || !proof.Valid(a.RuntimeToken) {
		return nil, echo.ErrForbidden
	}
	if (len(a.AuthorizedManagerIDs) != 0 && !containsString(a.AuthorizedManagerIDs, runner.ManagerID)) ||
		!a.WorkloadIdentity.Matches(runner.ManagerID, runner.WorkloadIdentity) ||
		strings.EqualFold(a.Requirements["dind"], "true") != strings.EqualFold(runner.Capabilities["dind"], "true") {
		return nil, echo.ErrForbidden
	}
	if err := c.checkRunnerSupply(ctx, runner, manager, true, a.Requirements); err != nil {
		return nil, recoveryReadError(err)
	}
	route, err := freshSessionRoute(ctx, c.routes, proof.SessionID)
	if err != nil {
		return nil, recoveryReadError(err)
	}
	if route == nil || route.Transport != repositories.SessionRouteTransportDirectRuntime ||
		route.DeletionRequestID != "" || !runtimeAllocationMatches(a, route, c.now()) {
		return nil, echo.ErrForbidden
	}
	switch route.Status {
	case entities.SessionStatusCreating, entities.SessionStatusStarting, entities.SessionStatusActive, entities.SessionStatusRunning,
		entities.SessionStatusStopped, entities.SessionStatusUnhealthy, entities.SessionStatusError, entities.SessionStatusTimeout:
		// Pod replacement may already have been observed by the Manager.
	default:
		return nil, echo.ErrConflict
	}
	var meta struct {
		Session sessionsettings.SessionMeta `json:"session"`
	}
	if json.Unmarshal(a.ProvisionSettings, &meta) != nil {
		return nil, echo.ErrConflict
	}
	s := meta.Session
	if s.ID != route.SessionID || s.UserID == "" || s.UserID != route.UserID || s.TeamID != route.TeamID || s.Scope != route.Scope ||
		(s.AgentType != "codex-acp" && s.AgentType != "claude-acp") || (route.AgentType != "" && route.AgentType != s.AgentType) ||
		s.WorkloadIdentityTeamID != route.WorkloadIdentityTeamID {
		return nil, echo.ErrForbidden
	}
	binding := recoveryBinding{managerCredential: manager.ConnectionTokenHash, settingsID: a.SettingsID}
	if a.WorkloadIdentity != nil {
		binding.workload = *a.WorkloadIdentity
		expected := core.WorkloadIdentitySubject{Profile: route.WorkloadIdentityProfile, Scope: core.SubjectType(s.Scope), UserID: s.UserID, TeamID: s.TeamID, ResourceTeamID: s.WorkloadIdentityTeamID}
		if binding.workload.Subject != expected {
			return nil, echo.ErrForbidden
		}
	} else if route.WorkloadIdentityProfile != "" {
		return nil, echo.ErrForbidden
	}
	// A profile restart replaces the allocation's settings. Never race its
	// pause/restart phases or recover a previous profile's credential set.
	if store, ok := c.store.(interface {
		GetConfiguration(context.Context, string) (*core.Configuration, error)
	}); ok {
		cfg, err := store.GetConfiguration(ctx, a.SessionID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, echo.ErrServiceUnavailable
		}
		if err == nil && cfg != nil {
			if cfg.SessionID != s.ID || cfg.UserID != s.UserID || cfg.TeamID != s.TeamID || cfg.Scope != s.Scope ||
				(cfg.Phase != "" && cfg.Phase != "ready") || (len(cfg.Settings) != 0 && !bytes.Equal(cfg.Settings, a.ProvisionSettings)) {
				return nil, echo.ErrConflict
			}
			binding.configurationVersion = cfg.Version
		}
	}
	if ctx.Err() != nil {
		return nil, echo.ErrForbidden
	}
	return &recoverySnapshot{binding: binding, settings: bytes.Clone(a.ProvisionSettings), token: a.RuntimeToken}, nil
}
