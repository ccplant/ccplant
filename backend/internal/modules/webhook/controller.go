package webhook

import (
	"fmt"
	"log"
	"net/http"
	"sort"
	"text/template"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/core/resourcelabel"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/webhook/infra"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// WebhookController handles webhook management HTTP requests
type WebhookController struct {
	refs    *schedule.KubernetesManager
	repo    repositories.WebhookRepository
	baseURL string
	gate    *webhookOperationGate
}

// NewWebhookController creates a new webhook controller
func NewWebhookController(repo repositories.WebhookRepository) *WebhookController {
	return &WebhookController{
		repo: repo,
		gate: newWebhookOperationGate(),
	}
}

// SetBaseURL sets the base URL for webhook URLs
func (c *WebhookController) SetBaseURL(baseURL string) {
	c.baseURL = baseURL
}

// GetName returns the name of this controller for logging
func (c *WebhookController) GetName() string {
	return "WebhookController"
}

// CreateWebhookRequest represents the request body for creating a webhook
type CreateWebhookRequest struct {
	Name            string                        `json:"name"`
	Scope           entities.ResourceScope        `json:"scope,omitempty"`
	TeamID          string                        `json:"team_id,omitempty"`
	Status          entities.WebhookStatus        `json:"status,omitempty"`
	Type            entities.WebhookType          `json:"type"`
	Secret          string                        `json:"secret,omitempty"`
	SignatureHeader string                        `json:"signature_header,omitempty"`
	SignatureType   entities.WebhookSignatureType `json:"signature_type,omitempty"`
	SignaturePrefix string                        `json:"signature_prefix,omitempty"`
	GitHub          *GitHubConfigRequest          `json:"github,omitempty"`
	Triggers        []TriggerRequest              `json:"triggers"`
	SessionConfig   *SessionConfigRequest         `json:"session_config,omitempty"`
	MaxSessions     int                           `json:"max_sessions,omitempty"`
	Labels          map[string]string             `json:"labels,omitempty"`
}

// GitHubConfigRequest represents GitHub-specific configuration in requests
type GitHubConfigRequest struct {
	EnterpriseURL       string   `json:"enterprise_url,omitempty"`
	AllowedEvents       []string `json:"allowed_events,omitempty"`
	AllowedRepositories []string `json:"allowed_repositories,omitempty"`
}

// TriggerRequest represents a trigger in requests
type TriggerRequest struct {
	ID            string                   `json:"id,omitempty"`
	Name          string                   `json:"name"`
	Priority      int                      `json:"priority"`
	Enabled       bool                     `json:"enabled"`
	Conditions    TriggerConditionsRequest `json:"conditions"`
	SessionConfig *SessionConfigRequest    `json:"session_config,omitempty"`
	StopOnMatch   bool                     `json:"stop_on_match"`
}

// TriggerConditionsRequest represents trigger conditions in requests
type TriggerConditionsRequest struct {
	GitHub     *GitHubConditionsRequest `json:"github,omitempty"`
	GoTemplate string                   `json:"go_template,omitempty"`
}

// GitHubConditionsRequest represents GitHub-specific conditions in requests
type GitHubConditionsRequest struct {
	Events       []string `json:"events,omitempty"`
	Actions      []string `json:"actions,omitempty"`
	Branches     []string `json:"branches,omitempty"`
	Repositories []string `json:"repositories,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	BaseBranches []string `json:"base_branches,omitempty"`
	Draft        *bool    `json:"draft,omitempty"`
	Sender       []string `json:"sender,omitempty"`
}

// SessionConfigRequest represents session configuration in requests
type SessionConfigRequest struct {
	Environment            map[string]string       `json:"environment,omitempty"`
	Tags                   map[string]string       `json:"tags,omitempty"`
	InitialMessageTemplate string                  `json:"initial_message_template,omitempty"`
	ReuseMessageTemplate   string                  `json:"reuse_message_template,omitempty"`
	Params                 *entities.SessionParams `json:"params,omitempty"`
	ReuseSession           bool                    `json:"reuse_session,omitempty"`
	MountPayload           bool                    `json:"mount_payload,omitempty"`
	SessionProfileID       string                  `json:"session_profile_id,omitempty"`
}

// UpdateWebhookRequest represents the request body for updating a webhook
type UpdateWebhookRequest struct {
	Name            *string                        `json:"name,omitempty"`
	Status          *entities.WebhookStatus        `json:"status,omitempty"`
	Secret          *string                        `json:"secret,omitempty"`
	SignatureHeader *string                        `json:"signature_header,omitempty"`
	SignatureType   *entities.WebhookSignatureType `json:"signature_type,omitempty"`
	SignaturePrefix *string                        `json:"signature_prefix,omitempty"`
	GitHub          *GitHubConfigRequest           `json:"github,omitempty"`
	Triggers        []TriggerRequest               `json:"triggers,omitempty"`
	SessionConfig   *SessionConfigRequest          `json:"session_config,omitempty"`
	MaxSessions     *int                           `json:"max_sessions,omitempty"`
	Labels          *map[string]string             `json:"labels,omitempty"`
}

// WebhookResponse represents the response for a webhook
type WebhookResponse struct {
	ID              string                        `json:"id"`
	Name            string                        `json:"name"`
	UserID          string                        `json:"user_id"`
	Scope           entities.ResourceScope        `json:"scope,omitempty"`
	TeamID          string                        `json:"team_id,omitempty"`
	Labels          map[string]string             `json:"labels,omitempty"`
	Status          entities.WebhookStatus        `json:"status"`
	Type            entities.WebhookType          `json:"type"`
	Secret          string                        `json:"secret,omitempty"`
	HasSecret       bool                          `json:"has_secret"`
	SignatureHeader string                        `json:"signature_header,omitempty"`
	SignatureType   entities.WebhookSignatureType `json:"signature_type,omitempty"`
	SignaturePrefix string                        `json:"signature_prefix,omitempty"`
	WebhookURL      string                        `json:"webhook_url"`
	GitHub          *GitHubConfigResponse         `json:"github,omitempty"`
	Triggers        []TriggerResponse             `json:"triggers"`
	SessionConfig   *SessionConfigResponse        `json:"session_config,omitempty"`
	MaxSessions     int                           `json:"max_sessions"`
	CreatedAt       string                        `json:"created_at"`
	UpdatedAt       string                        `json:"updated_at"`
	LastDelivery    *DeliveryRecordResponse       `json:"last_delivery,omitempty"`
	DeliveryCount   int64                         `json:"delivery_count"`
}

// GitHubConfigResponse represents GitHub-specific configuration in responses
type GitHubConfigResponse struct {
	EnterpriseURL       string   `json:"enterprise_url,omitempty"`
	AllowedEvents       []string `json:"allowed_events,omitempty"`
	AllowedRepositories []string `json:"allowed_repositories,omitempty"`
}

// TriggerResponse represents a trigger in responses
type TriggerResponse struct {
	ID            string                    `json:"id"`
	Name          string                    `json:"name"`
	Priority      int                       `json:"priority"`
	Enabled       bool                      `json:"enabled"`
	Conditions    TriggerConditionsResponse `json:"conditions"`
	SessionConfig *SessionConfigResponse    `json:"session_config,omitempty"`
	StopOnMatch   bool                      `json:"stop_on_match"`
}

// TriggerConditionsResponse represents trigger conditions in responses
type TriggerConditionsResponse struct {
	GitHub     *GitHubConditionsResponse `json:"github,omitempty"`
	GoTemplate string                    `json:"go_template,omitempty"`
}

// GitHubConditionsResponse represents GitHub-specific conditions in responses
type GitHubConditionsResponse struct {
	Events       []string `json:"events,omitempty"`
	Actions      []string `json:"actions,omitempty"`
	Branches     []string `json:"branches,omitempty"`
	Repositories []string `json:"repositories,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	BaseBranches []string `json:"base_branches,omitempty"`
	Draft        *bool    `json:"draft,omitempty"`
	Sender       []string `json:"sender,omitempty"`
}

// SessionConfigResponse represents session configuration in responses
type SessionConfigResponse struct {
	EnvironmentKeys        []string               `json:"environment_keys,omitempty"`
	Tags                   map[string]string      `json:"tags,omitempty"`
	InitialMessageTemplate string                 `json:"initial_message_template,omitempty"`
	ReuseMessageTemplate   string                 `json:"reuse_message_template,omitempty"`
	Params                 *SessionParamsResponse `json:"params,omitempty"`
	ReuseSession           bool                   `json:"reuse_session,omitempty"`
	MountPayload           bool                   `json:"mount_payload,omitempty"`
	SessionProfileID       string                 `json:"session_profile_id,omitempty"`
}

// SessionParamsResponse represents session params in responses
type SessionParamsResponse struct {
	GithubToken      string `json:"github_token,omitempty"`
	AgentType        string `json:"agent_type,omitempty"`
	Model            string `json:"model,omitempty"`
	Oneshot          bool   `json:"oneshot,omitempty"`
	SessionTTL       string `json:"session_ttl,omitempty"`
	AuthProxy        *bool  `json:"auth_proxy,omitempty"`
	CredentialSource string `json:"credential_source,omitempty"`
}

// DeliveryRecordResponse represents a delivery record in responses
type DeliveryRecordResponse struct {
	ID             string `json:"id"`
	ReceivedAt     string `json:"received_at"`
	Status         string `json:"status"`
	MatchedTrigger string `json:"matched_trigger,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	Error          string `json:"error,omitempty"`
}

// TriggerWebhookRequest represents the request body for triggering a webhook with a test payload
type TriggerWebhookRequest struct {
	Payload map[string]interface{} `json:"payload"`         // The test payload JSON
	Event   string                 `json:"event,omitempty"` // For GitHub webhooks: the event type (e.g., "push", "pull_request")
	DryRun  bool                   `json:"dry_run"`         // If true, only evaluate triggers without creating a session
}

// TriggerWebhookResponse represents the response for a webhook trigger test
type TriggerWebhookResponse struct {
	Matched         bool                       `json:"matched"`                    // Whether any trigger matched
	MatchedTrigger  *TriggerMatchedTriggerInfo `json:"matched_trigger,omitempty"`  // Info about the matched trigger
	SessionID       string                     `json:"session_id,omitempty"`       // Set when dry_run=false and session was created
	SessionReused   bool                       `json:"session_reused,omitempty"`   // Whether an existing session was reused
	DryRun          bool                       `json:"dry_run"`                    // Echoes back the dry_run flag
	InitialMessage  string                     `json:"initial_message,omitempty"`  // The rendered initial message (in dry_run mode)
	Tags            map[string]string          `json:"tags,omitempty"`             // The computed tags (in dry_run mode)
	EnvironmentKeys []string                   `json:"environment_keys,omitempty"` // Names only; values are write-only.
	Error           string                     `json:"error,omitempty"`            // Any error encountered during evaluation
}

// TriggerMatchedTriggerInfo contains information about a matched trigger
type TriggerMatchedTriggerInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CreateWebhook handles POST /webhooks
func (c *WebhookController) CreateWebhook(ctx echo.Context) error {
	c.setCORSHeaders(ctx)

	var req CreateWebhookRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	// Validate request
	if req.Name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	if req.Type == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "type is required")
	}
	if req.Type != entities.WebhookTypeGitHub && req.Type != entities.WebhookTypeCustom {
		return echo.NewHTTPError(http.StatusBadRequest, "type must be 'github' or 'custom'")
	}
	if req.Status != "" && req.Status != entities.WebhookStatusActive && req.Status != entities.WebhookStatusPaused {
		return echo.NewHTTPError(http.StatusBadRequest, "status must be active or paused")
	}
	if len(req.Triggers) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one trigger is required")
	}
	if err := resourcelabel.Validate(req.Labels); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// Validate templates before creating webhook
	if err := c.validateWebhookTemplates(req.Type, req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("Template validation error: %v", err))
	}

	// Reject enterprise URLs that point at internal infrastructure (SSRF)
	if req.GitHub != nil {
		if err := validateEnterpriseURL(req.GitHub.EnterpriseURL); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
	}

	// Get user from context
	rctx := ctx.Request().Context()
	actor, ok := auth.AuthenticatedPrincipalFromContext(rctx)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
	}
	userID := actor.StorageIdentity().ActorID
	if team, bound := actor.AuditTeam(); bound {
		if team == "" || req.TeamID != "" && team != req.TeamID {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		req.Scope, req.TeamID = entities.ScopeTeam, team
	}
	// Create webhook entity
	webhook := entities.NewWebhook(uuid.New().String(), req.Name, userID, req.Type)
	webhook.SetScope(req.Scope)
	webhook.SetTeamID(req.TeamID)
	webhook.SetLabels(req.Labels)
	if req.Status != "" {
		webhook.SetStatus(req.Status)
	}
	if req.Secret != "" {
		webhook.SetSecret(req.Secret)
	}
	if req.SignatureHeader != "" {
		webhook.SetSignatureHeader(req.SignatureHeader)
	}
	if req.SignatureType != "" {
		webhook.SetSignatureType(req.SignatureType)
	}
	if req.SignaturePrefix != "" {
		webhook.SetSignaturePrefix(req.SignaturePrefix)
	}
	if req.MaxSessions > 0 {
		webhook.SetMaxSessions(req.MaxSessions)
	}

	// Set GitHub config
	if req.GitHub != nil {
		webhook.SetGitHub(c.requestToGitHubConfig(req.GitHub))
	}

	// Set triggers and session config
	webhook.SetTriggers(c.requestToTriggers(req.Triggers))
	if req.SessionConfig != nil {
		webhook.SetSessionConfig(c.requestToSessionConfig(req.SessionConfig))
	}

	if !allowsGitHubConfig(ctx, nil, webhook.SessionConfig()) {
		return echo.ErrForbidden
	}
	for _, trigger := range webhook.Triggers() {
		if !allowsGitHubConfig(ctx, nil, trigger.SessionConfig()) {
			return echo.ErrForbidden
		}
	}
	if !c.editsAllowed(rctx, nil, webhook) {
		return echo.NewHTTPError(http.StatusForbidden, "Invalid webhook references")
	}
	if webhook.Scope() == entities.ScopeTeam {
		g, allowed := auth.IssueWebhook[auth.WebhookTeamCreate](rctx, webhook.ID(), webhook)
		if !allowed {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		rctx = g.Bind(rctx)
	} else {
		g, allowed := auth.IssueWebhook[auth.WebhookCreate](rctx, webhook.ID(), webhook)
		if !allowed {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		rctx = g.Bind(rctx)
	}
	if err := c.repo.Create(rctx, webhook); err != nil {
		log.Printf("Failed to create webhook: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to create webhook")
	}

	log.Printf("Created webhook %s (%s) for user %s", webhook.ID(), webhook.Name(), userID)

	return ctx.JSON(http.StatusCreated, c.toResponse(ctx, webhook, true))
}

// ListWebhooks handles GET /webhooks
func (c *WebhookController) ListWebhooks(ctx echo.Context) error {
	c.setCORSHeaders(ctx)

	rctx := ctx.Request().Context()
	actor, ok := auth.WebhookActor(rctx, entities.PermissionWebhookList)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
	}
	scopeFilter, teamIDFilter := ctx.QueryParam("scope"), ctx.QueryParam("team_id")
	if team, bound := actor.AuditTeam(); bound {
		if team == "" || teamIDFilter != "" && teamIDFilter != team {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		scopeFilter, teamIDFilter = "team", team
	}
	userID, userTeamIDs := actor.StorageIdentity().UserID, actor.StorageIdentity().TeamIDs
	if scopeFilter == "" {
		scopeFilter = "user"
		if teamIDFilter != "" {
			scopeFilter = "team"
		}
	}
	if (scopeFilter != "team" || teamIDFilter != "") && !actor.WebhookScope(entities.ResourceScope(scopeFilter), userID, teamIDFilter) {
		return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
	}
	// Build filter
	filter := repositories.WebhookFilter{
		Scope:   entities.ResourceScope(scopeFilter),
		TeamID:  teamIDFilter,
		TeamIDs: userTeamIDs,
	}

	if typeParam := ctx.QueryParam("type"); typeParam != "" {
		filter.Type = entities.WebhookType(typeParam)
	}
	if status := ctx.QueryParam("status"); status != "" {
		filter.Status = entities.WebhookStatus(status)
	}
	labelSelector, err := resourcelabel.ParseSelector(ctx.QueryParams()["label"])
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	// For non-team scope, always filter by user ID - even admins should not see
	// other users' personal webhooks. Admin privileges apply to team-scoped resources only.
	if scopeFilter != "team" && teamIDFilter == "" {
		filter.UserID = userID
	}

	webhooks, err := c.repo.List(ctx.Request().Context(), filter)
	if err != nil {
		log.Printf("Failed to list webhooks: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to list webhooks")
	}

	responses := make([]WebhookResponse, 0, len(webhooks))
	for _, w := range webhooks {
		if w == nil {
			continue
		}
		if _, allowed := auth.IssueWebhook[auth.WebhookList](rctx, w.ID(), w); allowed && string(w.Scope()) == scopeFilter && (teamIDFilter == "" || teamIDFilter == w.TeamID()) && resourcelabel.Matches(w.Labels(), labelSelector) {
			responses = append(responses, c.toResponse(ctx, w, false))
		}
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"webhooks": responses,
	})
}

// GetWebhook handles GET /webhooks/:id
func (c *WebhookController) GetWebhook(ctx echo.Context) error {
	c.setCORSHeaders(ctx)

	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Webhook ID is required")
	}

	rctx := ctx.Request().Context()
	if _, allowed := auth.WebhookActor(rctx, entities.PermissionWebhookRead); !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
	}
	webhook, err := c.repo.Get(rctx, id)
	if err != nil {
		if _, ok := err.(entities.ErrWebhookNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "Webhook not found")
		}
		log.Printf("Failed to get webhook %s: %v", id, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get webhook")
	}

	grant, allowed := auth.IssueWebhook[auth.WebhookRead](rctx, id, webhook)
	if !allowed || !grant.Matches(rctx, webhook) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this webhook")
	}

	return ctx.JSON(http.StatusOK, c.toResponse(ctx, webhook, false))
}

// UpdateWebhook handles PUT /webhooks/:id
func (c *WebhookController) UpdateWebhook(ctx echo.Context) error {
	c.setCORSHeaders(ctx)

	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Webhook ID is required")
	}

	return c.gate.update(id, func() error {
		return c.updateWebhook(ctx, id)
	})
}

func (c *WebhookController) updateWebhook(ctx echo.Context, id string) error {

	rctx := ctx.Request().Context()
	if _, allowed := auth.WebhookActor(rctx, entities.PermissionWebhookUpdate); !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
	}
	webhook, err := c.repo.Get(rctx, id)
	if err != nil {
		if _, ok := err.(entities.ErrWebhookNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "Webhook not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get webhook")
	}

	grant, allowed := auth.IssueWebhook[auth.WebhookUpdate](rctx, id, webhook)
	if !allowed || !grant.Matches(rctx, webhook) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to update this webhook")
	}

	old := *webhook
	var req UpdateWebhookRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	// Validate templates before updating webhook
	if err := c.validateWebhookTemplatesForUpdate(webhook.WebhookType(), req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("Template validation error: %v", err))
	}

	// Reject enterprise URLs that point at internal infrastructure (SSRF)
	if req.GitHub != nil {
		if err := validateEnterpriseURL(req.GitHub.EnterpriseURL); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
	}

	if req.Status != nil && *req.Status != entities.WebhookStatusActive && *req.Status != entities.WebhookStatusPaused {
		return echo.ErrBadRequest
	}
	if req.Secret != nil && *req.Secret != "" || req.SignatureType != nil && *req.SignatureType != webhook.SignatureType() || req.SignatureHeader != nil && *req.SignatureHeader != webhook.SignatureHeader() || req.SignaturePrefix != nil && *req.SignaturePrefix != webhook.SignaturePrefix() {
		if _, ok := auth.IssueWebhook[auth.WebhookRotate](rctx, id, webhook); !ok {
			return echo.ErrForbidden
		}
	}
	// Apply updates
	if req.Name != nil {
		webhook.SetName(*req.Name)
	}
	if req.Status != nil {
		webhook.SetStatus(*req.Status)
	}
	if req.Secret != nil && *req.Secret != "" {
		webhook.SetSecret(*req.Secret)
	}
	if req.SignatureHeader != nil {
		webhook.SetSignatureHeader(*req.SignatureHeader)
	}
	if req.SignatureType != nil {
		webhook.SetSignatureType(*req.SignatureType)
	}
	if req.SignaturePrefix != nil {
		webhook.SetSignaturePrefix(*req.SignaturePrefix)
	}
	if req.MaxSessions != nil && *req.MaxSessions > 0 {
		webhook.SetMaxSessions(*req.MaxSessions)
	}
	if req.Labels != nil {
		if err := resourcelabel.Validate(*req.Labels); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		webhook.SetLabels(*req.Labels)
	}
	if req.GitHub != nil {
		webhook.SetGitHub(c.requestToGitHubConfig(req.GitHub))
	}
	if req.Triggers != nil {
		previousByID := make(map[string]entities.WebhookTrigger)
		for _, trigger := range webhook.Triggers() {
			previousByID[trigger.ID()] = trigger
		}
		for i := range req.Triggers {
			requested := &req.Triggers[i]
			previous, ok := previousByID[requested.ID]
			var prior *entities.WebhookSessionConfig
			if ok {
				prior = previous.SessionConfig()
			}
			if requested.SessionConfig != nil && !allowsGitHubConfig(ctx, prior, c.requestToSessionConfig(requested.SessionConfig)) {
				return echo.ErrForbidden
			}
			if ok && requested.SessionConfig != nil && previous.SessionConfig() != nil {
				requested.SessionConfig.Environment = mergeWebhookSecretMap(previous.SessionConfig().Environment(), requested.SessionConfig.Environment)
			}
		}
		webhook.SetTriggers(c.requestToTriggers(req.Triggers))
	}
	if req.SessionConfig != nil {
		if !allowsGitHubConfig(ctx, webhook.SessionConfig(), c.requestToSessionConfig(req.SessionConfig)) {
			return echo.ErrForbidden
		}
		if webhook.SessionConfig() != nil {
			req.SessionConfig.Environment = mergeWebhookSecretMap(webhook.SessionConfig().Environment(), req.SessionConfig.Environment)
		}
		webhook.SetSessionConfig(c.requestToSessionConfig(req.SessionConfig))
	}

	if !c.editsAllowed(rctx, &old, webhook) {
		return echo.NewHTTPError(http.StatusForbidden, "Invalid webhook references")
	}
	webhook.SetUserTeams(nil)
	if err := c.repo.Update(grant.Bind(rctx), webhook); err != nil {
		log.Printf("Failed to update webhook %s: %v", id, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to update webhook")
	}

	log.Printf("Updated webhook %s", id)

	return ctx.JSON(http.StatusOK, c.toResponse(ctx, webhook, false))
}

func mergeWebhookSecretMap(existing, provided map[string]string) map[string]string {
	merged := make(map[string]string, len(existing)+len(provided))
	for key, value := range existing {
		merged[key] = value
	}
	for key, value := range provided {
		merged[key] = value
	}
	return merged
}

// DeleteWebhook handles DELETE /webhooks/:id
func (c *WebhookController) DeleteWebhook(ctx echo.Context) error {
	c.setCORSHeaders(ctx)

	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Webhook ID is required")
	}

	return c.gate.update(id, func() error {
		rctx := ctx.Request().Context()
		if _, allowed := auth.WebhookActor(rctx, entities.PermissionWebhookDelete); !allowed {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		webhook, err := c.repo.Get(rctx, id)
		if err != nil {
			if _, ok := err.(entities.ErrWebhookNotFound); ok {
				return echo.NewHTTPError(http.StatusNotFound, "Webhook not found")
			}
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get webhook")
		}

		grant, allowed := auth.IssueWebhook[auth.WebhookDelete](rctx, id, webhook)
		if !allowed || !grant.Matches(rctx, webhook) {
			return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to delete this webhook")
		}

		if err := c.repo.Delete(grant.Bind(rctx), id); err != nil {
			log.Printf("Failed to delete webhook %s: %v", id, err)
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete webhook")
		}

		log.Printf("Deleted webhook %s", id)

		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"message": "Webhook deleted successfully",
			"id":      id,
		})
	})
}

// RegenerateSecret handles POST /webhooks/:id/regenerate-secret
func (c *WebhookController) RegenerateSecret(ctx echo.Context) error {
	c.setCORSHeaders(ctx)

	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Webhook ID is required")
	}

	return c.gate.update(id, func() error {
		rctx := ctx.Request().Context()
		if _, allowed := auth.WebhookActor(rctx, entities.PermissionWebhookRotate); !allowed {
			return echo.NewHTTPError(http.StatusForbidden, "Webhook access denied")
		}
		webhook, err := c.repo.Get(rctx, id)
		if err != nil {
			if _, ok := err.(entities.ErrWebhookNotFound); ok {
				return echo.NewHTTPError(http.StatusNotFound, "Webhook not found")
			}
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get webhook")
		}

		grant, allowed := auth.IssueWebhook[auth.WebhookRotate](rctx, id, webhook)
		if !allowed || !grant.Matches(rctx, webhook) {
			return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to regenerate secret for this webhook")
		}

		// Generate new secret
		newSecret := generateSecret()
		webhook.SetSecret(newSecret)

		if err := c.repo.Update(grant.Bind(rctx), webhook); err != nil {
			log.Printf("Failed to regenerate secret for webhook %s: %v", id, err)
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to regenerate secret")
		}

		log.Printf("Regenerated secret for webhook %s", id)

		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"id":     id,
			"secret": newSecret,
		})
	})
}

// requestToGitHubConfig converts a GitHub config request to an entity.
func (c *WebhookController) requestToGitHubConfig(req *GitHubConfigRequest) *entities.WebhookGitHubConfig {
	gh := entities.NewWebhookGitHubConfig()
	gh.SetEnterpriseURL(req.EnterpriseURL)
	gh.SetAllowedEvents(req.AllowedEvents)
	gh.SetAllowedRepositories(req.AllowedRepositories)
	return gh
}

// requestToTriggers converts a slice of trigger requests to entities.
func (c *WebhookController) requestToTriggers(reqs []TriggerRequest) []entities.WebhookTrigger {
	triggers := make([]entities.WebhookTrigger, 0, len(reqs))
	for _, t := range reqs {
		triggerID := t.ID
		if triggerID == "" {
			triggerID = uuid.New().String()
		}
		trigger := entities.NewWebhookTrigger(triggerID, t.Name)
		trigger.SetPriority(t.Priority)
		trigger.SetEnabled(t.Enabled)
		trigger.SetStopOnMatch(t.StopOnMatch)

		var conditions entities.WebhookTriggerConditions
		if t.Conditions.GitHub != nil {
			ghCond := entities.NewWebhookGitHubConditions()
			ghCond.SetEvents(t.Conditions.GitHub.Events)
			ghCond.SetActions(t.Conditions.GitHub.Actions)
			ghCond.SetBranches(t.Conditions.GitHub.Branches)
			ghCond.SetRepositories(t.Conditions.GitHub.Repositories)
			ghCond.SetLabels(t.Conditions.GitHub.Labels)
			ghCond.SetPaths(t.Conditions.GitHub.Paths)
			ghCond.SetBaseBranches(t.Conditions.GitHub.BaseBranches)
			ghCond.SetDraft(t.Conditions.GitHub.Draft)
			ghCond.SetSender(t.Conditions.GitHub.Sender)
			conditions.SetGitHub(ghCond)
		}
		if t.Conditions.GoTemplate != "" {
			conditions.SetGoTemplate(t.Conditions.GoTemplate)
		}
		trigger.SetConditions(conditions)

		if t.SessionConfig != nil {
			trigger.SetSessionConfig(c.requestToSessionConfig(t.SessionConfig))
		}

		triggers = append(triggers, trigger)
	}
	return triggers
}

// requestToSessionConfig converts a session config request to an entity.
func (c *WebhookController) requestToSessionConfig(req *SessionConfigRequest) *entities.WebhookSessionConfig {
	config := entities.NewWebhookSessionConfig()
	config.SetEnvironment(req.Environment)
	config.SetTags(req.Tags)
	config.SetInitialMessageTemplate(req.InitialMessageTemplate)
	config.SetReuseMessageTemplate(req.ReuseMessageTemplate)
	config.SetReuseSession(req.ReuseSession)
	config.SetMountPayload(req.MountPayload)
	config.SetSessionProfileID(req.SessionProfileID)
	if req.Params != nil {
		config.SetParams(req.Params)
	}
	return config
}

// toResponse converts entity to response
func (c *WebhookController) toResponse(ctx echo.Context, w *entities.Webhook, includeGeneratedSecret bool) WebhookResponse {
	resp := WebhookResponse{
		ID:              w.ID(),
		Name:            w.Name(),
		UserID:          w.UserID(),
		Scope:           w.Scope(),
		TeamID:          w.TeamID(),
		Labels:          w.Labels(),
		Status:          w.Status(),
		Type:            w.WebhookType(),
		HasSecret:       w.Secret() != "",
		SignatureHeader: w.SignatureHeader(),
		SignatureType:   w.SignatureType(),
		SignaturePrefix: w.SignaturePrefix(),
		WebhookURL:      c.getWebhookURL(ctx, w),
		MaxSessions:     w.MaxSessions(),
		CreatedAt:       w.CreatedAt().Format(time.RFC3339),
		UpdatedAt:       w.UpdatedAt().Format(time.RFC3339),
		DeliveryCount:   w.DeliveryCount(),
	}
	if includeGeneratedSecret {
		resp.Secret = w.Secret()
	}

	// GitHub config
	if gh := w.GitHub(); gh != nil {
		resp.GitHub = &GitHubConfigResponse{
			EnterpriseURL:       gh.EnterpriseURL(),
			AllowedEvents:       gh.AllowedEvents(),
			AllowedRepositories: gh.AllowedRepositories(),
		}
	}

	// Triggers
	triggers := w.Triggers()
	resp.Triggers = make([]TriggerResponse, 0, len(triggers))
	for _, t := range triggers {
		tr := TriggerResponse{
			ID:          t.ID(),
			Name:        t.Name(),
			Priority:    t.Priority(),
			Enabled:     t.Enabled(),
			StopOnMatch: t.StopOnMatch(),
		}

		// Conditions
		cond := t.Conditions()
		if ghCond := cond.GitHub(); ghCond != nil {
			tr.Conditions.GitHub = &GitHubConditionsResponse{
				Events:       ghCond.Events(),
				Actions:      ghCond.Actions(),
				Branches:     ghCond.Branches(),
				Repositories: ghCond.Repositories(),
				Labels:       ghCond.Labels(),
				Paths:        ghCond.Paths(),
				BaseBranches: ghCond.BaseBranches(),
				Draft:        ghCond.Draft(),
				Sender:       ghCond.Sender(),
			}
		}
		if goTemplate := cond.GoTemplate(); goTemplate != "" {
			tr.Conditions.GoTemplate = goTemplate
		}

		// Session config
		if sc := t.SessionConfig(); sc != nil {
			tr.SessionConfig = c.sessionConfigToResponse(sc)
		}

		resp.Triggers = append(resp.Triggers, tr)
	}

	// Session config
	if sc := w.SessionConfig(); sc != nil {
		resp.SessionConfig = c.sessionConfigToResponse(sc)
	}

	// Last delivery
	if ld := w.LastDelivery(); ld != nil {
		resp.LastDelivery = &DeliveryRecordResponse{
			ID:             ld.ID(),
			ReceivedAt:     ld.ReceivedAt().Format(time.RFC3339),
			Status:         string(ld.Status()),
			MatchedTrigger: ld.MatchedTrigger(),
			SessionID:      ld.SessionID(),
			Error:          ld.Error(),
		}
	}

	return resp
}

func (c *WebhookController) sessionConfigToResponse(sc *entities.WebhookSessionConfig) *SessionConfigResponse {
	resp := &SessionConfigResponse{
		EnvironmentKeys:        sortedMapKeys(sc.Environment()),
		Tags:                   sc.Tags(),
		InitialMessageTemplate: sc.InitialMessageTemplate(),
		ReuseMessageTemplate:   sc.ReuseMessageTemplate(),
		ReuseSession:           sc.ReuseSession(),
		MountPayload:           sc.MountPayload(),
		SessionProfileID:       sc.SessionProfileID(),
	}
	// Exclude GithubToken from response since it is sensitive
	if params := sc.Params(); params != nil {
		resp.Params = &SessionParamsResponse{
			AgentType:        params.AgentType,
			Model:            params.Model,
			Oneshot:          params.Oneshot,
			SessionTTL:       params.SessionTTL,
			AuthProxy:        params.AuthProxy,
			CredentialSource: params.CredentialSource,
		}
	}
	return resp
}

func sortedMapKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (c *WebhookController) getWebhookURL(ctx echo.Context, w *entities.Webhook) string {
	baseURL := c.baseURL
	if baseURL == "" {
		scheme := "https"
		if ctx.Request().TLS == nil {
			if proto := ctx.Request().Header.Get("X-Forwarded-Proto"); proto != "" {
				scheme = proto
			} else {
				scheme = "http"
			}
		}
		host := ctx.Request().Host
		if fwdHost := ctx.Request().Header.Get("X-Forwarded-Host"); fwdHost != "" {
			host = fwdHost
		}
		baseURL = fmt.Sprintf("%s://%s", scheme, host)
	}

	switch w.WebhookType() {
	case entities.WebhookTypeGitHub:
		return fmt.Sprintf("%s/hooks/github/%s", baseURL, w.ID())
	default:
		return fmt.Sprintf("%s/hooks/custom/%s", baseURL, w.ID())
	}
}

func (c *WebhookController) setCORSHeaders(ctx echo.Context) {
	ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")
	ctx.Response().Header().Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, PATCH, POST, DELETE, OPTIONS")
	ctx.Response().Header().Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Forwarded-For, X-Forwarded-Proto, X-Forwarded-Host, X-API-Key")
	ctx.Response().Header().Set("Access-Control-Allow-Credentials", "true")
	ctx.Response().Header().Set("Access-Control-Max-Age", "86400")
}

// generateSecret generates a random secret for webhook signature verification
func generateSecret() string {
	return uuid.New().String() + uuid.New().String()
}

// validateWebhookTemplates validates all templates in the webhook request
func (c *WebhookController) validateWebhookTemplates(webhookType entities.WebhookType, req CreateWebhookRequest) error {
	return c.validateTemplates(webhookType, req.SessionConfig, req.Triggers)
}

// validateWebhookTemplatesForUpdate validates all templates in the webhook update request
func (c *WebhookController) validateWebhookTemplatesForUpdate(webhookType entities.WebhookType, req UpdateWebhookRequest) error {
	return c.validateTemplates(webhookType, req.SessionConfig, req.Triggers)
}

// validateTemplates validates all templates in session config and triggers.
func (c *WebhookController) validateTemplates(webhookType entities.WebhookType, sessionConfig *SessionConfigRequest, triggers []TriggerRequest) error {
	if sessionConfig != nil && sessionConfig.InitialMessageTemplate != "" {
		if err := c.validateInitialMessageTemplate(webhookType, sessionConfig.InitialMessageTemplate); err != nil {
			return fmt.Errorf("webhook session_config.initial_message_template: %w", err)
		}
	}

	for i, trigger := range triggers {
		if trigger.Conditions.GoTemplate != "" {
			if err := c.validateGoTemplateCondition(webhookType, trigger.Conditions.GoTemplate); err != nil {
				return fmt.Errorf("trigger[%d] (%s) conditions.go_template: %w", i, trigger.Name, err)
			}
		}

		if trigger.SessionConfig != nil && trigger.SessionConfig.InitialMessageTemplate != "" {
			if err := c.validateInitialMessageTemplate(webhookType, trigger.SessionConfig.InitialMessageTemplate); err != nil {
				return fmt.Errorf("trigger[%d] (%s) session_config.initial_message_template: %w", i, trigger.Name, err)
			}
		}
	}

	return nil
}

// validateGoTemplateCondition validates a GoTemplate condition string
func (c *WebhookController) validateGoTemplateCondition(webhookType entities.WebhookType, tmplStr string) error {
	// Only validate template syntax, not execution with test payload
	// This allows flexible payload structures without predefined schema
	evaluator := infra.NewGoTemplateEvaluator()
	_, err := template.New("condition").Funcs(evaluator.FuncMap()).Parse(tmplStr)
	if err != nil {
		return fmt.Errorf("template parse failed: %w", err)
	}

	return nil
}

// validateInitialMessageTemplate validates an initial message template
func (c *WebhookController) validateInitialMessageTemplate(webhookType entities.WebhookType, tmplStr string) error {
	// Only validate template syntax, not execution with test payload
	// This allows flexible payload structures without predefined schema
	_, err := template.New("initial_message").Parse(tmplStr)
	if err != nil {
		return fmt.Errorf("template parse failed: %w", err)
	}

	return nil
}

// Repo returns the webhook repository for external access.
func (c *WebhookController) Repo() repositories.WebhookRepository {
	return c.repo
}

func allowsGitHubConfig(ctx echo.Context, old, next *entities.WebhookSessionConfig) bool {
	if next == nil {
		return true
	}
	var previous *entities.SessionParams
	if old != nil {
		previous = old.Params()
	}
	return auth.AllowsGitHubReference(ctx.Request().Context(), previous, next.Params())
}
