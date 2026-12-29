package slackbot

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/slackidentity"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// SlackBotController handles SlackBot management API requests
type SlackBotController struct {
	repo               repositories.SlackBotRepository
	refs               automationReferences
	routes             repositories.FilteredSessionRouteRepository
	connection         Connection
	sessionManager     repositories.SessionManager
	sessionProfileRepo repositories.SessionProfileRepository
	settingsRepo       repositories.SettingsRepository
}

// NewSlackBotController creates a new SlackBotController
func NewSlackBotController(repo repositories.SlackBotRepository, dependencies ...interface{}) *SlackBotController {
	controller := &SlackBotController{repo: repo, refs: (*schedule.KubernetesManager)(nil)}
	for _, dependency := range dependencies {
		switch typed := dependency.(type) {
		case repositories.FilteredSessionRouteRepository:
			controller.routes = typed
		case *schedule.KubernetesManager:
			controller.refs = typed
		case Connection:
			controller.connection = typed
		case repositories.SessionManager:
			controller.sessionManager = typed
		case repositories.SessionProfileRepository:
			controller.sessionProfileRepo = typed
		case repositories.SettingsRepository:
			controller.settingsRepo = typed
		}
	}
	return controller
}

// SlackBotSecretRef points at keys in a Settings Secret. The values are never
// copied into the SlackBot record or returned by this API.
type SlackBotSecretRef struct {
	SecretID    string `json:"secret_id"`
	BotTokenKey string `json:"bot_token_key,omitempty"`
	AppTokenKey string `json:"app_token_key,omitempty"`
}

// --- Request/Response DTOs ---

// CreateSlackBotRequest is the request body for creating a SlackBot
type CreateSlackBotRequest struct {
	Name   string                  `json:"name"`
	Scope  entities.ResourceScope  `json:"scope,omitempty"`
	TeamID string                  `json:"team_id,omitempty"`
	Status entities.SlackBotStatus `json:"status,omitempty"`
	// Teams selects the owner's team settings for a personal bot. Omission
	// uses the authenticated owner's memberships at creation time.
	Teams               []string `json:"teams,omitempty"`
	BotTokenSecretName  string   `json:"bot_token_secret_name,omitempty"`
	BotTokenSecretKey   string   `json:"bot_token_secret_key,omitempty"`
	AllowedEventTypes   []string `json:"allowed_event_types,omitempty"`
	AllowedChannelNames []string `json:"allowed_channel_names,omitempty"`
	// AllowedUserIDs is the list of Slack user IDs allowed to trigger the bot.
	// Empty means all users are allowed. Matching is exact (e.g., "U012AB3CD").
	AllowedUserIDs []string               `json:"allowed_user_ids,omitempty"`
	SessionConfig  *SlackBotSessionConfig `json:"session_config,omitempty"`
	MaxSessions    int                    `json:"max_sessions,omitempty"`
	// NotifyOnSessionCreated controls whether the bot posts a Slack message with
	// the session URL when a new session is created. Defaults to true.
	NotifyOnSessionCreated *bool `json:"notify_on_session_created,omitempty"`
	// AllowBotMessages controls whether the bot processes messages posted by other bots.
	// Defaults to false to prevent recursive session creation.
	AllowBotMessages *bool `json:"allow_bot_messages,omitempty"`
	// PersonalFeaturesEnabled requires DM-verified owner identity before this
	// bot can operate in the owner's personal scope.
	PersonalFeaturesEnabled bool `json:"personal_features_enabled,omitempty"`
	// BotToken is the Slack bot token (xoxb-...). Write-only: stored in K8s Secret, never returned.
	BotToken string `json:"bot_token,omitempty"`
	// AppToken is the Slack app-level token (xapp-...). Write-only: stored in K8s Secret, never returned.
	AppToken string             `json:"app_token,omitempty"`
	Secret   *SlackBotSecretRef `json:"secret,omitempty"`
}

