// Package sessionmanager implements the session manager forwarding endpoint.
//
// This package enables "small-cluster mode": a External Session Manager instance that accepts
// pre-built SessionSettings from a trusted upstream 親プロキシ and creates sessions
// without needing any local secrets (agentapi-settings-*, GitHub secrets, etc.).
//
// All requests to /api/v1/sessions must carry an HMAC-SHA256 signature in the
// X-Hub-Signature-256 header and the Unix timestamp in the X-Timestamp header.
// The signature covers "METHOD\nPATH?QUERY\nTIMESTAMP\nBODY", preventing both
// request forgery and replay attacks.
// The shared secret is configured via SESSION_MANAGER_HMAC_SECRET (or config file).
package sessionmanager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// Handlers implements the custom route handler for the session manager forwarding endpoint.
type Handlers struct {
	sessionManager repositories.SessionManager
	stateStore     services.SessionStateStore
	hmacSecret     []byte
}

type parentResumer interface {
	ResumeParentSession(context.Context, string, *sessionsettings.SessionSettings) (entities.Session, bool, error)
}

type parentSuspender interface {
	SuspendSessionWithSettings(context.Context, string, *sessionsettings.SessionSettings) error
}

type parentPauser interface {
	PauseSessionWithSettings(context.Context, string, *sessionsettings.SessionSettings) error
}

type workloadSuspensionReporter interface {
	SessionWorkloadSuspended(context.Context, string) (bool, error)
}

type operationalProvider interface {
	OperationalStatus(context.Context, []string) (map[string]interface{}, error)
	OperationalLogs(context.Context, string, string, int) ([]string, string, error)
}

// NewHandlers creates a new Handlers instance.
// hmacSecret must be non-empty; if it is empty, RegisterRoutes will refuse to register.
type HandlerOption func(*Handlers)

func WithSessionStateStore(store services.SessionStateStore) HandlerOption {
	return func(h *Handlers) { h.stateStore = store }
}

func NewHandlers(sessionManager repositories.SessionManager, hmacSecret string, options ...HandlerOption) *Handlers {
	h := &Handlers{
		sessionManager: sessionManager,
		hmacSecret:     []byte(hmacSecret),
	}
	for _, option := range options {
		option(h)
	}
	return h
}

// GetName returns the handler name for logging.
func (h *Handlers) GetName() string {
	return "SessionManagerHandlers"
}

