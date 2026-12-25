package schedule

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/core/resourcelabel"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const manualClaimFinalizeTimeout = 5 * time.Second

// Handlers handles schedule management endpoints
type Handlers struct {
	manager         Manager
	sessionManager  portrepos.SessionManager
	launcher        *sessionuc.LaunchUseCase
	defaultTimezone string
	clock           Clock
	ids             IDGenerator
	runtimeTimeout  time.Duration
	runtimePoll     time.Duration
}

// NewHandlers creates a new Handlers instance
func NewHandlers(manager Manager, sessionManager portrepos.SessionManager, sessionProfileRepo portrepos.SessionProfileRepository) *Handlers {
	return &Handlers{
		manager:         manager,
		sessionManager:  sessionManager,
		launcher:        sessionuc.NewLaunchUseCase(sessionManager).WithSessionProfileRepository(sessionProfileRepo),
		defaultTimezone: "Asia/Tokyo",
		clock:           realClock{},
		ids:             uuidGenerator{},
		runtimeTimeout:  sessionuc.DefaultRuntimeReadinessTimeout,
		runtimePoll:     sessionuc.DefaultRuntimePollInterval,
	}
}

// WithSettingsRepository enables personal team-profile opt-in resolution.
func (h *Handlers) WithSettingsRepository(repo portrepos.SettingsRepository) *Handlers {
	h.launcher.WithSettingsRepository(repo)
	return h
}

// NewHandlersWithTimezone creates a new Handlers instance with a custom default timezone
func NewHandlersWithTimezone(manager Manager, sessionManager portrepos.SessionManager, sessionProfileRepo portrepos.SessionProfileRepository, defaultTimezone string) *Handlers {
	return &Handlers{
		manager:         manager,
		sessionManager:  sessionManager,
		launcher:        sessionuc.NewLaunchUseCase(sessionManager).WithSessionProfileRepository(sessionProfileRepo),
		defaultTimezone: defaultTimezone,
		clock:           realClock{},
		ids:             uuidGenerator{},
		runtimeTimeout:  sessionuc.DefaultRuntimeReadinessTimeout,
		runtimePoll:     sessionuc.DefaultRuntimePollInterval,
	}
}

// WithRuntime replaces nondeterministic runtime dependencies. It is intended
// for tests and other controlled execution environments.
func (h *Handlers) WithRuntime(clock Clock, ids IDGenerator) *Handlers {
	if clock != nil {
		h.clock = clock
	}
	if ids != nil {
		h.ids = ids
	}
	return h
}

// WithRuntimeReadiness replaces runtime wait bounds for controlled tests.
func (h *Handlers) WithRuntimeReadiness(timeout, pollInterval time.Duration) *Handlers {
	h.runtimeTimeout = timeout
	h.runtimePoll = pollInterval
	return h
}

// GetName returns the name of this handler for logging
func (h *Handlers) GetName() string {
	return "ScheduleHandlers"
}

// RegisterRoutes registers schedule management routes
func (h *Handlers) RegisterRoutes(e *echo.Echo) error {
	g := e.Group("/schedules")

	g.POST("", h.CreateSchedule)
	g.GET("", h.ListSchedules)
	g.GET("/:id", h.GetSchedule)
	g.PUT("/:id", h.UpdateSchedule)
	g.DELETE("/:id", h.DeleteSchedule)
	g.POST("/:id/trigger", h.TriggerSchedule)

	log.Printf("Registered schedule management routes")
	return nil
}

// CreateScheduleRequest represents the request body for creating a schedule
type CreateScheduleRequest struct {
	Name          string                 `json:"name"`
	Scope         entities.ResourceScope `json:"scope,omitempty"`
	TeamID        string                 `json:"team_id,omitempty"`
	Status        *ScheduleStatus        `json:"status,omitempty"`
	ScheduledAt   *time.Time             `json:"scheduled_at,omitempty"`
	CronExpr      string                 `json:"cron_expr,omitempty"`
	Timezone      string                 `json:"timezone,omitempty"`
	SessionConfig SessionConfig          `json:"session_config"`
	Labels        map[string]string      `json:"labels,omitempty"`
}

