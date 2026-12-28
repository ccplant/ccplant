package webhook

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/ratelimit"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// Handlers is an adapter that combines webhook controllers and implements app.CustomHandler interface
type Handlers struct {
	controller       *WebhookController
	githubController *WebhookGitHubController
	customController *WebhookCustomController
}

// NewHandlers creates a new Handlers instance
func NewHandlers(repo repositories.WebhookRepository, sessionManager repositories.SessionManager, baseURL string, sessionProfileRepo repositories.SessionProfileRepository) *Handlers {
	gate := newWebhookOperationGate()
	controller := NewWebhookController(repo)
	controller.gate = gate
	if baseURL != "" {
		controller.SetBaseURL(baseURL)
	}
	githubController := NewWebhookGitHubController(repo, sessionManager, sessionProfileRepo)
	githubController.gate = gate
	customController := NewWebhookCustomController(repo, sessionManager, sessionProfileRepo)
	customController.gate = gate
	return &Handlers{
		controller:       controller,
		githubController: githubController,
		customController: customController,
	}
}

// WithGitHubApplicationUserResolver configures stable GitHub sender identity
// resolution for signed deliveries and management-API test triggers.
func (h *Handlers) WithGitHubApplicationUserResolver(resolver GitHubApplicationUserResolver) *Handlers {
	h.githubController.sessionService.WithGitHubApplicationUserResolver(resolver)
	return h
}

// WithSettingsRepository enables personal team-profile opt-in resolution.
func (h *Handlers) WithSettingsRepository(repo repositories.SettingsRepository) *Handlers {
	h.githubController.sessionService.WithSettingsRepository(repo)
	h.customController.sessionService.WithSettingsRepository(repo)
	return h
}

// GetName returns the name of this handler for logging
func (h *Handlers) GetName() string {
	return "WebhookHandlers"
}

// RegisterRoutes registers webhook management routes
func (h *Handlers) RegisterRoutes(e *echo.Echo) error {
	// Management API
	g := e.Group("/webhooks")
	g.POST("", h.controller.CreateWebhook)
	g.GET("", h.controller.ListWebhooks)
	g.GET("/:id", h.controller.GetWebhook)
	g.PUT("/:id", h.controller.UpdateWebhook)
	g.DELETE("/:id", h.controller.DeleteWebhook)
	g.POST("/:id/regenerate-secret", h.controller.RegenerateSecret)
	g.POST("/:id/trigger", h.TriggerWebhook)

	// Receiver endpoints
	// Unauthenticated by design (signature-verified payloads), so they are rate
	// limited per client IP to prevent brute forcing signatures or flooding
	// session creation (ccplant-deploy#66 F2).
	hooks := e.Group("/hooks")
	hooks.Use(ratelimit.EchoMiddleware(hooksLimiter(), func(c echo.Context) string {
		return c.RealIP()
	}))
	hooks.POST("/github/:id", h.githubController.HandleGitHubWebhook)
	hooks.POST("/custom/:id", h.customController.HandleCustomWebhook)

	log.Printf("Registered webhook management and receiver routes")
	return nil
}

// TriggerWebhook handles POST /webhooks/:id/trigger
func (h *Handlers) TriggerWebhook(ctx echo.Context) error {
	h.setCORSHeaders(ctx)

	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Webhook ID is required")
	}

	return h.controller.gate.delivery(id, func() error {
		return h.triggerWebhook(ctx, id)
	})
}