// RegisterRoutes registers /api/v1/sessions routes with HMAC middleware.
// If hmacSecret is empty, registration is skipped with a warning.
func (h *Handlers) RegisterRoutes(e *echo.Echo) error {
	if len(h.hmacSecret) == 0 {
		log.Printf("[SESSION_MANAGER] Warning: HMAC secret is empty, skipping route registration")
		return nil
	}

	g := e.Group("/api/v1/sessions")
	g.Use(h.hmacMiddleware())

	g.POST("", h.CreateSession)
	g.GET("", h.ListSessions)
	g.GET("/:sessionId", h.GetSession)
	g.POST("/:sessionId/resume", h.ResumeSession)
	g.POST("/:sessionId/suspend", h.SuspendSession)
	g.POST("/:sessionId/context-snapshots/:snapshotId", h.CreateContextSnapshot)
	g.DELETE("/:sessionId/context-snapshots/:snapshotId", h.DeleteContextSnapshot)
	g.POST("/:sessionId/restart", h.RestartSession)
	g.POST("/:sessionId/restart/validate", h.ValidateRestart)
	g.POST("/:sessionId/stop", h.StopSessionAgent)
	g.POST("/:sessionId/pause", h.PauseSession)
	g.GET("/:sessionId/sandbox-domains", h.GetSandboxDomains)
	g.DELETE("/:sessionId", h.DeleteSession)

	// Codex device auth workloads are manager-level operations addressed by the
	// parent through the outbound control tunnel, exactly like session deletion.
	// They use the same HMAC middleware as /api/v1/sessions.
	auth := e.Group("/api/v1/codex-device-auth")
	auth.Use(h.hmacMiddleware())
	auth.POST("", h.StartCodexDeviceAuth)
	auth.DELETE("/:attemptId", h.CancelCodexDeviceAuth)

	if _, ok := h.sessionManager.(operationalProvider); ok {
		management := e.Group("/internal/esm-management")
		management.Use(h.hmacMiddleware())
		management.GET("/status", h.GetOperationalStatus)
		management.GET("/logs", h.GetOperationalLogs)
		management.DELETE("/runners/:runnerId", h.DeleteOperationalRunner)
	}

	if authorizer, ok := h.sessionManager.(interface {
		AuthorizeWorkloadIdentity(core.WorkloadIdentitySubject) (string, error)
	}); ok {
		e.POST(esmcontrol.WorkloadIdentityPath, func(c echo.Context) error {
			var subject core.WorkloadIdentitySubject
			if err := c.Bind(&subject); err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, "invalid workload identity subject")
			}
			revision, err := authorizer.AuthorizeWorkloadIdentity(subject)
			if errors.Is(err, core.ErrUnauthorized) {
				return echo.NewHTTPError(http.StatusForbidden, "workload identity is not allowed")
			}
			if err != nil {
				return echo.NewHTTPError(http.StatusServiceUnavailable, "workload identity configuration is unavailable").SetInternal(err)
			}
			return c.JSON(http.StatusOK, map[string]string{"revision": revision})
		}, h.hmacMiddleware())
	}

	// Runtime traffic is addressed by the parent as
	// /<remote-id>/<agent-endpoint>, rather than through the management API
	// prefix. Register the finite AgentAPI/ACP surface explicitly. Echo's final
	// path parameter is greedy, so even /:sessionId/:endpoint would also match
	// /internal/session-state/... and steal provisioner callbacks.
	for _, endpoint := range []string{
		"health", "status", "session", "messages", "message", "rpc", "sse",
		"events", "tool_status", "action", "stop", "herdr/rpc",
	} {
		e.Any("/:sessionId/"+endpoint, h.ProxySession, h.hmacMiddleware())
	}

	log.Printf("[SESSION_MANAGER] Registered routes under /api/v1/sessions")
	return nil
}

// GetSandboxDomains exposes network-filter observations over the
// HMAC-authenticated manager control surface. The parent API authorizes the
// durable public session route before issuing this execution-plane read.
func (h *Handlers) GetSandboxDomains(c echo.Context) error {
	reader, ok := h.sessionManager.(repositories.SessionSandboxDomainReader)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "sandbox domains are not supported")
	}
	id := c.Param("sessionId")
	session := h.sessionManager.GetSession(id)
	if session == nil {
		return echo.NewHTTPError(http.StatusNotFound)
	}
	runtimeCtx, authorized := auth.SandboxDomainESMRead(c.Request(), session, h.hmacSecret)
	if !authorized {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	domains, err := reader.GetSessionSandboxDomains(runtimeCtx, id)
	if err != nil {
		log.Printf("[SESSION_MANAGER] Sandbox domain read failed for %s: %v", c.Param("sessionId"), err)
		return echo.NewHTTPError(http.StatusServiceUnavailable, "sandbox domains are unavailable")
	}
	if !auth.SandboxDomainRuntimeMatches(runtimeCtx, auth.SandboxDomainSessionTarget(h.sessionManager.GetSession(id))) {
		return echo.NewHTTPError(http.StatusConflict)
	}
	return c.JSON(http.StatusOK, domains)
}