// UpdateScheduleRequest represents the request body for updating a schedule
type UpdateScheduleRequest struct {
	Name          *string            `json:"name,omitempty"`
	Status        *ScheduleStatus    `json:"status,omitempty"`
	ScheduledAt   *time.Time         `json:"scheduled_at,omitempty"`
	CronExpr      *string            `json:"cron_expr,omitempty"`
	Timezone      *string            `json:"timezone,omitempty"`
	SessionConfig *SessionConfig     `json:"session_config,omitempty"`
	Labels        *map[string]string `json:"labels,omitempty"`
}

// ScheduleResponse represents the response for a schedule
type ScheduleResponse struct {
	ID               string                        `json:"id"`
	Name             string                        `json:"name"`
	UserID           string                        `json:"user_id"`
	Scope            entities.ResourceScope        `json:"scope,omitempty"`
	TeamID           string                        `json:"team_id,omitempty"`
	Status           ScheduleStatus                `json:"status"`
	Labels           map[string]string             `json:"labels,omitempty"`
	ScheduledAt      *time.Time                    `json:"scheduled_at,omitempty"`
	CronExpr         string                        `json:"cron_expr,omitempty"`
	Timezone         string                        `json:"timezone,omitempty"`
	SessionConfig    ScheduleSessionConfigResponse `json:"session_config"`
	NextExecutionAt  *time.Time                    `json:"next_execution_at,omitempty"`
	ExecutionCount   int                           `json:"execution_count"`
	LastExecution    *ExecutionRecord              `json:"last_execution,omitempty"`
	ExecutionHistory []ExecutionRecord             `json:"execution_history,omitempty"`
	CreatedAt        time.Time                     `json:"created_at"`
	UpdatedAt        time.Time                     `json:"updated_at"`
}

type ScheduleSessionConfigResponse struct {
	EnvironmentKeys  []string                `json:"environment_keys,omitempty"`
	Tags             map[string]string       `json:"tags,omitempty"`
	Params           *entities.SessionParams `json:"params,omitempty"`
	ReuseSession     bool                    `json:"reuse_session,omitempty"`
	ReuseMessage     string                  `json:"reuse_message,omitempty"`
	SessionProfileID string                  `json:"session_profile_id,omitempty"`
}