// UpdateSlackBotRequest is the request body for updating a SlackBot
type UpdateSlackBotRequest struct {
	Name   string                  `json:"name,omitempty"`
	Status entities.SlackBotStatus `json:"status,omitempty"`
	// Teams selects the owner's team settings for a personal bot. Omission
	// preserves the existing selection.
	Teams []string `json:"teams,omitempty"`
	// BotTokenSecretName is a pointer to allow clearing the value by passing an empty string "".
	// nil means "not provided / do not change"; "" means "clear (revert to global default)".
	BotTokenSecretName  *string  `json:"bot_token_secret_name"`
	BotTokenSecretKey   *string  `json:"bot_token_secret_key"`
	AllowedEventTypes   []string `json:"allowed_event_types,omitempty"`
	AllowedChannelNames []string `json:"allowed_channel_names,omitempty"`
	// AllowedUserIDs is the list of Slack user IDs allowed to trigger the bot.
	// Empty means all users are allowed. Matching is exact (e.g., "U012AB3CD").
	AllowedUserIDs []string               `json:"allowed_user_ids,omitempty"`
	SessionConfig  *SlackBotSessionConfig `json:"session_config,omitempty"`
	MaxSessions    int                    `json:"max_sessions,omitempty"`
	// NotifyOnSessionCreated controls whether the bot posts a Slack message with
	// the session URL when a new session is created. Defaults to true.
	NotifyOnSessionCreated *bool `json:"notify_on_session_created,omitempty"`
	// AllowBotMessages controls whether the bot processes messages posted by other bots.
	// Defaults to false to prevent recursive session creation.
	AllowBotMessages        *bool `json:"allow_bot_messages,omitempty"`
	PersonalFeaturesEnabled *bool `json:"personal_features_enabled,omitempty"`
	// BotToken is the Slack bot token (xoxb-...). Write-only: stored in K8s Secret, never returned.
	BotToken string `json:"bot_token,omitempty"`
	// AppToken is the Slack app-level token (xapp-...). Write-only: stored in K8s Secret, never returned.
	AppToken string             `json:"app_token,omitempty"`
	Secret   *SlackBotSecretRef `json:"secret,omitempty"`
}

// SlackBotSessionConfig is the session configuration for a SlackBot
type SlackBotSessionConfig struct {
	InitialMessageTemplate string                      `json:"initial_message_template,omitempty"`
	ReuseMessageTemplate   string                      `json:"reuse_message_template,omitempty"`
	Tags                   map[string]string           `json:"tags,omitempty"`
	Environment            map[string]string           `json:"environment,omitempty"`
	EnvironmentKeys        []string                    `json:"environment_keys,omitempty"`
	Params                 *SlackBotSessionParams      `json:"params,omitempty"`
	SessionProfileID       string                      `json:"session_profile_id,omitempty"`
	WorkspaceSelector      *entities.WorkspaceSelector `json:"workspace_selector,omitempty"`
}

// SlackBotSessionParams contains session parameters for SlackBot sessions
type SlackBotSessionParams struct {
	Pool             string `json:"pool,omitempty"`
	ManagerID        string `json:"manager_id,omitempty"`
	AgentType        string `json:"agent_type,omitempty"`
	Model            string `json:"model,omitempty"`
	Oneshot          bool   `json:"oneshot,omitempty"`
	AuthProxy        *bool  `json:"auth_proxy,omitempty"`
	CredentialSource string `json:"credential_source,omitempty"`
	// RepoFullName is the full name of the GitHub repository to clone (e.g. "org/repo").
	// When set, this repository is always used for sessions created by this SlackBot,
	// taking priority over any repository auto-detected from the Slack message text.
	RepoFullName string `json:"repo_full_name,omitempty"`
}

// SlackBotResponse is the API response for a SlackBot
type SlackBotResponse struct {
	Revision                string                  `json:"revision,omitempty"`
	ID                      string                  `json:"id"`
	Name                    string                  `json:"name"`
	UserID                  string                  `json:"user_id"`
	Scope                   entities.ResourceScope  `json:"scope,omitempty"`
	TeamID                  string                  `json:"team_id,omitempty"`
	Teams                   []string                `json:"teams,omitempty"`
	Status                  entities.SlackBotStatus `json:"status"`
	BotTokenSecretName      string                  `json:"bot_token_secret_name,omitempty"`
	BotTokenSecretKey       string                  `json:"bot_token_secret_key,omitempty"`
	AllowedEventTypes       []string                `json:"allowed_event_types,omitempty"`
	AllowedChannelNames     []string                `json:"allowed_channel_names,omitempty"`
	AllowedUserIDs          []string                `json:"allowed_user_ids,omitempty"`
	SessionConfig           *SlackBotSessionConfig  `json:"session_config,omitempty"`
	MaxSessions             int                     `json:"max_sessions"`
	NotifyOnSessionCreated  bool                    `json:"notify_on_session_created"`
	AllowBotMessages        bool                    `json:"allow_bot_messages"`
	PersonalFeaturesEnabled bool                    `json:"personal_features_enabled"`
	CreatedAt               time.Time               `json:"created_at"`
	UpdatedAt               time.Time               `json:"updated_at"`
	Secret                  *SlackBotSecretRef      `json:"secret,omitempty"`
}

// --- Handler methods ---

// getSlackBotUserID extracts the user ID from the echo context (same pattern as webhook_controller.go)
// It looks for the internal_user stored in the context by auth middleware.
func getSlackBotUserID(ctx echo.Context) string {
	if user := auth.GetUserFromContext(ctx); user != nil {
		return string(user.ID())
	}
	return ""
}