func (h *Handlers) triggerWebhook(ctx echo.Context, id string) error {

	// Parse request body
	var req TriggerWebhookRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	if req.Payload == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "payload is required")
	}

	rctx := ctx.Request().Context()
	perm := entities.PermissionWebhookExecute
	if req.DryRun {
		perm = entities.PermissionWebhookTest
	}
	if _, ok := auth.WebhookActor(rctx, perm); !ok {
		return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
	}
	webhook, err := h.controller.Repo().Get(ctx.Request().Context(), id)
	if err != nil {
		if _, ok := err.(entities.ErrWebhookNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "Webhook not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get webhook")
	}

	if req.DryRun {
		g, ok := auth.IssueWebhook[auth.WebhookTest](rctx, id, webhook)
		if !ok {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		rctx = g.Bind(rctx)
	} else {
		g, ok := auth.IssueWebhook[auth.WebhookExecute](rctx, id, webhook)
		if !ok {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		rctx = g.Bind(rctx)
	}
	ctx.SetRequest(ctx.Request().WithContext(rctx))
	if webhook.Status() != entities.WebhookStatusActive {
		return echo.NewHTTPError(http.StatusConflict, "Webhook is paused")
	}

	// Delegate to type-specific logic
	switch webhook.WebhookType() {
	case entities.WebhookTypeGitHub:
		return h.triggerGitHubWebhook(ctx, webhook, &req)
	case entities.WebhookTypeCustom:
		return h.triggerCustomWebhook(ctx, webhook, &req)
	default:
		return echo.NewHTTPError(http.StatusBadRequest, "Unsupported webhook type")
	}
}

func (h *Handlers) triggerGitHubWebhook(ctx echo.Context, webhook *entities.Webhook, req *TriggerWebhookRequest) error {
	if req.Event == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "event is required for GitHub webhooks")
	}

	// Build GitHubPayload from the test payload
	payloadBytes, _ := json.Marshal(req.Payload)
	var payload GitHubPayload
	_ = json.Unmarshal(payloadBytes, &payload)
	payload.Raw = req.Payload
	if !allowedGitHub(webhook, req.Event, &payload) {
		return echo.NewHTTPError(http.StatusForbidden, "Event outside webhook scope")
	}

	// Match triggers (no signature verification)
	matchResult := h.githubController.MatchTriggersForTest(webhook.Triggers(), req.Event, &payload)

	response := TriggerWebhookResponse{
		DryRun:  req.DryRun,
		Matched: matchResult != nil,
	}

	if matchResult == nil {
		return ctx.JSON(http.StatusOK, response)
	}

	response.MatchedTrigger = &TriggerMatchedTriggerInfo{
		ID:   matchResult.ID(),
		Name: matchResult.Name(),
	}

	// Manual payloads cannot select an arbitrary repository on an unfiltered hook.
	if !req.DryRun && (webhook.GitHub() == nil || len(webhook.GitHub().AllowedRepositories()) == 0) {
		cond := matchResult.Conditions().GitHub()
		if cond == nil || len(cond.Repositories()) == 0 {
			return echo.ErrForbidden
		}
	}
	tags := h.githubController.BuildGitHubTagsForTest(webhook, matchResult, req.Event, &payload)
	defaultMessage := h.githubController.BuildDefaultInitialMessageForTest(req.Event, &payload)

	if req.DryRun {
		// Compute config without creating session
		dryResult, err := h.githubController.SessionService().DryRunSessionConfig(SessionCreationParams{
			Webhook:        webhook,
			Trigger:        matchResult,
			Payload:        req.Payload,
			Tags:           tags,
			DefaultMessage: defaultMessage,
		})
		if err != nil {
			response.Error = err.Error()
		} else if dryResult.Error != "" {
			response.Error = dryResult.Error
		} else {
			response.InitialMessage = dryResult.InitialMessage
			response.Tags = dryResult.Tags
			response.EnvironmentKeys = sortedMapKeys(dryResult.Environment)
		}
		return ctx.JSON(http.StatusOK, response)
	}

	// Actually create session (dry_run=false)
	sessionID, sessionReused, err := h.githubController.SessionService().CreateSessionFromWebhook(ctx.Request().Context(), SessionCreationParams{
		Webhook:        webhook,
		Trigger:        matchResult,
		Payload:        req.Payload,
		RawPayload:     nil,
		Tags:           tags,
		DefaultMessage: defaultMessage,
	})
	if err != nil {
		response.Error = fmt.Sprintf("Failed to create session: %v", err)
		return ctx.JSON(http.StatusOK, response)
	}

	response.SessionID = sessionID
	response.SessionReused = sessionReused
	return ctx.JSON(http.StatusOK, response)
}

func (h *Handlers) triggerCustomWebhook(ctx echo.Context, webhook *entities.Webhook, req *TriggerWebhookRequest) error {
	// Match triggers
	matchResult := h.customController.MatchTriggersForTest(webhook.Triggers(), req.Payload)

	response := TriggerWebhookResponse{
		DryRun:  req.DryRun,
		Matched: matchResult != nil,
	}

	if matchResult == nil {
		return ctx.JSON(http.StatusOK, response)
	}

	response.MatchedTrigger = &TriggerMatchedTriggerInfo{
		ID:   matchResult.ID(),
		Name: matchResult.Name(),
	}

	// Build tags
	tags := h.customController.BuildCustomTagsForTest(webhook, matchResult)
	defaultMessage := h.customController.BuildDefaultMessageForTest(req.Payload)

	if req.DryRun {
		dryResult, err := h.customController.SessionService().DryRunSessionConfig(SessionCreationParams{
			Webhook:        webhook,
			Trigger:        matchResult,
			Payload:        req.Payload,
			Tags:           tags,
			DefaultMessage: defaultMessage,
		})
		if err != nil {
			response.Error = err.Error()
		} else if dryResult.Error != "" {
			response.Error = dryResult.Error
		} else {
			response.InitialMessage = dryResult.InitialMessage
			response.Tags = dryResult.Tags
			response.EnvironmentKeys = sortedMapKeys(dryResult.Environment)
		}
		return ctx.JSON(http.StatusOK, response)
	}

	// Create actual session
	payloadBytes, _ := json.Marshal(req.Payload)
	sessionID, sessionReused, err := h.customController.SessionService().CreateSessionFromWebhook(ctx.Request().Context(), SessionCreationParams{
		Webhook:        webhook,
		Trigger:        matchResult,
		Payload:        req.Payload,
		RawPayload:     payloadBytes,
		Tags:           tags,
		DefaultMessage: defaultMessage,
	})
	if err != nil {
		response.Error = fmt.Sprintf("Failed to create session: %v", err)
		return ctx.JSON(http.StatusOK, response)
	}

	response.SessionID = sessionID
	response.SessionReused = sessionReused
	return ctx.JSON(http.StatusOK, response)
}

func (h *Handlers) setCORSHeaders(ctx echo.Context) {
	ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")
	ctx.Response().Header().Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, PATCH, POST, DELETE, OPTIONS")
	ctx.Response().Header().Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Forwarded-For, X-Forwarded-Proto, X-Forwarded-Host, X-API-Key")
	ctx.Response().Header().Set("Access-Control-Allow-Credentials", "true")
	ctx.Response().Header().Set("Access-Control-Max-Age", "86400")
}

// hooksLimiter returns the per-IP limiter for webhook receiver endpoints.
// Defaults to 120 requests per minute; 0 disables the limiter.
func hooksLimiter() *ratelimit.Limiter {
	max := 120
	if raw := os.Getenv("AGENTAPI_RATE_LIMIT_HOOKS_PER_MIN"); raw != "" {
		if limit, err := strconv.Atoi(raw); err == nil {
			max = limit
		}
	}
	return ratelimit.New(max, time.Minute)
}
