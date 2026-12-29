package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	runner "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	store "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"golang.org/x/sync/errgroup"
)

const completionBridgePath = "/internal/session-completion"

type completionService struct {
	repo      *store.SessionCompletionRepository
	authorize func(context.Context, string, string) (bool, error)
	wake      chan struct{}
}

func WithSessionCompletions(repo *store.SessionCompletionRepository, authorize func(context.Context, string, string) (bool, error)) SessionControllerOption {
	return func(c *SessionController) {
		c.completions = &completionService{repo: repo, authorize: authorize, wake: make(chan struct{}, 1)}
	}
}

// Only a fresh conversation has an unambiguous initial turn. Validate again
// after profile resolution, before a reuse or a workspace restore can run.
func validateCompletionSource(req entities.StartRequest) error {
	if req.Scope != entities.ScopeUser || req.TeamID != "" || req.Tags[runner.WorkloadIdentityTag] != "" {
		return echo.ErrForbidden
	}
	if req.Params == nil || strings.TrimSpace(req.Params.Message) == "" || req.Params.ResumeFrom != "" ||
		req.SrcSessionID != "" || req.WorkspaceID != "" || req.WorkspaceSelector != nil || req.ContextTemplateID != "" ||
		req.ReuseSession || len(req.ReuseMatchTags) > 0 || req.ReuseMessage != "" || req.Params.Oneshot {
		return echo.NewHTTPError(http.StatusBadRequest, "on_completion requires a new conversation with params.message")
	}
	return nil
}

func (c *SessionController) validateCompletion(ctx echo.Context, source, owner, target string, req entities.StartRequest) error {
	if err := validateCompletionSource(req); err != nil {
		return err
	}
	if target == "" || target == source || strings.TrimSpace(target) != target || strings.ContainsAny(target, "/?#\\") {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid completion target")
	}
	if owner == "" || owner == "anonymous" ||
		!sessionAllowed(ctx, entities.PermissionSessionSendMessage, target, owner, "user", "") ||
		!sessionAllowed(ctx, entities.PermissionSessionStatus, source, owner, "user", "") {
		return echo.ErrForbidden
	}
	if c.completions == nil {
		return echo.ErrServiceUnavailable
	}
	dst, err := c.completionSession(ctx.Request().Context(), target, owner)
	if err != nil {
		return echo.ErrServiceUnavailable
	}
	if dst == nil || dst.denied || dst.ended() {
		return echo.ErrForbidden
	}
	return nil
}

func (c *SessionController) registerCompletion(ctx echo.Context, source, owner, target string, req entities.StartRequest) error {
	if err := c.validateCompletion(ctx, source, owner, target, req); err != nil {
		return err
	}
	entry := store.SessionCompletion{SourceID: source, TargetID: target, OwnerID: owner, State: "pending"}
	if credential, ok := auth.GetCredentialContext(ctx); ok {
		entry.TokenID = credential.TokenID
	}
	// Persist first. A fast provisioner must never receive a successful ACK
	// for an absent registration between session creation and this write.
	if err := c.completions.repo.Create(ctx.Request().Context(), entry); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "cannot register completion").SetInternal(err)
	}
	return nil
}

func (c *SessionController) cancelCompletion(parent context.Context, source string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if entry, err := c.completions.repo.Get(ctx, source); err == nil && entry.State == "pending" {
		entry.State, entry.Reason = "undeliverable", "start_failed"
		if err := c.completions.repo.Update(ctx, entry); err != nil {
			log.Printf("[COMPLETION] failed to retire registration for %s", source)
		}
	}
}