// slackBotTeams resolves the settings scopes a personal SlackBot can persist.
func slackBotTeams(ctx echo.Context, scope entities.ResourceScope, requested []string) ([]string, error) {
	if scope == entities.ScopeTeam {
		// Team-scoped bots use their owning team's settings at launch.
		return nil, nil
	}
	var allowed []string
	if authz := auth.GetAuthorizationContext(ctx); authz != nil {
		allowed = authz.TeamScope.Teams
	}
	if requested == nil {
		return allowed, nil
	}
	for _, teamID := range requested {
		if !authzscope.AllowsTeamMembership(teamID, allowed) {
			return nil, echo.NewHTTPError(http.StatusForbidden, "SlackBot team membership required")
		}
	}
	return requested, nil
}

// CreateSlackBot handles POST /slackbots
func (c *SlackBotController) CreateSlackBot(ctx echo.Context) error {
	var req CreateSlackBotRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}

	if req.Name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	if req.Status != "" && req.Status != entities.SlackBotStatusActive && req.Status != entities.SlackBotStatusPaused {
		return echo.NewHTTPError(http.StatusBadRequest, "status must be active or paused")
	}
	if err := validateWorkspaceSelector(req.SessionConfig); err != nil {
		return err
	}

	userID := getSlackBotUserID(ctx)
	if userID == "" {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}

	// Service accounts cannot use user scope; transparently route to team scope.
	{
		user := auth.GetUserFromContext(ctx)
		resolvedScope, resolvedTeamID := auth.ResolveUserScope(user, string(req.Scope), req.TeamID)
		req.Scope = entities.ResourceScope(resolvedScope)
		req.TeamID = resolvedTeamID
	}

	teams, err := slackBotTeams(ctx, req.Scope, req.Teams)
	if err != nil {
		return err
	}

	id := uuid.New().String()
	bot := entities.NewSlackBot(id, req.Name, userID)

	if req.Status != "" {
		bot.SetStatus(req.Status)
	}
	if req.Scope != "" {
		bot.SetScope(req.Scope)
	}
	if req.TeamID != "" {
		bot.SetTeamID(req.TeamID)
	}
	grant, allowed := auth.IssueSlackBot[auth.SlackBotCreate](ctx.Request().Context(), id, bot)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	if IsWorkerSecret(req.BotTokenSecretName) {
		return echo.NewHTTPError(http.StatusForbidden, "reserved worker credential")
	}
	if req.BotTokenSecretName != "" {
		bot.SetBotTokenSecretName(req.BotTokenSecretName)
	}
	if req.BotTokenSecretKey != "" {
		bot.SetBotTokenSecretKey(req.BotTokenSecretKey)
	}
	if len(req.AllowedEventTypes) > 0 {
		bot.SetAllowedEventTypes(req.AllowedEventTypes)
	}
	if len(req.AllowedChannelNames) > 0 {
		bot.SetAllowedChannelNames(req.AllowedChannelNames)
	}
	if len(req.AllowedUserIDs) > 0 {
		bot.SetAllowedUserIDs(req.AllowedUserIDs)
	}
	if req.MaxSessions > 0 {
		bot.SetMaxSessions(req.MaxSessions)
	}
	if req.SessionConfig != nil {
		if bot.SessionConfig() != nil {
			req.SessionConfig.Environment = mergeSlackBotSecretMap(bot.SessionConfig().Environment(), req.SessionConfig.Environment)
		}
		bot.SetSessionConfig(toEntitySessionConfig(req.SessionConfig))
	}
	if req.NotifyOnSessionCreated != nil {
		bot.SetNotifyOnSessionCreated(req.NotifyOnSessionCreated)
	}
	if req.AllowBotMessages != nil {
		bot.SetAllowBotMessages(req.AllowBotMessages)
	}
	bot.SetPersonalFeaturesEnabled(req.PersonalFeaturesEnabled)

	bot.SetTeams(teams)

	if req.BotToken != "" {
		bot.SetBotToken(req.BotToken)
	}
	if req.AppToken != "" {
		bot.SetAppToken(req.AppToken)
	}
	if req.Secret != nil && !sameReference(bot, req.Secret) {
		if err := c.validateSecretRef(ctx, bot, req.Secret); err != nil {
			return err
		}
		bot.SetSettingsSecret(req.Secret.SecretID, req.Secret.BotTokenKey, req.Secret.AppTokenKey)
	}

	if err := bot.Validate(); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := c.validatePersonalFeatures(ctx.Request().Context(), bot); err != nil {
		return err
	}
	if err := c.validateUnambiguousRouting(ctx.Request().Context(), bot); err != nil {
		return err
	}

	if !c.editsAllowed(ctx.Request().Context(), nil, bot) || !grant.Matches(ctx.Request().Context(), bot) {
		return echo.ErrForbidden
	}
	if err := c.bindSlackTokens(ctx.Request().Context(), bot); err != nil {
		return err
	}
	if err := c.repo.Create(grant.Bind(ctx.Request().Context()), bot); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create slackbot")
	}

	return ctx.JSON(http.StatusCreated, c.toResponse(ctx, bot))
}