func (h *Handlers) CreateContextSnapshot(c echo.Context) error {
	if c.Request().Header.Get("X-CCPlant-Template-Snapshot-Ready") == "1" {
		return c.NoContent(http.StatusNoContent)
	}
	if creator, ok := h.sessionManager.(repositories.SessionContextSnapshotCreator); ok {
		if err := creator.CreateSessionContextSnapshot(c.Request().Context(), c.Param("sessionId"), c.Param("snapshotId")); err != nil {
			if errors.Is(err, repositories.ErrWorkspaceSnapshotsDisabled) {
				return echo.NewHTTPError(http.StatusNotImplemented, err.Error())
			}
			log.Printf("[SESSION_MANAGER] Context snapshot %s for session %s failed: %v", c.Param("snapshotId"), c.Param("sessionId"), err)
			return err
		}
		return c.NoContent(http.StatusNoContent)
	}
	checkpointer, ok := h.sessionManager.(repositories.SessionCheckpointer)
	if !ok || h.stateStore == nil {
		return echo.NewHTTPError(http.StatusNotImplemented, "session context snapshots are not supported")
	}
	if err := checkpointer.CheckpointSessionState(c.Request().Context(), c.Param("sessionId")); err != nil {
		return err
	}
	snapshot, err := h.stateStore.Load(c.Request().Context(), c.Param("sessionId"))
	if err != nil {
		return err
	}
	defer snapshot.Close()
	if err := h.stateStore.Save(c.Request().Context(), c.Param("snapshotId"), snapshot); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) DeleteContextSnapshot(c echo.Context) error {
	deleter, ok := h.stateStore.(services.SessionStateDeleter)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "session context snapshot deletion is not supported")
	}
	if err := deleter.Delete(c.Request().Context(), c.Param("snapshotId")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// DeleteOperationalRunner removes the complete workload through the session
// manager's normal deletion path. Kubernetes managers therefore delete the
// Service, Deployment/Pod, PVC, provision request, and every session-labelled
// Secret instead of only terminating the Pod.
func (h *Handlers) DeleteOperationalRunner(c echo.Context) error {
	runnerID := strings.TrimSpace(c.Param("runnerId"))
	if runnerID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "runnerId is required")
	}
	if err := h.sessionManager.DeleteSession(runnerID); err != nil {
		if strings.Contains(err.Error(), "not found") {
			return c.NoContent(http.StatusNotFound)
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete runner").SetInternal(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) GetOperationalStatus(c echo.Context) error {
	provider, ok := h.sessionManager.(operationalProvider)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "operational status is unavailable")
	}
	status, err := provider.OperationalStatus(c.Request().Context(), c.QueryParams()["pool"])
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to inspect session manager").SetInternal(err)
	}
	return c.JSON(http.StatusOK, status)
}

func (h *Handlers) GetOperationalLogs(c echo.Context) error {
	provider, ok := h.sessionManager.(operationalProvider)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "operational logs are unavailable")
	}
	tail, _ := strconv.Atoi(c.QueryParam("tail"))
	if tail < 1 || tail > 5000 {
		tail = 200
	}
	lines, source, err := provider.OperationalLogs(c.Request().Context(), c.QueryParam("runner_id"), c.QueryParam("session_id"), tail)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to read logs").SetInternal(err)
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"lines": lines, "source": source})
}

func (h *Handlers) ResumeSession(c echo.Context) error {
	var settings *sessionsettings.SessionSettings
	if c.Request().ContentLength != 0 {
		settings = &sessionsettings.SessionSettings{}
		if err := c.Bind(settings); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid resume settings")
		}
	}
	session, restoring, err := h.resumeWorkload(c.Request().Context(), c.Param("sessionId"), settings)
	if httpErr, ok := err.(*echo.HTTPError); ok {
		return httpErr
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, err.Error())
	}
	status := "active"
	code := http.StatusOK
	if restoring {
		status = "resuming"
		code = http.StatusAccepted
		c.Response().Header().Set("Retry-After", "2")
	} else if session != nil {
		status = session.Status()
	}
	return c.JSON(code, map[string]string{"session_id": c.Param("sessionId"), "status": status})
}

func (h *Handlers) resumeWorkload(ctx context.Context, sessionID string, settings *sessionsettings.SessionSettings) (entities.Session, bool, error) {
	if resumer, ok := h.sessionManager.(parentResumer); ok {
		return resumer.ResumeParentSession(ctx, sessionID, settings)
	}
	if settings != nil {
		if preparer, ok := h.sessionManager.(repositories.SessionResumePreparer); ok {
			if err := preparer.PrepareSessionResume(ctx, sessionID, settings); err != nil {
				return nil, false, err
			}
		}
	}
	ensurer, ok := h.sessionManager.(repositories.SessionWorkloadEnsurer)
	if !ok {
		return nil, false, echo.NewHTTPError(http.StatusNotImplemented, "session resume is not supported")
	}
	return ensurer.EnsureSessionWorkload(ctx, sessionID)
}