// CreateSchedule handles POST /schedules
func (h *Handlers) CreateSchedule(c echo.Context) error {
	h.setCORSHeaders(c)

	var req CreateScheduleRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	// Validate request
	if req.Name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	if req.ScheduledAt == nil && req.CronExpr == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "either scheduled_at or cron_expr must be set")
	}
	if req.Status != nil && *req.Status != ScheduleStatusActive && *req.Status != ScheduleStatusPaused {
		return echo.NewHTTPError(http.StatusBadRequest, "status must be active or paused")
	}
	if err := resourcelabel.Validate(req.Labels); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// Validate cron expression if provided
	if req.CronExpr != "" {
		parser := NewCronParser()
		if err := parser.Validate(req.CronExpr); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid cron expression: "+err.Error())
		}
	}

	// Use default timezone if not provided
	timezone := req.Timezone
	if timezone == "" {
		timezone = h.defaultTimezone
	}

	// Validate timezone
	if _, err := time.LoadLocation(timezone); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid timezone: "+timezone)
	}

	// Get user from context
	user := auth.GetUserFromContext(c)
	var userID string
	if user != nil {
		userID = string(user.ID())
	} else {
		userID = "anonymous"
	}

	// Resolve scope for service accounts: service accounts are transparently routed
	// to team scope so that their resources are owned by the team, not a personal user.
	resolvedScope, resolvedTeamID := auth.ResolveUserScope(user, string(req.Scope), req.TeamID)
	req.Scope = entities.ResourceScope(resolvedScope)
	req.TeamID = resolvedTeamID

	// Validate team scope: user must be a member of the team.
	// Use AuthorizationContext.CanCreateInTeam which handles service accounts correctly
	// (service accounts have their team populated in TeamScope.TeamPermissions).
	if req.Scope == entities.ScopeTeam {
		if req.TeamID == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "team_id is required when scope is 'team'")
		}
		if user == nil {
			return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required for team-scoped schedules")
		}
		if authzCtx := auth.GetAuthorizationContext(c); authzCtx == nil || !authzCtx.CanCreateInTeam(req.TeamID) {
			log.Printf("User %s is not a member of team %s", userID, req.TeamID)
			return echo.NewHTTPError(http.StatusForbidden, "You are not a member of this team")
		}
	}

	// Never persist the request credential in a schedule. Runtime credentials
	// are resolved from managed settings when the worker asks the control API to
	// create a session; bearer tokens are authentication material, not schedule
	// configuration.
	sessionConfig := req.SessionConfig

	// For user-scoped schedules, capture the creator's team memberships so that
	// the background worker can inject team-level settings (Bedrock, MCP, etc.)
	// when executing the schedule without an HTTP auth context.
	var userTeams []string
	if req.Scope != entities.ScopeTeam {
		if azCtx := auth.GetAuthorizationContext(c); azCtx != nil {
			userTeams = azCtx.TeamScope.Teams
		}
	}

	status := ScheduleStatusActive
	if req.Status != nil {
		status = *req.Status
	}

	// Create schedule
	schedule := &Schedule{
		ID:            h.ids.New(),
		Name:          req.Name,
		UserID:        userID,
		Scope:         req.Scope,
		TeamID:        req.TeamID,
		UserTeams:     userTeams,
		Status:        status,
		Labels:        resourcelabel.Copy(req.Labels),
		ScheduledAt:   req.ScheduledAt,
		CronExpr:      req.CronExpr,
		Timezone:      timezone,
		SessionConfig: sessionConfig,
	}

	// Calculate next execution time
	nextAt, err := CalculateNextExecution(schedule, h.clock.Now())
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "failed to calculate next execution: "+err.Error())
	}
	schedule.NextExecutionAt = nextAt

	if err := h.manager.Create(c.Request().Context(), schedule); err != nil {
		log.Printf("Failed to create schedule: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to create schedule")
	}

	log.Printf("Created schedule %s (%s) for user %s", schedule.ID, schedule.Name, userID)

	return c.JSON(http.StatusCreated, h.toResponse(schedule))
}

// ListSchedules handles GET /schedules
func (h *Handlers) ListSchedules(c echo.Context) error {
	h.setCORSHeaders(c)

	user := auth.GetUserFromContext(c)
	scopeFilter := c.QueryParam("scope")
	teamIDFilter := c.QueryParam("team_id")

	// Resolve scope for service accounts: transparently route to team scope.
	scopeFilter, teamIDFilter = auth.ResolveUserScope(user, scopeFilter, teamIDFilter)

	var userID string
	var userTeamIDs []string
	if user != nil {
		userID = string(user.ID())
		// Extract user's team IDs for filtering team-scoped schedules
		if resolved, ok := user.ResolvedTeamIDs(); ok {
			userTeamIDs = resolved
		} else if githubInfo := user.GitHubInfo(); githubInfo != nil {
			for _, team := range githubInfo.Teams() {
				teamSlug := fmt.Sprintf("%s/%s", team.Organization, team.TeamSlug)
				userTeamIDs = append(userTeamIDs, teamSlug)
			}
		}
	}

	// Build filter (without UserID to get all schedules, we'll filter by authorization below)
	filter := ScheduleFilter{
		Scope:   entities.ResourceScope(scopeFilter),
		TeamID:  teamIDFilter,
		TeamIDs: userTeamIDs,
	}
	labelSelector, err := resourcelabel.ParseSelector(c.QueryParams()["label"])
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// Filter by status if provided
	if status := c.QueryParam("status"); status != "" {
		filter.Status = ScheduleStatus(status)
	}

	// For non-team scope, always filter by user ID - even admins should not see
	// other users' personal schedules. Admin privileges apply to team-scoped resources only.
	if user != nil && scopeFilter != "team" && teamIDFilter == "" {
		filter.UserID = userID
	}

	schedules, err := h.manager.List(c.Request().Context(), filter)
	if err != nil {
		log.Printf("Failed to list schedules: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to list schedules")
	}

	// Filter by user authorization (supports both user-scoped and team-scoped)
	// IMPORTANT: Resources are isolated by scope - team scope resources are only visible
	// when explicitly filtering by scope=team, and user scope resources are only visible
	// when filtering by scope=user or no scope filter (default to user scope)
	responses := make([]ScheduleResponse, 0, len(schedules))
	for _, s := range schedules {
		if !resourcelabel.Matches(s.Labels, labelSelector) {
			continue
		}

		// Scope isolation: resources are only visible within their respective scope
		// - scope=team filter: only show team-scoped resources
		// - scope=user filter or no filter: only show user-scoped resources
		scheduleScope := s.GetScope() // Use GetScope() to handle default value
		if scopeFilter == string(entities.ScopeTeam) {
			// Only show team-scoped schedules
			if scheduleScope != entities.ScopeTeam {
				continue
			}
		} else {
			// Default to user scope: only show user-scoped schedules
			if scheduleScope == entities.ScopeTeam {
				continue
			}
		}

		// Admin can access all team-scoped schedules; user-scoped requires ownership.
		// Admin privileges do not extend to other users' personal resources.
		if scheduleScope == entities.ScopeTeam {
			// Team-scoped: admin or team member can see
			if user != nil && (user.IsAdmin() || user.IsMemberOfTeam(s.TeamID)) {
				responses = append(responses, h.toResponse(s))
			}
		} else {
			// User-scoped: only owner can see, regardless of admin status
			if user != nil && s.UserID == string(user.ID()) {
				responses = append(responses, h.toResponse(s))
			}
		}
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"schedules": responses,
	})
}