func mergeSlackBotSecretMap(existing, provided map[string]string) map[string]string {
	merged := make(map[string]string, len(existing)+len(provided))
	for key, value := range existing {
		merged[key] = value
	}
	for key, value := range provided {
		merged[key] = value
	}
	return merged
}

// ListSlackBots handles GET /slackbots
func (c *SlackBotController) ListSlackBots(ctx echo.Context) error {
	actor, ok := auth.SlackBotActor(ctx.Request().Context(), entities.PermissionSlackBotList)
	if !ok {
		return echo.ErrForbidden
	}
	userID := actor.StorageIdentity().ActorID
	// Collect team IDs the user belongs to for team-scoped bot visibility
	var teamIDs []string
	if authzCtx := auth.GetAuthorizationContext(ctx); authzCtx != nil {
		teamIDs = authzCtx.TeamScope.Teams
	}

	// Read optional query parameters for filtering
	scopeParam := ctx.QueryParam("scope")
	teamIDParam := ctx.QueryParam("team_id")
	statusParam := ctx.QueryParam("status")

	// Service accounts cannot use user scope; transparently route to team scope.
	{
		user := auth.GetUserFromContext(ctx)
		scopeParam, teamIDParam = auth.ResolveUserScope(user, scopeParam, teamIDParam)
	}

	filter := repositories.SlackBotFilter{
		UserID:  userID,
		TeamIDs: teamIDs,
		Scope:   entities.ResourceScope(scopeParam),
		TeamID:  teamIDParam,
		Status:  entities.SlackBotStatus(statusParam),
	}

	bots, err := c.repo.List(ctx.Request().Context(), filter)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list slackbots")
	}

	responses := make([]*SlackBotResponse, 0, len(bots))
	for _, bot := range bots {
		if grant, ok := auth.IssueSlackBot[auth.SlackBotList](ctx.Request().Context(), bot.ID(), bot); ok && grant.Matches(ctx.Request().Context(), bot) {
			responses = append(responses, c.toResponse(ctx, bot))
		}
	}
	return ctx.JSON(http.StatusOK, responses)
}

// GetSlackBot handles GET /slackbots/:id
func (c *SlackBotController) GetSlackBot(ctx echo.Context) error {
	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}

	bot, _, err := auth.LoadSlackBot[auth.SlackBotRead](ctx.Request().Context(), id, c.repo.Get)
	if err != nil {
		return botLoadError(err)
	}

	return ctx.JSON(http.StatusOK, c.toResponse(ctx, bot))
}

// SimulateSlackBot evaluates a synthetic event without contacting Slack. Session
// creation is disabled by default and requires dry_run=false.
func (c *SlackBotController) SimulateSlackBot(ctx echo.Context) error {
	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}
	bot, grant, err := auth.LoadSlackBot[auth.SlackBotSimulate](ctx.Request().Context(), id, c.repo.Get)
	if err != nil {
		return botLoadError(err)
	}
	var req SlackBotSimulationRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if req.Event.Type == "" || req.Event.Channel == "" || req.Event.User == "" || req.Event.Ts == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "event.type, event.channel, event.user, and event.ts are required")
	}
	requestCtx := ctx.Request().Context()
	check := func(b *entities.SlackBot) bool { return grant.Matches(requestCtx, b) }
	if !req.isDryRun() {
		exec, allowed := auth.IssueSlackBot[auth.SlackBotExecute](requestCtx, id, bot)
		_, identity := auth.IssueSlackBot[auth.SlackBotIdentities](requestCtx, id, bot)
		home := identity && req.DefaultConnection && bot.Scope() == entities.ScopeUser && isSlackDirectMessage(&req.Event)
		if !allowed || bot.Status() != entities.SlackBotStatusActive && !req.AssumeActive && !home || req.DefaultConnection && slackBotCredentialGroupKey(bot) != slackBotDefaultID {
			return echo.ErrForbidden
		}
		check = func(b *entities.SlackBot) bool {
			return grant.Matches(requestCtx, b) && exec.Matches(requestCtx, b) && (b.Status() == entities.SlackBotStatusActive || req.AssumeActive || home)
		}
	}
	if !req.isDryRun() && len(bot.AllowedUserIDs()) != 0 && !slices.Contains(bot.AllowedUserIDs(), req.Event.User) {
		return echo.ErrForbidden
	}
	if i := req.BlockInteraction; i != nil && (i.UserID != req.Event.User || i.ChannelID != req.Event.Channel || i.TeamID != req.TeamID) {
		return echo.ErrForbidden
	}
	_, identity := auth.IssueSlackBot[auth.SlackBotIdentities](requestCtx, id, bot)
	repo := &simulationRepo{routes: c.routes, home: identity && req.DefaultConnection && slackBotCredentialGroupKey(bot) == slackBotDefaultID, scope: bot.Scope(), team: bot.TeamID(), owner: bot.UserID(), SlackBotRepository: c.repo, id: id, valid: check}
	if bot.Scope() == entities.ScopeUser && len(bot.Teams()) > 0 {
		manager, _ := c.refs.(*schedule.KubernetesManager)
		teams, ok := manager.SlackBotTeams(requestCtx, bot)
		if !ok {
			return echo.ErrForbidden
		}
		repo.selected = teams
	}
	result := SimulateSlackBotEvent(requestCtx, repo, c.sessionManager, c.sessionProfileRepo, c.settingsRepo, bot, req)
	if _, err := repo.Get(requestCtx, id); err != nil {
		return echo.ErrForbidden
	}
	if result.Plan != nil {
		result.Plan.Environment = nil
	}
	return ctx.JSON(http.StatusOK, result)
}