// CompletionStatus is scoped to the original owner even after source deletion.
func (c *SessionController) CompletionStatus(ctx echo.Context) error {
	id := ctx.Param("sessionId")
	az := auth.GetAuthorizationContext(ctx)
	if az == nil || az.User == nil || !sessionAllowed(ctx, entities.PermissionSessionStatus, id, string(az.User.ID()), "user", "") {
		return echo.ErrForbidden
	}
	if c.completions == nil {
		return echo.ErrServiceUnavailable
	}
	entry, err := c.completions.repo.Get(ctx.Request().Context(), id)
	if errors.Is(err, kvstore.ErrNotFound) || errors.Is(err, kvstore.ErrAccessDenied) {
		return echo.ErrNotFound
	}
	if err != nil {
		return echo.ErrServiceUnavailable
	}
	if entry.OwnerID != string(az.User.ID()) {
		return echo.ErrNotFound
	}
	result := map[string]any{
		"request_id": entry.SourceID, "source_session_id": entry.SourceID, "target_session_id": entry.TargetID,
		"state": entry.State, "created_at": entry.CreatedAt, "updated_at": entry.UpdatedAt,
	}
	if entry.Outcome != "" {
		result["outcome"] = entry.Outcome
	}
	if entry.Reason != "" {
		result["reason"] = entry.Reason
	}
	return ctx.JSON(http.StatusOK, result)
}

func terminalCompletion(outcome string) bool {
	switch outcome {
	case "completed", "failed", "cancelled", "interrupted", "unsupported":
		return true
	}
	return false
}

// RecordInitialOutcome is called only on the authenticated runtime status path.
// Neither source ID nor destination is accepted from the status payload.
func (c *SessionController) RecordInitialOutcome(ctx context.Context, route *repositories.SessionRoute, outcome string) error {
	if c.completions == nil {
		return nil
	}
	entry, err := c.completions.repo.Get(ctx, route.SessionID)
	if errors.Is(err, kvstore.ErrNotFound) {
		return nil
	}
	if err != nil || entry.State != "pending" {
		return err
	}
	if !personalCompletionRoute(route, entry.SourceID, entry.OwnerID) {
		entry.State, entry.Reason = "undeliverable", "permission_revoked"
	} else if outcome == "unsupported" {
		entry.State, entry.Reason = "undeliverable", "source_unsupported"
	} else {
		entry.State, entry.Outcome = "ready", outcome
	}
	if err := c.completions.repo.Update(ctx, entry); err != nil {
		return err
	}
	select {
	case c.completions.wake <- struct{}{}:
	default:
	}
	return nil
}

func personalCompletionRoute(r *repositories.SessionRoute, id, owner string) bool {
	return r.SessionID == id && r.UserID == owner && r.Scope == "user" && r.TeamID == "" &&
		r.WorkloadIdentityProfile == "" && r.WorkloadIdentityTeamID == ""
}

type completionEndpoint struct {
	route  *repositories.SessionRoute
	local  entities.Session
	status string
	denied bool
}

func (e *completionEndpoint) ended() bool {
	if e.route != nil && e.route.DeletionRequestID != "" {
		return true
	}
	switch e.status {
	case "terminated", "stopped", "terminating", "deleted", "templated", "timeout", "failed", "error":
		return true
	}
	return false
}

// Resolve only the bound public ID. A direct runtime must use its authenticated
// outbound connection, even when a local manager has a similarly named session.
func (c *SessionController) completionSession(ctx context.Context, id, owner string) (*completionEndpoint, error) {
	e := &completionEndpoint{}
	if c.sessionRouteRepo != nil {
		r, err := freshSessionRoute(ctx, c.sessionRouteRepo, id)
		if err != nil {
			return nil, err
		}
		if r != nil {
			e.route, e.status = r, r.Status
			e.denied = !personalCompletionRoute(r, id, owner)
			if e.denied || e.ended() || r.Transport == repositories.SessionRouteTransportDirectRuntime {
				return e, nil
			}
			if r.ManagerID != "" || r.Transport != "" {
				e.denied = true
				return e, nil
			}
		}
	}
	if c.sessionManagerProvider == nil {
		return nil, nil
	}
	manager := c.getSessionManager()
	if outbound, ok := manager.(interface{ RuntimeTrafficRequiresOutbound() bool }); ok && outbound.RuntimeTrafficRequiresOutbound() {
		return nil, nil
	}
	if manager == nil {
		return nil, nil
	}
	localID := localRuntimeID(id, e.route)
	s := manager.GetSession(localID)
	if s == nil {
		return nil, nil
	}
	e.local, e.status = s, s.Status()
	e.denied = s.ID() != localID || s.Scope() != entities.ScopeUser || s.TeamID() != "" || s.UserID() != owner || s.Tags()[runner.WorkloadIdentityTag] != ""
	return e, nil
}