func (h *Handlers) SuspendSession(c echo.Context) error {
	if c.Request().ContentLength == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "suspend settings are required")
	}
	var settings sessionsettings.SessionSettings
	if err := c.Bind(&settings); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid suspend settings")
	}
	if suspender, ok := h.sessionManager.(parentSuspender); ok {
		if err := suspender.SuspendSessionWithSettings(c.Request().Context(), c.Param("sessionId"), &settings); err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, err.Error())
		}
		return c.NoContent(http.StatusNoContent)
	}
	preparer, ok := h.sessionManager.(repositories.SessionResumePreparer)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "session resume preparation is not supported")
	}
	if err := preparer.PrepareSessionResume(c.Request().Context(), c.Param("sessionId"), &settings); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, err.Error())
	}
	suspender, ok := h.sessionManager.(repositories.SessionSuspender)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "session suspend is not supported")
	}
	if err := suspender.SuspendSession(c.Request().Context(), c.Param("sessionId")); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, err.Error())
	}
	return c.NoContent(http.StatusNoContent)
}

// ProxySession forwards an authenticated parent request to the concrete
// session runtime while preserving streaming responses such as SSE.
func (h *Handlers) ProxySession(c echo.Context) error {
	sessionID := c.Param("sessionId")
	session := h.sessionManager.GetSession(sessionID)
	if session == nil {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}
	if session.Status() == "suspended" && h.workloadSuspended(c.Request().Context(), sessionID) {
		return suspendedSessionResponse(c, sessionID)
	}
	addr := strings.TrimSpace(session.Addr())
	if addr == "" {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session runtime is not ready")
	}
	target, err := url.Parse(addr)
	if err != nil || target.Host == "" {
		if parsed, parseErr := url.Parse("http://" + addr); parseErr == nil {
			target = parsed
			err = parseErr
		}
	}
	if err != nil || target == nil || target.Host == "" {
		return echo.NewHTTPError(http.StatusInternalServerError, "invalid session runtime address")
	}
	suffix := strings.TrimPrefix(c.Request().URL.Path, "/"+sessionID+"/")
	target = sessionProxyTarget(target, suffix)

	proxy := httputil.NewSingleHostReverseProxy(target)
	if runtime, ok := session.(interface{ RuntimeProxyTransport() http.RoundTripper }); ok {
		proxy.Transport = runtime.RuntimeProxyTransport()
	}
	proxy.FlushInterval = -1
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		req.URL.Path = "/" + strings.TrimPrefix(suffix, "/")
		req.URL.RawPath = ""
		req.Host = target.Host
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, proxyErr error) {
		if h.workloadSuspended(req.Context(), sessionID) {
			_ = suspendedSessionResponse(c, sessionID)
			return
		}
		log.Printf("[SESSION_MANAGER] Proxy session %s failed: %v", sessionID, proxyErr)
		http.Error(w, "session runtime unavailable", http.StatusBadGateway)
	}
	proxy.ServeHTTP(c.Response(), c.Request())
	return nil
}

func sessionProxyTarget(target *url.URL, suffix string) *url.URL {
	if suffix != "herdr/rpc" {
		return target
	}
	targetCopy := *target
	targetCopy.Host = net.JoinHostPort(target.Hostname(), "9001")
	return &targetCopy
}

func (h *Handlers) workloadSuspended(ctx context.Context, sessionID string) bool {
	reporter, ok := h.sessionManager.(workloadSuspensionReporter)
	if !ok {
		return false
	}
	suspended, err := reporter.SessionWorkloadSuspended(ctx, sessionID)
	if err != nil {
		log.Printf("[SESSION_MANAGER] Inspect workload of session %s failed: %v", sessionID, err)
		return false
	}
	return suspended
}

func suspendedSessionResponse(c echo.Context, sessionID string) error {
	return c.JSON(http.StatusConflict, map[string]interface{}{
		"error": map[string]string{"code": "session_suspended", "message": "Session workload is suspended", "session_id": sessionID, "status": "suspended"},
	})
}

// ---------------------------------------------------------------------------
// HMAC middleware
// ---------------------------------------------------------------------------