// UpdateSlackBot handles PUT /slackbots/:id
func (c *SlackBotController) UpdateSlackBot(ctx echo.Context) error {
	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}

	bot, grant, err := auth.LoadSlackBot[auth.SlackBotUpdate](ctx.Request().Context(), id, c.repo.Get)
	if err != nil {
		return botLoadError(err)
	}

	old := *bot
	candidate := *bot
	bot = &candidate
	var req UpdateSlackBotRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if req.Status != "" && req.Status != entities.SlackBotStatusActive && req.Status != entities.SlackBotStatusPaused {
		return echo.NewHTTPError(http.StatusBadRequest, "status must be active or paused")
	}
	if err := validateWorkspaceSelector(req.SessionConfig); err != nil {
		return err
	}

	teams := bot.Teams()
	if req.Teams != nil {
		teams, err = slackBotTeams(ctx, bot.Scope(), req.Teams)
	}
	if err != nil {
		return err
	}

	if req.Name != "" {
		bot.SetName(req.Name)
	}
	if req.Status != "" {
		bot.SetStatus(req.Status)
	}
	if req.BotTokenSecretName != nil && IsWorkerSecret(*req.BotTokenSecretName) {
		return echo.NewHTTPError(http.StatusForbidden, "reserved worker credential")
	}
	if req.BotTokenSecretName != nil {
		bot.SetBotTokenSecretName(*req.BotTokenSecretName)
	}
	if req.BotTokenSecretKey != nil {
		bot.SetBotTokenSecretKey(*req.BotTokenSecretKey)
	}
	if req.AllowedEventTypes != nil {
		bot.SetAllowedEventTypes(req.AllowedEventTypes)
	}
	if req.AllowedChannelNames != nil {
		bot.SetAllowedChannelNames(req.AllowedChannelNames)
	}
	if req.AllowedUserIDs != nil {
		bot.SetAllowedUserIDs(req.AllowedUserIDs)
	}
	if req.MaxSessions > 0 {
		bot.SetMaxSessions(req.MaxSessions)
	}
	if req.SessionConfig != nil {
		if old.SessionConfig() != nil {
			req.SessionConfig.Environment = mergeSlackBotSecretMap(old.SessionConfig().Environment(), req.SessionConfig.Environment)
		}
		bot.SetSessionConfig(toEntitySessionConfig(req.SessionConfig))
	}
	if req.NotifyOnSessionCreated != nil {
		bot.SetNotifyOnSessionCreated(req.NotifyOnSessionCreated)
	}
	if req.AllowBotMessages != nil {
		bot.SetAllowBotMessages(req.AllowBotMessages)
	}
	if req.PersonalFeaturesEnabled != nil {
		bot.SetPersonalFeaturesEnabled(*req.PersonalFeaturesEnabled)
	}

	bot.SetTeams(teams)

	if req.BotToken != "" {
		bot.SetBotToken(req.BotToken)
	}
	if req.AppToken != "" {
		bot.SetAppToken(req.AppToken)
	}
	if req.Secret != nil && !sameReference(bot, req.Secret) {
		if err := c.validateSecretRef(ctx, bot, req.Secret); err != nil {
			return err
		}
		bot.SetSettingsSecret(req.Secret.SecretID, req.Secret.BotTokenKey, req.Secret.AppTokenKey)
	}
	if err := bot.Validate(); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := c.validatePersonalFeatures(ctx.Request().Context(), bot); err != nil {
		return err
	}
	if err := c.validateUnambiguousRouting(ctx.Request().Context(), bot); err != nil {
		return err
	}

	if !c.editsAllowed(ctx.Request().Context(), &old, bot) || !grant.Matches(ctx.Request().Context(), bot) {
		return echo.ErrForbidden
	}
	if err := c.bindSlackTokens(ctx.Request().Context(), bot); err != nil {
		return err
	}
	if err := c.repo.Update(grant.Bind(ctx.Request().Context()), bot); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update slackbot")
	}

	return ctx.JSON(http.StatusOK, c.toResponse(ctx, bot))
}