// GetSchedule handles GET /schedules/:id
func (h *Handlers) GetSchedule(c echo.Context) error {
	h.setCORSHeaders(c)

	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Schedule ID is required")
	}

	schedule, err := h.manager.Get(c.Request().Context(), id)
	if err != nil {
		if _, ok := err.(ErrScheduleNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "Schedule not found")
		}
		log.Printf("Failed to get schedule %s: %v", id, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get schedule")
	}

	// Check authorization
	if !h.userCanAccessSchedule(c, schedule) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this schedule")
	}

	return c.JSON(http.StatusOK, h.toResponse(schedule))
}

// UpdateSchedule handles PUT /schedules/:id
func (h *Handlers) UpdateSchedule(c echo.Context) error {
	h.setCORSHeaders(c)

	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Schedule ID is required")
	}

	schedule, err := h.manager.Get(c.Request().Context(), id)
	if err != nil {
		if _, ok := err.(ErrScheduleNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "Schedule not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get schedule")
	}

	// Check authorization
	if !h.userCanAccessSchedule(c, schedule) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to update this schedule")
	}

	var req UpdateScheduleRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	// Apply updates
	if req.Name != nil {
		schedule.Name = *req.Name
	}
	if req.Status != nil {
		schedule.Status = *req.Status
	}
	if req.ScheduledAt != nil {
		schedule.ScheduledAt = req.ScheduledAt
	}
	if req.CronExpr != nil {
		// Validate new cron expression
		if *req.CronExpr != "" {
			parser := NewCronParser()
			if err := parser.Validate(*req.CronExpr); err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, "invalid cron expression: "+err.Error())
			}
		}
		schedule.CronExpr = *req.CronExpr
	}
	if req.Timezone != nil {
		if *req.Timezone != "" {
			if _, err := time.LoadLocation(*req.Timezone); err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, "invalid timezone: "+*req.Timezone)
			}
		}
		schedule.Timezone = *req.Timezone
	}
	if req.SessionConfig != nil {
		if req.SessionConfig.Environment == nil {
			req.SessionConfig.Environment = schedule.SessionConfig.Environment
		} else {
			req.SessionConfig.Environment = mergeScheduleSecretMap(schedule.SessionConfig.Environment, req.SessionConfig.Environment)
		}
		schedule.SessionConfig = *req.SessionConfig
	}
	if req.Labels != nil {
		if err := resourcelabel.Validate(*req.Labels); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		schedule.Labels = resourcelabel.Copy(*req.Labels)
	}

	// Refresh UserTeams from the current auth context so that team membership
	// changes since schedule creation are picked up.
	if schedule.GetScope() != entities.ScopeTeam {
		if azCtx := auth.GetAuthorizationContext(c); azCtx != nil {
			schedule.UserTeams = azCtx.TeamScope.Teams
		}
	}

	// Recalculate next execution if schedule changed
	if req.ScheduledAt != nil || req.CronExpr != nil || req.Status != nil {
		nextAt, err := CalculateNextExecution(schedule, h.clock.Now())
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "failed to calculate next execution: "+err.Error())
		}
		schedule.NextExecutionAt = nextAt
	}

	if err := h.manager.Update(c.Request().Context(), schedule); err != nil {
		if errors.Is(err, ErrExecutionUnavailable) || apierrors.IsConflict(err) {
			return echo.NewHTTPError(http.StatusConflict, "Schedule changed or the requested transition is unavailable")
		}
		log.Printf("Failed to update schedule %s: %v", id, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to update schedule")
	}

	log.Printf("Updated schedule %s", id)

	return c.JSON(http.StatusOK, h.toResponse(schedule))
}