// hmacMiddleware verifies X-Hub-Signature-256 and X-Timestamp on every request.
// The signature must cover "METHOD\nPATH?QUERY\nTIMESTAMP\nBODY".
// Requests missing X-Timestamp or carrying an expired timestamp are rejected.
func (h *Handlers) hmacMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			sig := c.Request().Header.Get("X-Hub-Signature-256")
			if sig == "" {
				return echo.NewHTTPError(http.StatusUnauthorized, "missing X-Hub-Signature-256 header")
			}

			ts := c.Request().Header.Get(hmacutil.TimestampHeader)
			if ts == "" {
				return echo.NewHTTPError(http.StatusUnauthorized, "missing "+hmacutil.TimestampHeader+" header")
			}

			// Validate timestamp to prevent replay attacks.
			if err := hmacutil.ValidateTimestamp(ts); err != nil {
				log.Printf("[SESSION_MANAGER] Timestamp validation failed for %s %s: %v",
					c.Request().Method, c.Request().URL.Path, err)
				return echo.NewHTTPError(http.StatusUnauthorized, "invalid or expired timestamp")
			}

			// Read body and immediately restore it for downstream handlers.
			body, err := io.ReadAll(c.Request().Body)
			if err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, "failed to read request body")
			}
			c.Request().Body = io.NopCloser(bytes.NewReader(body))

			pathWithQuery := c.Request().URL.RequestURI()
			msg := hmacutil.BuildMessage(c.Request().Method, pathWithQuery, ts, body)
			if !hmacutil.Verify(h.hmacSecret, msg, sig) {
				log.Printf("[SESSION_MANAGER] HMAC verification failed for %s %s",
					c.Request().Method, c.Request().URL.Path)
				return echo.NewHTTPError(http.StatusUnauthorized, "invalid signature")
			}

			return next(c)
		}
	}
}

// ---------------------------------------------------------------------------
// Request / Response types
// ---------------------------------------------------------------------------

// CreateSessionResponse is returned after successful session creation.
type CreateSessionResponse struct {
	SessionID string `json:"session_id"`
}

// SessionInfo is a lightweight session representation returned by list/get.
type SessionInfo struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// ListSessionsResponse wraps the list of sessions.
type ListSessionsResponse struct {
	Sessions []SessionInfo `json:"sessions"`
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// CreateSession handles POST /api/v1/sessions.
//
// Body: sessionsettings.SessionSettings JSON (pre-built by upstream 親プロキシ).
// The settings are used verbatim as the provision payload; no local secrets
// are resolved on External Session Manager.
func (h *Handlers) CreateSession(c echo.Context) error {
	var settings sessionsettings.SessionSettings
	if err := c.Bind(&settings); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
	}

	if settings.Session.UserID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "session.user_id is required")
	}

	sessionID := uuid.New().String()

	// Reconstruct a minimal RunServerRequest from the settings metadata.
	// Secrets are NOT re-resolved here — they are already embedded in settings.Env.
	req := &entities.RunServerRequest{
		UserID:            settings.Session.UserID,
		Scope:             entities.ResourceScope(settings.Session.Scope),
		TeamID:            settings.Session.TeamID,
		AgentType:         settings.Session.AgentType,
		Teams:             settings.Session.Teams,
		InitialMessage:    settings.InitialMessage,
		ProvisionSettings: &settings,
	}
	if settings.Repository != nil {
		req.RepoInfo = &entities.RepositoryInfo{
			FullName: settings.Repository.FullName,
			CloneDir: settings.Repository.CloneDir,
			Branch:   settings.Repository.Branch,
			PR:       settings.Repository.PR,
		}
	}

	session, err := h.sessionManager.CreateSession(c.Request().Context(), sessionID, req, nil)
	if err != nil {
		log.Printf("[SESSION_MANAGER] Failed to create session %s: %v", sessionID, err)
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("failed to create session: %v", err))
	}

	log.Printf("[SESSION_MANAGER] Created session %s for user %s", session.ID(), settings.Session.UserID)
	return c.JSON(http.StatusCreated, CreateSessionResponse{SessionID: session.ID()})
}