// DeleteSlackBot handles DELETE /slackbots/:id
func (c *SlackBotController) DeleteSlackBot(ctx echo.Context) error {
	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}

	_, grant, err := auth.LoadSlackBot[auth.SlackBotDelete](ctx.Request().Context(), id, c.repo.Get)
	if err != nil {
		return botLoadError(err)
	}

	if err := c.repo.Delete(grant.Bind(ctx.Request().Context()), id); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete slackbot")
	}

	return ctx.NoContent(http.StatusNoContent)
}

func botLoadError(err error) error {
	if err == auth.ErrSlackBotDenied {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	if _, ok := err.(entities.ErrSlackBotNotFound); ok {
		return echo.NewHTTPError(http.StatusNotFound, "slackbot not found")
	}
	return echo.NewHTTPError(http.StatusInternalServerError, "failed to get slackbot")
}

func (c *SlackBotController) toResponse(ctx echo.Context, bot *entities.SlackBot) *SlackBotResponse {
	out := ToResponse(bot)
	if _, ok := auth.IssueSlackBot[auth.SlackBotIdentities](ctx.Request().Context(), bot.ID(), bot); !ok {
		out.AllowedUserIDs = nil
	}
	if _, ok := auth.IssueSlackBot[auth.SlackBotConnection](ctx.Request().Context(), bot.ID(), bot); !ok {
		out.BotTokenSecretName = ""
		out.BotTokenSecretKey = ""
		out.Secret = nil
	}
	return out
}

func (c *SlackBotController) validatePersonalFeatures(ctx context.Context, bot *entities.SlackBot) error {
	if !bot.PersonalFeaturesEnabled() {
		return nil
	}
	if c.settingsRepo == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Slack identity verification is unavailable")
	}
	settings, err := c.settingsRepo.FindByName(settingsaccess.Slack(ctx, bot.UserID()), bot.UserID())
	if err != nil || settings.SlackIdentity() == nil {
		return echo.NewHTTPError(http.StatusConflict, "complete the Slack DM challenge before enabling personal bot features")
	}
	identity := settings.SlackIdentity()
	if !slackidentity.ManagedMatches(ctx, c.settingsRepo, settings, identity.WorkspaceID, identity.MemberID) || !bot.IsUserIDAllowed(identity.MemberID) {
		return echo.NewHTTPError(http.StatusConflict, "the verified Slack identity is not authorized for this bot")
	}
	return nil
}

func (c *SlackBotController) validateUnambiguousRouting(ctx context.Context, candidate *entities.SlackBot) error {
	if candidate.Status() != entities.SlackBotStatusActive {
		return nil
	}
	group, shared := sharedRoutingGroup(candidate)
	if !shared {
		return nil
	}
	internalRepo, ok := c.repo.(repositories.SlackBotInternalRepository)
	if !ok {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "slackbot routing validation is unavailable")
	}
	bots, err := internalRepo.ListAll(ctx)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to validate slackbot routing")
	}
	for _, existing := range bots {
		if existing.ID() == candidate.ID() || existing.Status() != entities.SlackBotStatusActive {
			continue
		}
		existingGroup, existingShared := sharedRoutingGroup(existing)
		if !existingShared || existingGroup != group || !botRoutesOverlap(existing, candidate) {
			continue
		}
		return echo.NewHTTPError(http.StatusConflict,
			fmt.Sprintf("slackbot routing overlaps with %s; credential group, channel, event type, and allowed users must identify at most one active bot", existing.ID()))
	}
	return nil
}

func sharedRoutingGroup(bot *entities.SlackBot) (string, bool) {
	if bot.SettingsSecretID() != "" {
		return settingsSecretGroupKey(bot), true
	}
	// Explicit credentials get a dedicated socket worker, even when their
	// Kubernetes Secret names happen to be the same.
	if bot.BotTokenSecretName() != "" || bot.BotToken() != "" || bot.AppToken() != "" {
		return "", false
	}
	return defaultBotKey, true
}

func botRoutesOverlap(left, right *entities.SlackBot) bool {
	return exactFilterOverlap(left.AllowedUserIDs(), right.AllowedUserIDs()) &&
		exactFilterOverlap(left.AllowedEventTypes(), right.AllowedEventTypes()) &&
		channelFilterOverlap(left.AllowedChannelNames(), right.AllowedChannelNames())
}