func mergeScheduleSecretMap(existing, provided map[string]string) map[string]string {
	merged := make(map[string]string, len(existing)+len(provided))
	for key, value := range existing {
		merged[key] = value
	}
	for key, value := range provided {
		merged[key] = value
	}
	return merged
}

// DeleteSchedule handles DELETE /schedules/:id
func (h *Handlers) DeleteSchedule(c echo.Context) error {
	h.setCORSHeaders(c)

	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Schedule ID is required")
	}

	schedule, err := h.manager.Get(c.Request().Context(), id)
	if err != nil {
		if _, ok := err.(ErrScheduleNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "Schedule not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get schedule")
	}

	// Check authorization
	if !h.userCanAccessSchedule(c, schedule) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to delete this schedule")
	}

	if err := h.manager.Delete(c.Request().Context(), id); err != nil {
		log.Printf("Failed to delete schedule %s: %v", id, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete schedule")
	}

	log.Printf("Deleted schedule %s", id)

	return c.JSON(http.StatusOK, map[string]interface{}{
		"message": "Schedule deleted successfully",
		"id":      id,
	})
}

// TriggerSchedule handles POST /schedules/:id/trigger
func (h *Handlers) TriggerSchedule(c echo.Context) error {
	h.setCORSHeaders(c)

	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Schedule ID is required")
	}

	schedule, err := h.manager.Get(c.Request().Context(), id)
	if err != nil {
		if _, ok := err.(ErrScheduleNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "Schedule not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get schedule")
	}

	// Check authorization
	if !h.userCanAccessSchedule(c, schedule) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to trigger this schedule")
	}

	// Build the launch request for this manual trigger.
	// For the Teams field we prefer the live auth context (most up-to-date team
	// memberships), falling back to the memberships captured at schedule creation time.
	scheduleScope := schedule.GetScope() // Use GetScope() to handle default value
	executedAt := h.clock.Now()
	ctx := c.Request().Context()
	pending, err := h.manager.BeginManualExecution(ctx, schedule, executedAt)
	if err != nil {
		if errors.Is(err, ErrExecutionUnavailable) || apierrors.IsConflict(err) {
			return echo.NewHTTPError(http.StatusConflict, "Schedule is not available for execution")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to reserve schedule execution")
	}
	sessionID := pending.SessionID

	// Resolve user teams: prefer live auth context, fall back to saved UserTeams
	var userTeams []string
	authzCtx := auth.GetAuthorizationContext(c)
	if authzCtx != nil {
		userTeams = authzCtx.TeamScope.Teams
	} else {
		userTeams = schedule.UserTeams
	}
	teams := sessionuc.ResolveTeams(scheduleScope, schedule.TeamID, userTeams)

	// /start owns reuse. Distinct manual reservations can share a timestamp.
	tags := schedule.SessionConfig.SessionTags(schedule.ID, schedule.Name, executedAt)
	if !schedule.SessionConfig.ReuseSession {
		tags["schedule_execution_id"] = pending.ExecutionID
	}

	var initialMessage, githubToken, agentType, model, pool, managerID string
	var slackParams *entities.SlackParams
	var sandbox *entities.SandboxParams
	var docker *entities.DockerParams
	var authProxy *bool
	var initialMessageWaitSecond *int
	var cycleMessage, sessionTTL string
	var cycleMaxCount int
	if schedule.SessionConfig.Params != nil {
		initialMessage = schedule.SessionConfig.Params.Message
		// For team-scoped schedules, do not use the creator's github_token
		if scheduleScope != entities.ScopeTeam {
			githubToken = schedule.SessionConfig.Params.GithubToken
		}
		agentType = schedule.SessionConfig.Params.AgentType
		model = schedule.SessionConfig.Params.Model
		pool = schedule.SessionConfig.Params.Pool
		managerID = schedule.SessionConfig.Params.ManagerID
		slackParams = schedule.SessionConfig.Params.Slack
		sandbox = schedule.SessionConfig.Params.Sandbox
		docker = schedule.SessionConfig.Params.Docker
		authProxy = schedule.SessionConfig.Params.AuthProxy
		initialMessageWaitSecond = schedule.SessionConfig.Params.InitialMessageWaitSecond
		cycleMessage = schedule.SessionConfig.Params.CycleMessage
		cycleMaxCount = schedule.SessionConfig.Params.CycleMaxCount
		sessionTTL = sessionuc.ResolveSessionTTL(schedule.SessionConfig.Params)
	}

	result, err := h.launcher.Launch(c.Request().Context(), sessionID, sessionuc.LaunchRequest{
		TriggerExecutionID:       pending.ExecutionID,
		TriggerExpiresAt:         pending.ExpiresAt.Unix(),
		UserID:                   schedule.UserID,
		Scope:                    scheduleScope,
		TeamID:                   schedule.TeamID,
		Teams:                    teams,
		Environment:              schedule.SessionConfig.Environment,
		Tags:                     tags,
		InitialMessage:           initialMessage,
		GithubToken:              githubToken,
		AgentType:                agentType,
		Model:                    model,
		Pool:                     pool,
		ManagerID:                managerID,
		SlackParams:              slackParams,
		Sandbox:                  sandbox,
		Docker:                   docker,
		AuthProxy:                authProxy,
		InitialMessageWaitSecond: initialMessageWaitSecond,
		CycleMessage:             cycleMessage,
		CycleMaxCount:            cycleMaxCount,
		SessionTTL:               sessionTTL,
		RepoInfo:                 extractRepositoryInfo(tags, sessionID),
		SessionProfileID:         schedule.SessionConfig.SessionProfileID,
		ReuseMatchTags:           tags,
		ReuseMessage:             schedule.SessionConfig.EffectiveReuseMessage(),
		ReuseSession:             schedule.SessionConfig.ReuseSession,
		DeferReuseToStart:        true,
	})
	if err != nil {
		log.Printf("Failed to trigger schedule %s: %v", id, err)

		// Record failed execution
		record := ExecutionRecord{
			ExecutedAt: executedAt,
			Status:     "failed",
			Error:      err.Error(),
		}
		if err := h.finalizeManualClaim(ctx, id, pending, record); err != nil {
			log.Printf("Failed to finalize schedule %s: %v", id, err)
		}

		return c.JSON(http.StatusServiceUnavailable, map[string]interface{}{
			"message": "Failed to create session: " + err.Error(),
		})
	}

	runtime, runtimeErr := sessionuc.WaitForRuntimeReadiness(ctx, result.SessionID, h.runtimeTimeout, h.runtimePoll,
		func(_ context.Context, id string) (entities.Session, error) {
			return h.sessionManager.GetSession(id), nil
		})
	if runtimeErr == nil && !runtime.Ready {
		runtimeErr = errors.New(runtime.Message)
	}
	if runtimeErr != nil {
		log.Printf("Session %s failed runtime readiness for schedule %s: %v", result.SessionID, id, runtimeErr)
		record := ExecutionRecord{
			ExecutedAt: executedAt,
			SessionID:  result.SessionID,
			Status:     "failed",
			Error:      runtimeErr.Error(),
			Retryable:  runtime.Status != "" && !runtime.Ready,
		}
		if err := h.finalizeManualClaim(ctx, id, pending, record); err != nil {
			log.Printf("Failed to finalize schedule %s: %v", id, err)
		}
		return c.JSON(http.StatusServiceUnavailable, map[string]interface{}{
			"message":    "Session failed to become ready: " + runtimeErr.Error(),
			"session_id": result.SessionID,
		})
	}

	// Record successful execution
	record := ExecutionRecord{
		ExecutedAt:    executedAt,
		SessionID:     result.SessionID,
		Status:        "success",
		SessionReused: result.SessionReused,
	}
	if err := h.finalizeManualClaim(ctx, id, pending, record); err != nil {
		log.Printf("Failed to record execution for schedule %s: %v", id, err)
	}

	if result.SessionReused {
		log.Printf("Manually triggered schedule %s, reused session %s", id, result.SessionID)
	} else {
		log.Printf("Manually triggered schedule %s, created session %s", id, result.SessionID)
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"session_id":     result.SessionID,
		"triggered_at":   record.ExecutedAt,
		"session_reused": result.SessionReused,
	})
}

