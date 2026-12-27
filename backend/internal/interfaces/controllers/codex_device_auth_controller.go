package controllers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

const (
	// Codex device codes stay valid for 15 minutes, so the attempt must not
	// expire earlier than the code the user is asked to enter.
	deviceAuthTTL          = 15 * time.Minute
	maxDeviceAuthBodyBytes = 64 << 10
	maxAuthJSONBytes       = 32 << 10
)

type deviceAuthAttempt struct {
	ManagerID, Scope string
	ID               string
	UserID           string
	CredentialName   string
	TokenHash        [sha256.Size]byte
	Status           string
	Finalizing       bool
	Challenge        codexauth.Challenge
	ExpiresAt        time.Time
	Input            string
	InputVersion     int64
	ErrorCode        string
	ErrorMessage     string
	mu               sync.RWMutex
}

type CodexDeviceAuthController struct {
	antigravity     bool
	startMu         sync.Mutex
	repo            repositories.CredentialsRepository
	launcher        codexauth.WorkloadLauncher
	store           codexauth.AttemptStore
	callbackBaseURL string
	attempts        sync.Map // attempt ID -> *deviceAuthAttempt
	active          sync.Map // credential name -> attempt ID
	userLatest      sync.Map // user ID -> attempt ID; legacy poll compatibility
}

func NewCodexDeviceAuthController(repo repositories.CredentialsRepository, launchers ...codexauth.WorkloadLauncher) *CodexDeviceAuthController {
	c := &CodexDeviceAuthController{repo: repo}
	if len(launchers) > 0 {
		c.launcher = launchers[0]
	}
	return c
}

func (c *CodexDeviceAuthController) WithAttemptStore(store codexauth.AttemptStore) *CodexDeviceAuthController {
	c.store = store
	return c
}

// WithCallbackBaseURL pins the base URL that Codex device auth workers use to
// report their challenge and result. Workloads that run inside the session
// cluster cannot necessarily reach the browser-facing host (for example when
// the UI is published behind an authentication proxy), so deployments may pin
// a directly reachable API origin instead of relying on the request headers.
func (c *CodexDeviceAuthController) WithCallbackBaseURL(baseURL string) *CodexDeviceAuthController {
	c.callbackBaseURL = strings.TrimSpace(baseURL)
	return c
}

func (c *CodexDeviceAuthController) GetName() string { return "CodexDeviceAuthController" }

type StartDeviceAuthRequest struct {
	Scope     string `json:"scope,omitempty"`
	TeamID    string `json:"team_id,omitempty"`
	Replace   bool   `json:"replace,omitempty"`
	ManagerID string `json:"manager_id,omitempty"`
}