// ListSessions handles GET /api/v1/sessions.
//
// Optional query parameters:
//   - user_id  : filter by user ID
//   - scope    : "user" or "team"
//   - team_id  : filter by team ID (e.g., "org/team-slug")
//   - status   : filter by session status (e.g., "running", "stopped")
func (h *Handlers) ListSessions(c echo.Context) error {
	filter := entities.SessionFilter{}

	if userID := c.QueryParam("user_id"); userID != "" {
		filter.UserID = userID
	}
	if scope := c.QueryParam("scope"); scope != "" {
		filter.Scope = entities.ResourceScope(scope)
	}
	if teamID := c.QueryParam("team_id"); teamID != "" {
		filter.TeamID = teamID
	}
	if status := c.QueryParam("status"); status != "" {
		filter.Status = status
	}

	sessions := h.sessionManager.ListSessions(filter)

	infos := make([]SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		infos = append(infos, SessionInfo{
			ID:        s.ID(),
			UserID:    s.UserID(),
			Status:    strings.ToLower(string(s.Status())),
			CreatedAt: s.StartedAt(),
		})
	}

	return c.JSON(http.StatusOK, ListSessionsResponse{Sessions: infos})
}

// StartCodexDeviceAuth handles POST /api/v1/codex-device-auth.
//
// Body: codexauth.WorkloadRequest JSON. The manager creates a purpose-built,
// short-lived authentication Pod; the worker reports its challenge and result
// directly back to the parent callback URL carried in the request.
func (h *Handlers) StartCodexDeviceAuth(c echo.Context) error {
	launcher, ok := h.sessionManager.(codexauth.WorkloadLauncher)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "codex device auth workloads are not supported")
	}
	var request codexauth.WorkloadRequest
	if err := c.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
	}
	if request.AttemptID == "" || request.CallbackURL == "" || request.Token == "" || request.ExpiresAt.IsZero() {
		return echo.NewHTTPError(http.StatusBadRequest, "attempt_id, callback_url, token, and expires_at are required")
	}
	if err := launcher.StartCodexDeviceAuth(c.Request().Context(), request); err != nil {
		log.Printf("[SESSION_MANAGER] Failed to start codex device auth attempt %s: %v", request.AttemptID, err)
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("failed to start codex device auth workload: %v", err))
	}
	log.Printf("[SESSION_MANAGER] Started codex device auth attempt %s", request.AttemptID)
	return c.NoContent(http.StatusAccepted)
}

// CancelCodexDeviceAuth handles DELETE /api/v1/codex-device-auth/:attemptId.
func (h *Handlers) CancelCodexDeviceAuth(c echo.Context) error {
	launcher, ok := h.sessionManager.(codexauth.WorkloadLauncher)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "codex device auth workloads are not supported")
	}
	attemptID := c.Param("attemptId")
	if attemptID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "attemptId is required")
	}
	if err := launcher.CancelCodexDeviceAuth(c.Request().Context(), attemptID); err != nil {
		log.Printf("[SESSION_MANAGER] Failed to cancel codex device auth attempt %s: %v", attemptID, err)
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("failed to cancel codex device auth workload: %v", err))
	}
	return c.NoContent(http.StatusNoContent)
}

// GetSession handles GET /api/v1/sessions/:sessionId.
func (h *Handlers) GetSession(c echo.Context) error {
	sessionID := c.Param("sessionId")
	if sessionID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "sessionId is required")
	}

	session := h.sessionManager.GetSession(sessionID)
	if session == nil {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}

	return c.JSON(http.StatusOK, SessionInfo{
		ID:        session.ID(),
		UserID:    session.UserID(),
		Status:    strings.ToLower(string(session.Status())),
		CreatedAt: session.StartedAt(),
	})
}