func (h *Handlers) finalizeManualClaim(ctx context.Context, id string, pending *PendingExecution, record ExecutionRecord) error {
	// The execution record and claim cleanup must survive an HTTP disconnect.
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), manualClaimFinalizeTimeout)
	defer cancel()
	return h.manager.FinalizeClaim(finalizeCtx, id, pending.ExecutionID, pending.ExpiresAt.Unix(), record)
}

// toResponse converts a Schedule to ScheduleResponse
func (h *Handlers) toResponse(s *Schedule) ScheduleResponse {
	return ScheduleResponse{
		ID:               s.ID,
		Name:             s.Name,
		UserID:           s.UserID,
		Scope:            s.GetScope(), // Use GetScope() to handle default value
		TeamID:           s.TeamID,
		Status:           s.Status,
		Labels:           resourcelabel.Copy(s.Labels),
		ScheduledAt:      s.ScheduledAt,
		CronExpr:         s.CronExpr,
		Timezone:         s.Timezone,
		SessionConfig:    scheduleSessionConfigResponse(s.SessionConfig),
		NextExecutionAt:  s.NextExecutionAt,
		ExecutionCount:   s.ExecutionCount,
		LastExecution:    s.LastExecution,
		ExecutionHistory: s.ExecutionHistory,
		CreatedAt:        s.CreatedAt,
		UpdatedAt:        s.UpdatedAt,
	}
}