func exactFilterOverlap(left, right []string) bool {
	if len(left) == 0 || len(right) == 0 {
		return true
	}
	values := make(map[string]struct{}, len(left))
	for _, value := range left {
		values[value] = struct{}{}
	}
	for _, value := range right {
		if _, ok := values[value]; ok {
			return true
		}
	}
	return false
}

func channelFilterOverlap(left, right []string) bool {
	if len(left) == 0 || len(right) == 0 {
		return true
	}
	for _, leftPattern := range left {
		leftPattern = normalizeConfiguredChannelPattern(leftPattern)
		for _, rightPattern := range right {
			rightPattern = normalizeConfiguredChannelPattern(rightPattern)
			if leftPattern == "" || rightPattern == "" || strings.Contains(leftPattern, rightPattern) || strings.Contains(rightPattern, leftPattern) {
				return true
			}
		}
	}
	return false
}

func normalizeConfiguredChannelPattern(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "#")
	return strings.ToLower(value)
}

// ToResponse converts a SlackBot entity to its non-secret transport form.
func ToResponse(bot *entities.SlackBot) *SlackBotResponse {
	resp := &SlackBotResponse{Revision: bot.Revision(),
		ID:                      bot.ID(),
		Name:                    bot.Name(),
		UserID:                  bot.UserID(),
		Scope:                   bot.Scope(),
		TeamID:                  bot.TeamID(),
		Teams:                   bot.Teams(),
		Status:                  bot.Status(),
		BotTokenSecretName:      bot.BotTokenSecretName(),
		BotTokenSecretKey:       bot.BotTokenSecretKey(),
		AllowedEventTypes:       bot.AllowedEventTypes(),
		AllowedChannelNames:     bot.AllowedChannelNames(),
		AllowedUserIDs:          bot.AllowedUserIDs(),
		MaxSessions:             bot.MaxSessions(),
		NotifyOnSessionCreated:  bot.NotifyOnSessionCreated(),
		AllowBotMessages:        bot.AllowBotMessages(),
		PersonalFeaturesEnabled: bot.PersonalFeaturesEnabled(),
		CreatedAt:               bot.CreatedAt(),
		UpdatedAt:               bot.UpdatedAt(),
	}
	if bot.SessionConfig() != nil {
		resp.SessionConfig = fromEntitySessionConfig(bot.SessionConfig())
	}
	if bot.SettingsSecretID() != "" {
		resp.Secret = &SlackBotSecretRef{SecretID: bot.SettingsSecretID(), BotTokenKey: bot.SettingsBotTokenKey(), AppTokenKey: bot.SettingsAppTokenKey()}
	}
	return resp
}

func (c *SlackBotController) validateSecretRef(ctx echo.Context, bot *entities.SlackBot, ref *SlackBotSecretRef) error {
	if c.settingsRepo == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "settings secrets are unavailable")
	}
	if ref.SecretID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "secret.secret_id is required")
	}
	settingsName := bot.UserID()
	if bot.Scope() == entities.ScopeTeam {
		settingsName = bot.TeamID()
	}
	grant, ok := auth.AuthorizeSettingsSecret(ctx.Request().Context(), settingsName, ref.SecretID, entities.PermissionSettingsSecretUse)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "settings secret use denied")
	}
	settings, err := c.settingsRepo.FindByName(settingsaccess.Slack(ctx.Request().Context(), settingsName), settingsName)
	if err != nil || settings == nil || !grant.Matches(ctx.Request().Context(), settings.Name(), ref.SecretID, entities.PermissionSettingsSecretUse) {
		return echo.NewHTTPError(http.StatusBadRequest, "referenced secret was not found")
	}
	botKey, appKey := ref.BotTokenKey, ref.AppTokenKey
	if botKey == "" {
		botKey = "bot-token"
	}
	if appKey == "" {
		appKey = "app-token"
	}
	if botKey == appKey {
		return echo.ErrBadRequest
	}
	for _, secret := range settings.SecretSettings() {
		if secret.ID != ref.SecretID {
			continue
		}
		if secret.Values[botKey] == "" || secret.Values[appKey] == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "referenced secret must contain non-empty bot and app token keys")
		}
		for _, projection := range secret.Projections {
			if projection.Key == botKey || projection.Key == appKey {
				return echo.NewHTTPError(http.StatusBadRequest, "Slack token keys cannot be projected")
			}
		}
		ref.BotTokenKey, ref.AppTokenKey = botKey, appKey
		return nil
	}
	return echo.NewHTTPError(http.StatusBadRequest, "referenced secret was not found")
}