func (c *SessionController) completionRequest(ctx context.Context, endpoint *completionEndpoint, method, path string, body []byte) (*http.Response, error) {
	addr := "session.local"
	if endpoint.local != nil {
		addr = endpoint.local.Addr()
		if addr == "" {
			return nil, errors.New("runtime not ready")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+addr+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", echo.MIMEApplicationJSON)
	}
	if endpoint.local != nil {
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if runtime, ok := endpoint.local.(interface{ RuntimeProxyTransport() http.RoundTripper }); ok {
			client.Transport = runtime.RuntimeProxyTransport()
		}
		return client.Do(req)
	}
	r := endpoint.route
	if c.esmControlTunnel == nil || !c.esmControlTunnel.IsConnected(ctx, r.SessionID) {
		return nil, errors.New("runtime unavailable")
	}
	fresh, err := freshSessionRoute(ctx, c.sessionRouteRepo, r.SessionID)
	if !sameSessionRoute(fresh, r, err) || !personalCompletionRoute(fresh, r.SessionID, r.UserID) ||
		fresh.Transport != repositories.SessionRouteTransportDirectRuntime || fresh.Status != entities.SessionStatusActive {
		return nil, errors.New("runtime changed before delivery")
	}
	return c.esmControlTunnel.Do(ctx, r.SessionID, r.SessionID, r.RemoteSessionID, req)
}

// The embedded local runtime has no parent status channel. Read the same
// sticky initial outcome as the provisioner, never the current conversation.
func (c *SessionController) localInitialOutcome(ctx context.Context, src *completionEndpoint) (string, error) {
	resp, err := c.completionRequest(ctx, src, http.MethodGet, "/status?completion=1", nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil
	}
	var result struct {
		Capability string `json:"completion_delivery"`
		Outcome    string `json:"initial_outcome"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result); err != nil {
		return "", err
	}
	if result.Capability != "v1" {
		return "unsupported", nil
	}
	return result.Outcome, nil
}

// Wake on committed results. A periodic pass also handles resumes, lost
// wakeups, dead sources and work left by another API replica.
func (c *SessionController) RunSessionCompletions(ctx context.Context) {
	if c.completions == nil {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for ctx.Err() == nil {
		c.processCompletions(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-c.completions.wake:
		case <-prune.C:
			if err := c.completions.repo.Prune(ctx, time.Now().Add(-30*24*time.Hour)); err != nil {
				log.Print("[COMPLETION] unable to prune delivery history")
			}
		}
	}
}

func (c *SessionController) processCompletions(ctx context.Context) {
	entries, err := c.completions.repo.Pending(ctx)
	if err != nil {
		log.Print("[COMPLETION] unable to list pending deliveries")
		return
	}
	var workers errgroup.Group
	workers.SetLimit(8)
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		workers.Go(func() error {
			run, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if err := c.processCompletion(run, entry); err != nil && !errors.Is(err, kvstore.ErrConflict) && ctx.Err() == nil {
				log.Printf("[COMPLETION] delivery pending for %s, retrying", entry.SourceID)
			}
			return nil
		})
	}
	_ = workers.Wait()
}

func (c *SessionController) processCompletion(ctx context.Context, entry store.SessionCompletion) error {
	repo := c.completions.repo
	// A crashed dispatcher may have handed the prompt to the runtime already.
	// The receiving bridge deduplicates the immutable request ID on replay.
	if entry.State == "sending" && time.Since(entry.UpdatedAt) < time.Minute {
		return nil
	}
	finish := func(reason string) error {
		entry.State, entry.Reason = "undeliverable", reason
		return repo.Update(ctx, entry)
	}
	src, err := c.completionSession(ctx, entry.SourceID, entry.OwnerID)
	if err != nil {
		return err
	}
	if src != nil && src.denied {
		return finish("permission_revoked")
	}
	if entry.State == "pending" {
		switch {
		case src == nil && time.Since(entry.CreatedAt) < 5*time.Minute:
			// Session allocation may still be publishing its route.
			return nil
		case src == nil || src.ended():
			entry.Outcome = "interrupted"
		case src.local != nil && src.local.Addr() != "":
			outcome, err := c.localInitialOutcome(ctx, src)
			if err != nil {
				return err
			}
			if !terminalCompletion(outcome) {
				return nil
			}
			if outcome == "unsupported" {
				return finish("source_unsupported")
			}
			entry.Outcome = outcome
		default:
			// Only a provisioner report can complete a live direct source.
			return nil
		}
		entry.State = "ready"
		return repo.Update(ctx, entry)
	}

	dst, err := c.completionSession(ctx, entry.TargetID, entry.OwnerID)
	if err != nil {
		return err
	}
	if dst == nil {
		return finish("target_deleted")
	}
	if dst.denied {
		return finish("permission_revoked")
	}
	if dst.ended() {
		return finish("target_terminated")
	}
	if dst.local == nil && dst.status != entities.SessionStatusActive {
		return nil
	}
	if dst.local != nil && dst.local.Addr() == "" {
		return nil
	}

	allowed, err := c.completions.authorize(ctx, entry.OwnerID, entry.TokenID)
	if err != nil {
		return err
	}
	if !allowed {
		return finish("permission_revoked")
	}

	// Claim by revision before any network effect. Only the winner can send.
	entry.State, entry.Reason = "sending", ""
	if err := repo.Update(ctx, entry); err != nil {
		return err
	}
	entry, err = repo.Get(ctx, entry.SourceID)
	if err != nil || entry.State != "sending" {
		return err
	}
	payload, err := json.Marshal(map[string]string{
		"request_id": entry.SourceID,
		"content":    completionMessage(entry),
	})
	if err != nil {
		return err
	}
	resp, err := c.completionRequest(ctx, dst, http.MethodPost, completionBridgePath, payload)
	if err != nil {
		entry.State, entry.Reason = "ready", "runtime_unavailable"
	} else {
		defer func() { _ = resp.Body.Close() }()
		switch resp.StatusCode {
		case http.StatusOK, http.StatusAccepted:
			entry.State = "delivered"
		case http.StatusConflict:
			entry.State, entry.Reason = "ready", "target_busy"
		case http.StatusUnauthorized, http.StatusForbidden:
			return finish("permission_revoked")
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			return finish("target_unsupported")
		default:
			entry.State, entry.Reason = "ready", "runtime_unavailable"
		}
	}
	return repo.Update(ctx, entry)
}

// Only fixed, server-written summaries and the server-generated UUID cross the
// session boundary. Answers, annotations, errors and tool output stay at source.
func completionMessage(entry store.SessionCompletion) string {
	summary := map[string]string{
		"completed":   "最初の依頼に対する最終応答が確定しました。",
		"failed":      "最初の依頼の処理に失敗しました。",
		"cancelled":   "最初の依頼が取り消されました。",
		"interrupted": "最終応答を確認する前に処理が中断されました。",
	}[entry.Outcome]
	return fmt.Sprintf("[ccplant 自動通知] 送信元セッション %s · 依頼 %s · %s\n%s\n結果を確認して、元の依頼を続けてください。/sessions/%s",
		entry.SourceID, entry.SourceID, entry.Outcome, summary, entry.SourceID)
}