func scheduleSessionConfigResponse(config SessionConfig) ScheduleSessionConfigResponse {
	keys := make([]string, 0, len(config.Environment))
	for key := range config.Environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	params := cloneRedactedSessionParams(config.Params)
	return ScheduleSessionConfigResponse{EnvironmentKeys: keys, Tags: config.Tags, Params: params, ReuseSession: config.ReuseSession, ReuseMessage: config.ReuseMessage, SessionProfileID: config.SessionProfileID}
}

func cloneRedactedSessionParams(params *entities.SessionParams) *entities.SessionParams {
	if params == nil {
		return nil
	}
	copy := *params
	copy.GithubToken = ""
	if params.Docker != nil {
		dockerCopy := *params.Docker
		dockerCopy.Registries = append([]entities.DockerRegistry(nil), params.Docker.Registries...)
		for i := range dockerCopy.Registries {
			dockerCopy.Registries[i].Password = ""
		}
		copy.Docker = &dockerCopy
	}
	return &copy
}

// userCanAccessSchedule checks if the current user can access the schedule
// For team-scoped schedules, all team members have access
// For user-scoped schedules, only the owner has access
func (h *Handlers) userCanAccessSchedule(c echo.Context, schedule *Schedule) bool {
	user := auth.GetUserFromContext(c)
	if user == nil {
		return false
	}
	return user.CanAccessResource(
		entities.UserID(schedule.UserID),
		string(schedule.GetScope()), // Use GetScope() to handle default value
		schedule.TeamID,
	)
}

// setCORSHeaders sets CORS headers for all schedule endpoints
func (h *Handlers) setCORSHeaders(c echo.Context) {
	c.Response().Header().Set("Access-Control-Allow-Origin", "*")
	c.Response().Header().Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, PATCH, POST, DELETE, OPTIONS")
	c.Response().Header().Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Forwarded-For, X-Forwarded-Proto, X-Forwarded-Host, X-API-Key")
	c.Response().Header().Set("Access-Control-Allow-Credentials", "true")
	c.Response().Header().Set("Access-Control-Max-Age", "86400")
}