func toEntitySessionConfig(cfg *SlackBotSessionConfig) *entities.WebhookSessionConfig {
	if cfg == nil {
		return nil
	}
	sc := entities.NewWebhookSessionConfig()
	sc.SetInitialMessageTemplate(cfg.InitialMessageTemplate)
	sc.SetReuseMessageTemplate(cfg.ReuseMessageTemplate)
	if cfg.Tags != nil {
		sc.SetTags(cfg.Tags)
	}
	if cfg.Environment != nil {
		sc.SetEnvironment(cfg.Environment)
	}
	if cfg.SessionProfileID != "" {
		sc.SetSessionProfileID(cfg.SessionProfileID)
	}
	if cfg.WorkspaceSelector != nil {
		sc.SetWorkspaceSelector(cfg.WorkspaceSelector)
	}
	if cfg.Params != nil {
		params := &entities.SessionParams{
			Pool:             cfg.Params.Pool,
			ManagerID:        cfg.Params.ManagerID,
			AgentType:        cfg.Params.AgentType,
			Model:            cfg.Params.Model,
			Oneshot:          cfg.Params.Oneshot,
			AuthProxy:        cfg.Params.AuthProxy,
			RepoFullName:     cfg.Params.RepoFullName,
			CredentialSource: cfg.Params.CredentialSource,
		}
		sc.SetParams(params)
	}
	return sc
}

func validateWorkspaceSelector(cfg *SlackBotSessionConfig) error {
	if cfg == nil || cfg.WorkspaceSelector == nil {
		return nil
	}
	selector := cfg.WorkspaceSelector
	selector.ID = strings.TrimSpace(selector.ID)
	selector.Name = strings.TrimSpace(selector.Name)
	if selector.ID == "" && selector.Name == "" && len(selector.Tags) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "workspace_selector requires id, name, or tags")
	}
	normalizedTags := make(map[string]string, len(selector.Tags))
	for key, value := range selector.Tags {
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if key == "" || value == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "workspace_selector tags require non-empty keys and values")
		}
		normalizedTags[key] = value
	}
	selector.Tags = normalizedTags
	return nil
}

func fromEntitySessionConfig(sc *entities.WebhookSessionConfig) *SlackBotSessionConfig {
	if sc == nil {
		return nil
	}
	cfg := &SlackBotSessionConfig{
		InitialMessageTemplate: sc.InitialMessageTemplate(),
		ReuseMessageTemplate:   sc.ReuseMessageTemplate(),
		Tags:                   sc.Tags(),
		EnvironmentKeys:        slackbotSortedMapKeys(sc.Environment()),
		SessionProfileID:       sc.SessionProfileID(),
		WorkspaceSelector:      sc.WorkspaceSelector(),
	}
	if sc.Params() != nil {
		cfg.Params = &SlackBotSessionParams{
			Pool:             sc.Params().Pool,
			ManagerID:        sc.Params().ManagerID,
			AgentType:        sc.Params().AgentType,
			Model:            sc.Params().Model,
			Oneshot:          sc.Params().Oneshot,
			AuthProxy:        sc.Params().AuthProxy,
			RepoFullName:     sc.Params().RepoFullName,
			CredentialSource: sc.Params().CredentialSource,
		}
	}
	return cfg
}

func slackbotSortedMapKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (c *SlackBotController) bindSlackTokens(ctx context.Context, bot *entities.SlackBot) error {
	if bot.SettingsSecretID() != "" {
		bot.SetBotToken("")
		bot.SetAppToken("")
		return nil
	}
	if bot.BotToken() == "" || bot.AppToken() == "" || bot.BotTokenSecretName() != "" {
		return nil
	}
	appender, ok := c.settingsRepo.(repositories.SettingsSecretAppender)
	if !ok {
		return nil
	}
	owner := bot.UserID()
	if bot.Scope() == entities.ScopeTeam {
		owner = bot.TeamID()
	}
	id := "sec_" + strings.ReplaceAll(uuid.NewSHA1(uuid.NameSpaceOID, []byte(owner+"\x00slackbot\x00"+bot.ID())).String(), "-", "")
	grant, ok := auth.AuthorizeSettingsSecret(ctx, owner, id, entities.PermissionSettingsSecretCreate)
	if !ok {
		return echo.ErrForbidden
	}
	if _, ok := auth.AuthorizeSettingsSecret(ctx, owner, id, entities.PermissionSettingsSecretUse); !ok {
		return echo.ErrForbidden
	}
	now := time.Now().UTC()
	item := entities.SecretSetting{ID: id, Name: bot.Name() + " Slack", Values: map[string]string{"bot-token": bot.BotToken(), "app-token": bot.AppToken()}, Version: 1, CreatedAt: now, UpdatedAt: now}
	if err := appender.AppendSettingsSecrets(ctx, owner, []entities.SecretSetting{item}, []auth.SettingsSecretGrant{grant}); err != nil {
		return echo.ErrConflict
	}
	bot.SetSettingsSecret(id, "bot-token", "app-token")
	bot.SetBotToken("")
	bot.SetAppToken("")
	return nil
}
