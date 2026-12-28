package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

const antigravityAuthTTL = 15 * time.Minute
const maxAntigravityAuthBundleBytes = 768 << 10
const failedAntigravityWorkloadRetention = 10 * time.Minute

type AntigravityAuthController struct{ *CodexDeviceAuthController }

type AntigravityAuthResponse struct {
	AttemptID       string    `json:"attempt_id"`
	Status          string    `json:"status"`
	VerificationURI string    `json:"verification_uri,omitempty"`
	Transcript      string    `json:"transcript,omitempty"`
	ExpiresAt       time.Time `json:"expires_at"`
	PollAfterMS     int       `json:"poll_after_ms"`
	ErrorCode       string    `json:"error_code,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
}

type antigravityAuthInputRequest struct {
	Input string `json:"input"`
}
type antigravityAuthInputResponse struct {
	Input   string `json:"input"`
	Version int64  `json:"version"`
}

func NewAntigravityAuthController(repo repositories.CredentialsRepository, launcher codexauth.WorkloadLauncher) *AntigravityAuthController {
	base := NewCodexDeviceAuthController(repo, launcher)
	base.antigravity = true
	return &AntigravityAuthController{CodexDeviceAuthController: base}
}

func (c *AntigravityAuthController) GetName() string { return "AntigravityAuthController" }

func (c *AntigravityAuthController) StartSSO(ctx echo.Context) error {
	return c.StartDeviceAuth(ctx)
}

func (c *AntigravityAuthController) SubmitInput(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}
	bound, ok := auth.AuthorizeAntigravity(ctx.Request().Context(), entities.PermissionAntigravityInput, string(user.ID()), ctx.Param("attemptId"), "", "", "")
	if !ok {
		return echo.ErrForbidden
	}
	attempt, ok := c.loadAttempt(bound, ctx.Param("attemptId"))
	if ok {
		bound, ok = auth.BindCodexAttempt(bound, durableAttempt(attempt))
	}
	if !ok || !user.OwnsResource(entities.UserID(attempt.UserID)) {
		return echo.NewHTTPError(http.StatusNotFound, "Antigravity authentication attempt not found")
	}
	var request antigravityAuthInputRequest
	if err := bindLimitedJSON(ctx, &request); err != nil || strings.TrimSpace(request.Input) == "" || len(request.Input) > 8192 {
		return echo.NewHTTPError(http.StatusBadRequest, "Input is required")
	}
	value := strings.TrimSpace(request.Input)
	bound, ok = auth.BindAntigravityInput(bound, value)
	if !ok {
		return echo.ErrForbidden
	}
	_, err := c.mutateAttempt(bound, attempt, func(current *codexauth.Attempt) error {
		if current.Finalizing || current.Status != codexauth.StatusWaitingForUser || !time.Now().Before(current.ExpiresAt) {
			return codexauth.ErrAttemptConflict
		}
		current.Input = value
		current.InputVersion++
		return nil
	})
	return authTransitionResponse(ctx, err)
}

func (c *AntigravityAuthController) WorkerInput(ctx echo.Context) error {
	r := ctx.Request()
	ctx.SetRequest(r.WithContext(auth.AntigravityWorkerLookup(r.Context(), ctx.Param("attemptId"), bearerToken(r), auth.AntigravityInput)))
	attempt, ok := c.authorizeWorker(ctx)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	attempt.mu.RLock()
	if !matchesWorkerToken(ctx, attempt.TokenHash[:]) || attempt.Finalizing || !time.Now().Before(attempt.ExpiresAt) ||
		(attempt.Status != codexauth.StatusStarting && attempt.Status != codexauth.StatusWaitingForUser) {
		attempt.mu.RUnlock()
		return ctx.NoContent(http.StatusConflict)
	}
	response := antigravityAuthInputResponse{Input: attempt.Input, Version: attempt.InputVersion}
	attempt.mu.RUnlock()
	return ctx.JSON(http.StatusOK, response)
}

func (c *AntigravityAuthController) ReportChallenge(ctx echo.Context) error {
	r := ctx.Request()
	ctx.SetRequest(r.WithContext(auth.AntigravityWorkerLookup(r.Context(), ctx.Param("attemptId"), bearerToken(r), auth.AntigravityChallenge)))
	attempt, ok := c.authorizeWorker(ctx)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	var challenge codexauth.Challenge
	if err := bindLimitedJSON(ctx, &challenge); err != nil || !validAntigravityAuthURI(challenge.VerificationURI) || len(challenge.Transcript) > 16<<10 {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid Antigravity authentication challenge")
	}
	return c.recordChallenge(ctx, attempt, challenge, true)
}

func (c *AntigravityAuthController) ReportResult(ctx echo.Context) error {
	r := ctx.Request()
	ctx.SetRequest(r.WithContext(auth.AntigravityWorkerLookup(r.Context(), ctx.Param("attemptId"), bearerToken(r), auth.AntigravityResult)))
	attempt, ok := c.authorizeWorker(ctx)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	var result codexauth.Result
	if err := bindAntigravityResultJSON(ctx, &result); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid Antigravity authentication result")
	}
	if result.Status == codexauth.StatusAuthorized &&
		(len(result.AuthJSON) == 0 || len(result.AuthJSON) > maxAntigravityAuthBundleBytes || !validAntigravityBundle(result.AuthJSON)) {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid Antigravity authentication bundle")
	}
	status, err := c.recordResult(ctx, attempt, result, sessionsettings.FileTypeAntigravityAuth)
	if err == nil {
		delay := time.Duration(0)
		if status == codexauth.StatusFailed {
			delay = failedAntigravityWorkloadRetention
		}
		c.cleanupWorkload(context.WithoutCancel(ctx.Request().Context()), attempt, delay)
		log.Printf("[ANTIGRAVITY_AUTH] Attempt %s finished with status=%s", attempt.ID, status)
	}
	return authTransitionResponse(ctx, err)
}

func antigravityCallbackURL(callbackBaseURL string) (string, error) {
	base := strings.TrimSuffix(callbackBaseURL, "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Antigravity authentication callback base URL is required")
	}
	return base + "/internal/antigravity-auth", nil
}

func antigravityResponse(attempt *deviceAuthAttempt) AntigravityAuthResponse {
	attempt.mu.RLock()
	defer attempt.mu.RUnlock()
	return AntigravityAuthResponse{AttemptID: attempt.ID, Status: attempt.Status, VerificationURI: attempt.Challenge.VerificationURI, Transcript: attempt.Challenge.Transcript, ExpiresAt: attempt.ExpiresAt, PollAfterMS: 1000, ErrorCode: attempt.ErrorCode, ErrorMessage: attempt.ErrorMessage}
}

func validAntigravityAuthURI(raw string) bool { return validVerificationURI(raw) }
func validAntigravityBundle(raw []byte) bool {
	var bundle struct {
		Version int `json:"version"`
		Files   []struct {
			Path    string `json:"path"`
			Content string `json:"content_base64"`
		} `json:"files"`
	}
	if json.Unmarshal(raw, &bundle) != nil || bundle.Version != 1 || len(bundle.Files) == 0 {
		return false
	}
	for _, file := range bundle.Files {
		if file.Path == "" || strings.HasPrefix(file.Path, "/") || strings.Contains(file.Path, "..") || file.Content == "" {
			return false
		}
		if _, err := base64.StdEncoding.DecodeString(file.Content); err != nil {
			return false
		}
	}
	return true
}

func bindAntigravityResultJSON(ctx echo.Context, value any) error {
	// The portable auth bundle contains base64-encoded token files and can be
	// larger than the small interactive request limit used by device auth.
	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxAntigravityAuthBundleBytes+64<<10)
	return json.NewDecoder(ctx.Request().Body).Decode(value)
}