// DeleteSession handles DELETE /api/v1/sessions/:sessionId.
func (h *Handlers) DeleteSession(c echo.Context) error {
	sessionID := c.Param("sessionId")
	if sessionID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "sessionId is required")
	}

	if err := h.sessionManager.DeleteSession(sessionID); err != nil {
		// Surface "not found" as 404 so callers can distinguish it from real errors.
		if strings.Contains(err.Error(), "not found") {
			return echo.NewHTTPError(http.StatusNotFound, fmt.Sprintf("session not found: %s", sessionID))
		}
		log.Printf("[SESSION_MANAGER] Failed to delete session %s: %v", sessionID, err)
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("failed to delete session: %v", err))
	}

	log.Printf("[SESSION_MANAGER] Deleted session %s", sessionID)
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) RestartSession(c echo.Context) error {
	manager, ok := h.sessionManager.(repositories.SessionRestarter)
	if !ok {
		return echo.NewHTTPError(501, "session restart is not supported")
	}
	var settings sessionsettings.SessionSettings
	if err := c.Bind(&settings); err != nil {
		return echo.NewHTTPError(400, "invalid restart settings")
	}
	id := c.Request().Header.Get("Idempotency-Key")
	if id == "" {
		return echo.NewHTTPError(400, "Idempotency-Key is required")
	}
	if err := manager.RestartSession(c.Request().Context(), c.Param("sessionId"), id, &settings); err != nil {
		return echo.NewHTTPError(503, "session restart failed").SetInternal(err)
	}
	return c.NoContent(204)
}
func (h *Handlers) PauseSession(c echo.Context) error {
	manager, ok := h.sessionManager.(repositories.SessionRestarter)
	if !ok {
		return echo.NewHTTPError(501, "session pause is not supported")
	}
	// Parent-owned allocations do not have settings in the manager until an
	// explicit lifecycle operation. Persist the running snapshot before pausing.
	if c.Request().ContentLength != 0 {
		var current sessionsettings.SessionSettings
		if err := c.Bind(&current); err != nil {
			return echo.NewHTTPError(400, "invalid current settings")
		}
		if pauser, ok := h.sessionManager.(repositories.RequestPauser); ok {
			if err := pauser.PauseRequest(c.Request().Context(), c.Param("sessionId"), c.Request().Header.Get("Idempotency-Key"), &current); err != nil {
				return echo.NewHTTPError(503, "session pause failed").SetInternal(err)
			}
			return c.NoContent(204)
		}
		if pauser, ok := h.sessionManager.(parentPauser); ok {
			if err := pauser.PauseSessionWithSettings(c.Request().Context(), c.Param("sessionId"), &current); err != nil {
				return echo.NewHTTPError(503, "session pause failed").SetInternal(err)
			}
			return c.NoContent(204)
		}
		preparer, ok := h.sessionManager.(repositories.SessionResumePreparer)
		if !ok {
			return echo.NewHTTPError(501, "session resume preparation unavailable")
		}
		if err := preparer.PrepareSessionResume(c.Request().Context(), c.Param("sessionId"), &current); err != nil {
			return echo.NewHTTPError(503, "failed to preserve current settings").SetInternal(err)
		}
	}
	if err := manager.PauseSession(c.Request().Context(), c.Param("sessionId")); err != nil {
		return echo.NewHTTPError(503, "session pause failed").SetInternal(err)
	}
	return c.NoContent(204)
}

func (h *Handlers) ValidateRestart(c echo.Context) error {
	m, ok := h.sessionManager.(repositories.SessionRestarter)
	if !ok {
		return echo.NewHTTPError(501, "restart unavailable")
	}
	input := sessionsettings.RestartValidationRequest{SessionSettings: &sessionsettings.SessionSettings{}}
	if err := c.Bind(&input); err != nil {
		return echo.NewHTTPError(400, "invalid settings")
	}
	var err error
	if input.CurrentSettings != nil {
		validator, ok := h.sessionManager.(interface {
			ValidateSessionRestartWithCurrent(context.Context, string, *sessionsettings.SessionSettings, *sessionsettings.SessionSettings) error
		})
		if !ok {
			return echo.NewHTTPError(501, "pooled session restart validation unavailable")
		}
		err = validator.ValidateSessionRestartWithCurrent(c.Request().Context(), c.Param("sessionId"), input.CurrentSettings, input.SessionSettings)
	} else {
		err = m.ValidateSessionRestart(c.Request().Context(), c.Param("sessionId"), input.SessionSettings)
	}
	if err != nil {
		return echo.NewHTTPError(422, err.Error())
	}
	return c.NoContent(204)
}
func (h *Handlers) StopSessionAgent(c echo.Context) error {
	if err := h.sessionManager.StopAgent(c.Request().Context(), c.Param("sessionId")); err != nil {
		return echo.NewHTTPError(503, "failed to stop agent")
	}
	return c.NoContent(204)
}