type StartDeviceAuthResponse struct {
	AttemptID       string    `json:"attempt_id"`
	Status          string    `json:"status"`
	UserCode        string    `json:"user_code,omitempty"`
	VerificationURI string    `json:"verification_uri,omitempty"`
	ExpiresAt       time.Time `json:"expires_at"`
	PollAfterMS     int       `json:"poll_after_ms"`
	ErrorCode       string    `json:"error_code,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
}

type PollDeviceAuthResponse struct {
	Status string `json:"status"`
}

type CodexAuthConfigResponse struct {
	Configured    bool   `json:"configured"`
	ExecutionMode string `json:"execution_mode,omitempty"`
}

// workloadAvailability is implemented by launchers that can report whether an
// execution plane is currently reachable.
type workloadAvailability interface {
	Available(context.Context) bool
}

type subjectWorkloadAvailability interface {
	AvailableForSubject(context.Context, sessionrunnercore.Subject) bool
}

func (c *CodexDeviceAuthController) authorizeAttempt(ctx context.Context, codexOp, antigravityOp entities.Permission, owner, id, scope, credential, manager string) (context.Context, bool) {
	if c.antigravity {
		return auth.AuthorizeAntigravity(ctx, antigravityOp, owner, id, scope, credential, manager)
	}
	return auth.AuthorizeCodex(ctx, codexOp, owner, id, scope, credential, manager)
}

func (c *CodexDeviceAuthController) GetConfig(ctx echo.Context) error {
	if auth.GetUserFromContext(ctx) == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}
	{
		user := auth.GetUserFromContext(ctx)
		subject := deviceAuthSubject(user, StartDeviceAuthRequest{Scope: ctx.QueryParam("scope"), TeamID: ctx.QueryParam("team_id")})
		if _, ok := c.authorizeAttempt(ctx.Request().Context(), entities.PermissionCodexConfig, entities.PermissionAntigravityConfig, string(user.ID()), "", string(subject.Type), subject.ID, ""); !ok {
			return echo.ErrForbidden
		}
	}
	configured := c.launcher != nil
	if configured && auth.GetUserFromContext(ctx) != nil {
		request := StartDeviceAuthRequest{Scope: strings.TrimSpace(ctx.QueryParam("scope")), TeamID: strings.TrimSpace(ctx.QueryParam("team_id"))}
		if provider, ok := c.launcher.(subjectWorkloadAvailability); ok {
			configured = provider.AvailableForSubject(ctx.Request().Context(), deviceAuthSubject(auth.GetUserFromContext(ctx), request))
		} else if provider, ok := c.launcher.(workloadAvailability); ok {
			configured = provider.Available(ctx.Request().Context())
		}
	}
	return ctx.JSON(http.StatusOK, CodexAuthConfigResponse{Configured: configured, ExecutionMode: "auth_workload"})
}

func (c *CodexDeviceAuthController) StartDeviceAuth(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}
	if c.launcher == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Codex device auth workload is unavailable")
	}
	var req StartDeviceAuthRequest
	if ctx.Request().ContentLength != 0 {
		if err := ctx.Bind(&req); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
		}
	}
	credentialName, err := deviceAuthCredentialName(user, req)
	if err != nil {
		return err
	}
	subject := deviceAuthSubject(user, req)
	manager := strings.TrimSpace(req.ManagerID)
	authorize := func() (context.Context, bool) {
		return c.authorizeAttempt(ctx.Request().Context(), entities.PermissionCodexCreate, entities.PermissionAntigravityCreate, string(user.ID()), "", string(subject.Type), credentialName, manager)
	}
	if _, ok := authorize(); !ok {
		return echo.ErrForbidden
	}
	if resolver, ok := c.launcher.(interface {
		ResolveCodexManager(context.Context, sessionrunnercore.Subject, string) (string, error)
	}); ok {
		manager, err = resolver.ResolveCodexManager(ctx.Request().Context(), subject, manager)
		if err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "No authorized Manager")
		}
	}
	start, ok := authorize()
	if !ok {
		return echo.ErrForbidden
	}
	if c.store == nil {
		c.startMu.Lock()
		defer c.startMu.Unlock()
	}
	if prior, loaded := c.activeAttempt(start, credentialName); loaded {
		if !req.Replace {
			return echo.NewHTTPError(http.StatusConflict, "Codex device auth is already in progress")
		}
		cancel, ok := c.authorizeAttempt(ctx.Request().Context(), entities.PermissionCodexCancel, entities.PermissionAntigravityCancel, string(user.ID()), prior.ID, "", "", "")
		if !ok || prior.UserID != string(user.ID()) || prior.ManagerID != manager {
			return echo.ErrForbidden
		}
		cancel, ok = auth.BindCodexAttempt(cancel, durableAttempt(prior))
		if !ok || c.cancelAttempt(cancel, prior.ID) != nil {
			return echo.ErrConflict
		}
	}
	token, tokenHash, err := newDeviceAuthToken()
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to create device auth token")
	}
	prefix, provider, ttl := "cda-", "codex", deviceAuthTTL
	if c.antigravity {
		prefix, provider, ttl = "aga-", "antigravity", antigravityAuthTTL
	}
	attemptID := prefix + strings.ReplaceAll(uuid.NewString(), "-", "")
	attempt := &deviceAuthAttempt{ID: attemptID, ManagerID: manager, Scope: string(subject.Type), UserID: string(user.ID()), CredentialName: credentialName, TokenHash: tokenHash, Status: codexauth.StatusStarting, ExpiresAt: time.Now().UTC().Add(ttl)}
	start, ok = auth.BindCodexAttempt(start, durableAttempt(attempt))
	if !ok || !auth.CodexCreateAllowed(start, durableAttempt(attempt)) {
		return echo.ErrForbidden
	}
	log.Printf("[CODEX_DEVICE_AUTH] Created attempt %s for user=%s credential=%q", attemptID, user.ID(), credentialName)
	if c.store != nil {
		if err := c.store.Create(start, durableAttempt(attempt)); err != nil {
			log.Printf("[CODEX_DEVICE_AUTH] Failed to persist attempt %s: %v", attemptID, err)
			if err == codexauth.ErrAttemptActive {
				return echo.NewHTTPError(http.StatusConflict, "Codex device auth is already in progress")
			}
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to persist Codex device auth attempt")
		}
		log.Printf("[CODEX_DEVICE_AUTH] Persisted attempt %s with status=%s", attemptID, attempt.Status)
	}
	c.attempts.Store(attemptID, attempt)
	c.active.Store(credentialName, attemptID)
	c.userLatest.Store(attempt.UserID, attemptID)
	var callbackURL string
	if c.antigravity {
		callbackURL, err = antigravityCallbackURL(c.callbackBaseURL)
	} else {
		callbackURL, err = c.deviceAuthCallbackURL(ctx)
	}
	if err != nil {
		log.Printf("[CODEX_DEVICE_AUTH] Failed to build callback URL for attempt %s: %v", attemptID, err)
		_ = c.finishAttempt(context.WithoutCancel(start), attempt, codexauth.StatusFailed)
		if c.antigravity {
			return echo.NewHTTPError(http.StatusServiceUnavailable, err.Error())
		}
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	workload := codexauth.WorkloadRequest{
		AttemptID: attemptID, CallbackURL: callbackURL, Token: token, ExpiresAt: attempt.ExpiresAt,
		SubjectType: string(subject.Type), SubjectID: subject.ID,
	}
	workload.ManagerID = manager
	workload.Provider = provider
	if !auth.CodexDispatchAllowed(start, workload) {
		return echo.ErrForbidden
	}
	log.Printf("[CODEX_DEVICE_AUTH] Launching workload for attempt %s", attemptID)
	if err := c.launcher.StartCodexDeviceAuth(start, workload); err != nil {
		log.Printf("[AUTH_ATTEMPT] Failed to launch workload for attempt %s", attemptID)
		_ = c.finishAttempt(context.WithoutCancel(start), attempt, codexauth.StatusFailed)
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to start authentication workload")
	}
	log.Printf("[CODEX_DEVICE_AUTH] Workload accepted for attempt %s", attemptID)
	if c.antigravity {
		return ctx.JSON(http.StatusAccepted, antigravityResponse(attempt))
	}
	return ctx.JSON(http.StatusAccepted, responseForAttempt(attempt))
}

func deviceAuthSubject(user *entities.User, req StartDeviceAuthRequest) sessionrunnercore.Subject {
	if strings.TrimSpace(req.Scope) == string(entities.ScopeTeam) {
		return sessionrunnercore.Subject{Type: sessionrunnercore.SubjectTeam, ID: strings.TrimSpace(req.TeamID)}
	}
	return sessionrunnercore.Subject{Type: sessionrunnercore.SubjectUser, ID: string(user.ID())}
}

func (c *CodexDeviceAuthController) GetAttempt(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}
	request := ctx.Request().Context()
	{
		bound, ok := c.authorizeAttempt(request, entities.PermissionCodexRead, entities.PermissionAntigravityRead, string(user.ID()), ctx.Param("attemptId"), "", "", "")
		if !ok {
			return echo.ErrForbidden
		}
		request = bound
	}
	attempt, ok := c.loadAttempt(request, ctx.Param("attemptId"))
	if ok {
		request, ok = auth.BindCodexAttempt(request, durableAttempt(attempt))
	}
	if !ok || !user.OwnsResource(entities.UserID(attempt.UserID)) {
		return echo.NewHTTPError(http.StatusNotFound, "Codex device auth attempt not found")
	}
	attempt = c.expireAttempt(request, attempt)
	if c.antigravity {
		return ctx.JSON(http.StatusOK, antigravityResponse(attempt))
	}
	return ctx.JSON(http.StatusOK, responseForAttempt(attempt))
}

func (c *CodexDeviceAuthController) CancelAttempt(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}
	request := ctx.Request().Context()
	{
		bound, ok := c.authorizeAttempt(request, entities.PermissionCodexCancel, entities.PermissionAntigravityCancel, string(user.ID()), ctx.Param("attemptId"), "", "", "")
		if !ok {
			return echo.ErrForbidden
		}
		request = bound
	}
	attempt, ok := c.loadAttempt(request, ctx.Param("attemptId"))
	if ok {
		request, ok = auth.BindCodexAttempt(request, durableAttempt(attempt))
	}
	if !ok || !user.OwnsResource(entities.UserID(attempt.UserID)) {
		return echo.NewHTTPError(http.StatusNotFound, "Codex device auth attempt not found")
	}
	if err := c.cancelAttempt(request, attempt.ID); errors.Is(err, codexauth.ErrAttemptConflict) {
		return ctx.NoContent(http.StatusConflict)
	} else if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *CodexDeviceAuthController) PollDeviceAuth(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}
	request, ok := auth.AuthorizeCodex(ctx.Request().Context(), entities.PermissionCodexExchange, string(user.ID()), "", "", "", "")
	if !ok {
		return echo.ErrForbidden
	}
	attempt, ok := c.latestAttempt(request, string(user.ID()))
	if ok {
		request, ok = auth.BindCodexAttempt(request, durableAttempt(attempt))
	}
	if !ok {
		return ctx.JSON(http.StatusOK, PollDeviceAuthResponse{Status: "pending"})
	}
	attempt = c.expireAttempt(request, attempt)
	attempt.mu.RLock()
	status := attempt.Status
	attempt.mu.RUnlock()
	if status == codexauth.StatusStarting || status == codexauth.StatusWaitingForUser {
		status = "pending"
	}
	if status == codexauth.StatusFailed || status == codexauth.StatusCancelled {
		status = "denied"
	}
	return ctx.JSON(http.StatusOK, PollDeviceAuthResponse{Status: status})
}

func (c *CodexDeviceAuthController) ReportChallenge(ctx echo.Context) error {
	c.workerContext(ctx, false)
	attempt, ok := c.authorizeWorker(ctx)
	if !ok {
		log.Printf("[CODEX_DEVICE_AUTH] Rejected unauthorized challenge callback for attempt %s", ctx.Param("attemptId"))
		return ctx.NoContent(http.StatusUnauthorized)
	}
	var challenge codexauth.Challenge
	if err := bindLimitedJSON(ctx, &challenge); err != nil || challenge.UserCode == "" || !validVerificationURI(challenge.VerificationURI) {
		log.Printf("[CODEX_DEVICE_AUTH] Invalid challenge callback for attempt %s: %v", attempt.ID, err)
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid device auth challenge")
	}
	return c.recordChallenge(ctx, attempt, challenge, false)
}

func (c *CodexDeviceAuthController) recordChallenge(ctx echo.Context, attempt *deviceAuthAttempt, challenge codexauth.Challenge, repeat bool) error {
	_, err := c.mutateWorker(ctx, attempt, func(current *codexauth.Attempt) error {
		if !repeat && current.Status != codexauth.StatusStarting {
			return codexauth.ErrAttemptConflict
		}
		current.Challenge = challenge
		current.Status = codexauth.StatusWaitingForUser
		return nil
	})
	return authTransitionResponse(ctx, err)
}

func (c *CodexDeviceAuthController) ReportResult(ctx echo.Context) error {
	c.workerContext(ctx, true)
	attempt, ok := c.authorizeWorker(ctx)
	if !ok {
		log.Printf("[CODEX_DEVICE_AUTH] Rejected unauthorized result callback for attempt %s", ctx.Param("attemptId"))
		return ctx.NoContent(http.StatusUnauthorized)
	}
	var result codexauth.Result
	if err := bindLimitedJSON(ctx, &result); err != nil {
		log.Printf("[CODEX_DEVICE_AUTH] Invalid result callback for attempt %s: %v", attempt.ID, err)
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid device auth result")
	}
	if result.Status == codexauth.StatusAuthorized &&
		(len(result.AuthJSON) == 0 || len(result.AuthJSON) > maxAuthJSONBytes || !validAuthJSON(result.AuthJSON)) {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid auth.json")
	}
	status, err := c.recordResult(ctx, attempt, result, sessionsettings.FileTypeCodexAuth)
	if err == nil {
		c.cleanupCodex(context.WithoutCancel(ctx.Request().Context()), attempt)
		log.Printf("[CODEX_DEVICE_AUTH] Attempt %s finished with status=%s", attempt.ID, status)
	}
	return authTransitionResponse(ctx, err)
}

func (c *CodexDeviceAuthController) recordResult(ctx echo.Context, attempt *deviceAuthAttempt, result codexauth.Result, fileType string) (string, error) {
	status := result.Status
	if status != codexauth.StatusAuthorized {
		if status != codexauth.StatusDenied {
			status = codexauth.StatusFailed
		}
		finished, err := c.mutateWorker(ctx, attempt, func(current *codexauth.Attempt) error {
			endAuthAttempt(current, status, result.ErrorCode, result.ErrorMessage)
			return nil
		})
		if err != nil {
			return "", err
		}
		return status, c.releaseAttempt(ctx.Request().Context(), finished)
	}

	// Only the request that commits this transition may write credentials.
	// Cancellation, expiry and every other callback observe the reservation.
	reserved, err := c.mutateWorker(ctx, attempt, func(current *codexauth.Attempt) error {
		current.Finalizing = true
		return nil
	})
	if err != nil {
		return "", err
	}
	creds := entities.NewCredentials(attempt.CredentialName, json.RawMessage(result.AuthJSON))
	creds.SetFileType(fileType)
	// A failed storage response may follow a committed write. Keep the
	// reservation in that case so cancellation cannot race an uncertain save.
	saveCtx, stopSave := context.WithTimeout(context.Background(), 15*time.Second)
	defer stopSave()
	bound, ok := auth.CredentialAttemptContext(saveCtx, reserved, ctx.Param("attemptId"), bearerToken(ctx.Request()))
	if !ok || reserved.CredentialName != creds.Name() {
		return "", codexauth.ErrWorkerToken
	}
	if err := c.repo.Save(bound, creds); err != nil {
		return "", err
	}

	finalCtx, stopFinalizing := context.WithTimeout(context.WithoutCancel(ctx.Request().Context()), 10*time.Second)
	defer stopFinalizing()
	finished, err := c.mutateAttempt(finalCtx, attempt, func(current *codexauth.Attempt) error {
		if !current.Finalizing {
			return codexauth.ErrAttemptConflict
		}
		endAuthAttempt(current, codexauth.StatusAuthorized, "", "")
		return nil
	})
	if err != nil {
		return "", err
	}

	return status, c.releaseAttempt(ctx.Request().Context(), finished)
}

func (c *CodexDeviceAuthController) cleanupWorkload(ctx context.Context, a *deviceAuthAttempt, delay time.Duration) {
	if c.launcher != nil {
		time.AfterFunc(delay, func() {
			if err := c.cancelWorkload(ctx, a); err != nil {
				log.Printf("Failed to clean auth workload for attempt %s: %v", a.ID, err)
			}
		})
	}
}

func authTransitionResponse(ctx echo.Context, err error) error {
	switch {
	case err == nil:
		return ctx.NoContent(http.StatusNoContent)
	case errors.Is(err, codexauth.ErrWorkerToken), errors.Is(err, codexauth.ErrAttemptNotFound):
		return ctx.NoContent(http.StatusUnauthorized)
	case errors.Is(err, codexauth.ErrAttemptConflict):
		return ctx.NoContent(http.StatusConflict)
	default:
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to update authentication attempt").SetInternal(err)
	}
}

func (c *CodexDeviceAuthController) authorizeWorker(ctx echo.Context) (*deviceAuthAttempt, bool) {
	attempt, ok := c.loadAttempt(ctx.Request().Context(), ctx.Param("attemptId"))
	if !ok {
		return nil, false
	}
	{
		bound, valid := auth.BindCodexAttempt(ctx.Request().Context(), durableAttempt(attempt))
		if !valid {
			return nil, false
		}
		ctx.SetRequest(ctx.Request().WithContext(bound))
	}
	attempt.mu.RLock()
	defer attempt.mu.RUnlock()
	return attempt, matchesWorkerToken(ctx, attempt.TokenHash[:])
}

func matchesWorkerToken(ctx echo.Context, hash []byte) bool {
	token, ok := strings.CutPrefix(ctx.Request().Header.Get(echo.HeaderAuthorization), "Bearer ")
	candidate := sha256.Sum256([]byte(token))
	return ok && token != "" && subtle.ConstantTimeCompare(candidate[:], hash) == 1
}

func activeAuthAttempt(attempt *codexauth.Attempt) bool {
	return !attempt.Finalizing && (attempt.Status == codexauth.StatusStarting || attempt.Status == codexauth.StatusWaitingForUser)
}

func (c *CodexDeviceAuthController) mutateWorker(ctx echo.Context, attempt *deviceAuthAttempt, transition func(*codexauth.Attempt) error) (*codexauth.Attempt, error) {
	return c.mutateAttempt(ctx.Request().Context(), attempt, func(current *codexauth.Attempt) error {
		if !matchesWorkerToken(ctx, current.TokenHash) {
			return codexauth.ErrWorkerToken
		}
		if !activeAuthAttempt(current) || !time.Now().Before(current.ExpiresAt) {
			return codexauth.ErrAttemptConflict
		}
		return transition(current)
	})
}

func (c *CodexDeviceAuthController) cancelAttempt(ctx context.Context, id string) error {
	attempt, ok := c.loadAttempt(ctx, id)
	if !ok {
		return nil
	}
	if current := durableAttempt(attempt); !current.Finalizing && !activeAuthAttempt(current) {
		return nil
	}
	if err := c.finishAttempt(ctx, attempt, codexauth.StatusCancelled); err != nil {
		return err
	}
	if c.launcher != nil {
		return c.cancelWorkload(ctx, attempt)
	}
	return nil
}

func endAuthAttempt(attempt *codexauth.Attempt, status, code, message string) {
	attempt.Status = status
	attempt.Finalizing = false
	attempt.TokenHash = nil
	attempt.Input = ""
	attempt.ErrorCode = strings.TrimSpace(code)
	attempt.ErrorMessage = strings.TrimSpace(message)
}

func (c *CodexDeviceAuthController) finishAttempt(ctx context.Context, attempt *deviceAuthAttempt, status string) error {
	finished, err := c.mutateAttempt(ctx, attempt, func(current *codexauth.Attempt) error {
		if !activeAuthAttempt(current) {
			return codexauth.ErrAttemptConflict
		}
		endAuthAttempt(current, status, "", "")
		return nil
	})
	if errors.Is(err, codexauth.ErrAttemptConflict) && finished != nil && !finished.Finalizing {
		return nil
	}
	if err != nil {
		return err
	}
	return c.releaseAttempt(ctx, finished)
}

func (c *CodexDeviceAuthController) releaseAttempt(parent context.Context, attempt *codexauth.Attempt) error {
	c.active.CompareAndDelete(attempt.CredentialName, attempt.ID)
	if c.store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	return c.store.Release(ctx, attempt)
}

func (c *CodexDeviceAuthController) expireAttempt(ctx context.Context, attempt *deviceAuthAttempt) *deviceAuthAttempt {
	if time.Now().Before(attempt.ExpiresAt) {
		return attempt
	}
	_ = c.finishAttempt(ctx, attempt, codexauth.StatusFailed)
	if c.store != nil {
		if latest, ok := c.loadAttempt(ctx, attempt.ID); ok {
			return latest
		}
	}
	return attempt
}

// loadAttempt resolves an attempt by ID. When a durable store is configured it
// is authoritative: the parent API can serve the same attempt from several
// replicas, and a process-local snapshot may lag behind state written by
// another replica (for example the device challenge reported by the auth
// worker). Trusting the cached copy would leave the UI polling forever in the
// "starting" state, so every read goes back to the store and the cache is only
// used as a fallback when no store is configured.
func (c *CodexDeviceAuthController) loadAttempt(ctx context.Context, id string) (*deviceAuthAttempt, bool) {
	if c.store != nil {
		stored, err := c.store.Get(ctx, id)
		if err != nil {
			return nil, false
		}
		attempt := runtimeAttempt(stored)
		c.attempts.Store(id, attempt)
		return attempt, true
	}
	value, ok := c.attempts.Load(id)
	if !ok {
		return nil, false
	}
	return value.(*deviceAuthAttempt), true
}

func (c *CodexDeviceAuthController) activeAttempt(ctx context.Context, credentialName string) (*deviceAuthAttempt, bool) {
	if c.store != nil {
		attempt, err := c.store.ActiveByCredential(ctx, credentialName)
		if err == nil {
			return runtimeAttempt(attempt), true
		}
		return nil, false
	}
	value, ok := c.active.Load(credentialName)
	if !ok {
		return nil, false
	}
	return c.loadAttempt(ctx, value.(string))
}

func (c *CodexDeviceAuthController) latestAttempt(ctx context.Context, userID string) (*deviceAuthAttempt, bool) {
	if c.store != nil {
		attempt, err := c.store.LatestByUser(ctx, userID)
		if err == nil {
			return runtimeAttempt(attempt), true
		}
		return nil, false
	}
	id, ok := c.userLatest.Load(userID)
	if !ok {
		return nil, false
	}
	return c.loadAttempt(ctx, id.(string))
}

func (c *CodexDeviceAuthController) mutateAttempt(ctx context.Context, attempt *deviceAuthAttempt, transition func(*codexauth.Attempt) error) (*codexauth.Attempt, error) {
	original := transition
	transition = func(row *codexauth.Attempt) error {
		if row.ID != attempt.ID || row.UserID != attempt.UserID || row.ManagerID != attempt.ManagerID || row.Scope != attempt.Scope || row.CredentialName != attempt.CredentialName || !row.ExpiresAt.Equal(attempt.ExpiresAt) {
			return codexauth.ErrAttemptConflict
		}
		return original(row)
	}
	if c.store != nil {
		return c.store.Mutate(ctx, attempt.ID, transition)
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	current := snapshotAttempt(attempt)
	if !auth.CodexMutationAllowed(ctx, current) {
		return nil, codexauth.ErrAttemptConflict
	}
	before := *current
	if err := transition(current); err != nil {
		return current, err
	}
	if !auth.CodexTransitionAllowed(ctx, &before, current) {
		return nil, codexauth.ErrAttemptConflict
	}
	attempt.Status = current.Status
	attempt.Finalizing = current.Finalizing
	attempt.TokenHash = [sha256.Size]byte{}
	copy(attempt.TokenHash[:], current.TokenHash)
	attempt.Challenge = current.Challenge
	attempt.Input = current.Input
	attempt.InputVersion = current.InputVersion
	attempt.ErrorCode = current.ErrorCode
	attempt.ErrorMessage = current.ErrorMessage
	return current, nil
}

func durableAttempt(attempt *deviceAuthAttempt) *codexauth.Attempt {
	attempt.mu.RLock()
	defer attempt.mu.RUnlock()
	return snapshotAttempt(attempt)
}

func snapshotAttempt(attempt *deviceAuthAttempt) *codexauth.Attempt {
	return &codexauth.Attempt{ID: attempt.ID, ManagerID: attempt.ManagerID, Scope: attempt.Scope, UserID: attempt.UserID, CredentialName: attempt.CredentialName, TokenHash: append([]byte(nil), attempt.TokenHash[:]...), Status: attempt.Status, Finalizing: attempt.Finalizing, Challenge: attempt.Challenge, ExpiresAt: attempt.ExpiresAt, Input: attempt.Input, InputVersion: attempt.InputVersion, ErrorCode: attempt.ErrorCode, ErrorMessage: attempt.ErrorMessage}
}

func runtimeAttempt(attempt *codexauth.Attempt) *deviceAuthAttempt {
	r := &deviceAuthAttempt{ID: attempt.ID, ManagerID: attempt.ManagerID, Scope: attempt.Scope, UserID: attempt.UserID, CredentialName: attempt.CredentialName, Status: attempt.Status, Finalizing: attempt.Finalizing, Challenge: attempt.Challenge, ExpiresAt: attempt.ExpiresAt, Input: attempt.Input, InputVersion: attempt.InputVersion, ErrorCode: attempt.ErrorCode, ErrorMessage: attempt.ErrorMessage}
	copy(r.TokenHash[:], attempt.TokenHash)
	return r
}

func responseForAttempt(attempt *deviceAuthAttempt) StartDeviceAuthResponse {
	attempt.mu.RLock()
	defer attempt.mu.RUnlock()
	return StartDeviceAuthResponse{AttemptID: attempt.ID, Status: attempt.Status, UserCode: attempt.Challenge.UserCode, VerificationURI: attempt.Challenge.VerificationURI, ExpiresAt: attempt.ExpiresAt, PollAfterMS: 2000, ErrorCode: attempt.ErrorCode, ErrorMessage: attempt.ErrorMessage}
}

func deviceAuthCredentialName(user *entities.User, req StartDeviceAuthRequest) (string, error) {
	scope, teamID := strings.TrimSpace(req.Scope), strings.TrimSpace(req.TeamID)
	if scope == "" {
		scope = string(entities.ScopeUser)
	}
	switch scope {
	case string(entities.ScopeUser):
		if teamID != "" {
			return "", echo.NewHTTPError(http.StatusBadRequest, "team_id is only valid when scope is 'team'")
		}
		return string(user.ID()), nil
	case string(entities.ScopeTeam):
		if teamID == "" {
			return "", echo.NewHTTPError(http.StatusBadRequest, "team_id is required when scope is 'team'")
		}
		if !user.CanAccessTeam(teamID) {
			return "", echo.NewHTTPError(http.StatusForbidden, "Access denied: not a member of the specified team")
		}
		return teamID, nil
	default:
		return "", echo.NewHTTPError(http.StatusBadRequest, "scope must be 'user' or 'team'")
	}
}

func newDeviceAuthToken() (string, [sha256.Size]byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", [sha256.Size]byte{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	return token, sha256.Sum256([]byte(token)), nil
}

// deviceAuthCallbackURL resolves the callback URL advertised to the auth
// worker. The callback is security-sensitive because it receives credentials,
// so it must only be derived from trusted server-side configuration.
func (c *CodexDeviceAuthController) deviceAuthCallbackURL(ctx echo.Context) (string, error) {
	if base := strings.TrimSuffix(c.callbackBaseURL, "/"); base != "" {
		parsed, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("invalid Codex device auth callback base URL")
		}
		httpish := parsed.Scheme == "http" || parsed.Scheme == "https"
		if !httpish || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", fmt.Errorf("invalid Codex device auth callback base URL")
		}
		return base + "/internal/codex-device-auth", nil
	}
	return "", fmt.Errorf("device auth callback base URL is required")
}

// requestDerivedCallbackURL remains as a parser for compatibility checks. It
// is deliberately not used to select the credential callback destination.
func requestDerivedCallbackURL(ctx echo.Context) (string, error) {
	scheme := ctx.Request().Header.Get("X-Forwarded-Proto")
	if scheme == "" {
		scheme = ctx.Scheme()
	}
	host := ctx.Request().Header.Get("X-Forwarded-Host")
	if host == "" {
		host = ctx.Request().Host
	}
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("invalid callback scheme")
	}
	if host == "" || strings.ContainsAny(host, "\r\n/") {
		return "", fmt.Errorf("invalid callback host")
	}
	prefix := strings.TrimSuffix(ctx.Request().Header.Get("X-Forwarded-Prefix"), "/")
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") || strings.ContainsAny(prefix, "\r\n?#")) {
		return "", fmt.Errorf("invalid callback prefix")
	}
	return scheme + "://" + host + prefix + "/internal/codex-device-auth", nil
}

func validVerificationURI(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func validAuthJSON(raw []byte) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

func bindLimitedJSON(ctx echo.Context, value any) error {
	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxDeviceAuthBodyBytes)
	return json.NewDecoder(ctx.Request().Body).Decode(value)
}

func (c *CodexDeviceAuthController) workerContext(ctx echo.Context, result bool) {
	r := ctx.Request()
	ctx.SetRequest(r.WithContext(auth.CodexWorkerLookup(r.Context(), ctx.Param("attemptId"), bearerToken(r), result)))
}
func (c *CodexDeviceAuthController) cancelWorkload(ctx context.Context, a *deviceAuthAttempt) error {
	if bound, ok := c.launcher.(interface {
		CancelBoundCodex(context.Context, string, string) error
	}); ok {
		return bound.CancelBoundCodex(ctx, a.ID, a.ManagerID)
	}
	return c.launcher.CancelCodexDeviceAuth(ctx, a.ID)
}
func (c *CodexDeviceAuthController) cleanupCodex(ctx context.Context, a *deviceAuthAttempt) {
	if c.launcher != nil {
		go func() { _ = c.cancelWorkload(ctx, a) }()
	}
}
