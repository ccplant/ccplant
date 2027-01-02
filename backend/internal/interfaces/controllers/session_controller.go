package controllers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	corerepo "github.com/takutakahashi/agentapi-proxy/internal/core/repository"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/sessionttl"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// SessionCreator is an interface for creating sessions
type SessionCreator interface {
	CreateSession(ctx context.Context, sessionID string, req entities.StartRequest, userID, userRole string, teams []string) (entities.Session, error)
	DeleteSessionByID(sessionID string) error
}

type sessionStartPreviewer interface {
	PreviewSession(ctx context.Context, sessionID string, req entities.StartRequest, userID, userRole string, teams []string) (*entities.SessionStartPreview, error)
}

type pendingSessionAllocationDeleter interface {
	DeletePendingSessionAllocation(ctx context.Context, sessionID string) (bool, error)
}

type sessionStatusMessageProvider interface {
	StatusMessage() string
}

type sessionErrorCodeProvider interface {
	ErrorCode() string
}

type sessionStatusCacheUpdater interface {
	SetStatusSilent(string)
}

// SessionManagerProvider provides access to the session manager
// This allows the session manager to be swapped at runtime (e.g., for testing)
type SessionManagerProvider interface {
	GetSessionManager() repositories.SessionManager
}

type ESMControlTunnel interface {
	IsConnected(context.Context, string) bool
	Do(context.Context, string, string, string, *http.Request) (*http.Response, error)
}

type esmControlEnqueuer interface {
	Enqueue(context.Context, string, string, string, *http.Request) (string, error)
}

type esmControlCommandReader interface {
	CommandResult(context.Context, string) (bool, int, error)
}

type sessionAnnotationUpdater interface {
	UpdateSessionAnnotations(ctx context.Context, sessionID string, patch entities.UpdateSessionAnnotationsRequest) (entities.SessionAnnotations, error)
}

type sessionAnnotationsProvider interface {
	Annotations() entities.SessionAnnotations
}

type sessionSandboxPolicyProvider interface {
	SandboxPolicyID() string
}

type sessionModelOptionsProvider interface {
	ModelOptions() []string
}

type sessionStatusUsageRecorder interface {
	RecordStatus(context.Context, repositories.SessionStatusEvent) error
	ResolveDimensions(context.Context, string) (repositories.SessionUsageDimensions, error)
	RecordResolvedStatus(context.Context, repositories.SessionUsageDimensions, repositories.SessionStatusEvent) error
}

type sessionConfigurationOwnerProvider interface {
	ConfigurationOwnerReference() (apiVersion, kind, name, uid string)
}

// SessionController handles session management endpoints
type SessionController struct {
	githubWebhookRepo      repositories.WebhookRepository
	sandboxPolicies        repositories.SandboxPolicyRepository
	shareController        *ShareController
	scheduleManager        schedule.Manager
	sessionManagerProvider SessionManagerProvider
	sessionCreator         SessionCreator
	validateTeamUC         *sessionuc.ValidateTeamAccessUseCase
	sessionRouteRepo       repositories.SessionRouteRepository
	settingsRepo           repositories.SettingsRepository
	slackBotRepo           repositories.SlackBotRepository
	slackPosting           *SlackPostingController
	sessionProfileRepo     repositories.SessionProfileRepository
	contextTemplateRepo    repositories.SessionContextTemplateRepository
	sessionStateStore      services.SessionStateStore
	sessionRunnerStore     sessionRunnerAllocationStore
	sessionStatusRecorder  sessionStatusUsageRecorder
	esmControlTunnel       ESMControlTunnel
	statusSubscribersMu    sync.RWMutex
	statusSubscribers      map[uint64]chan repositories.SessionStatusEvent
	statusSubscriberLatest map[string]repositories.SessionStatusEvent
	nextStatusSubscriberID uint64
	routeStatusBus         repositories.RouteStatusEventBus
	routeStatusOrigin      string
	routeStatusOutbox      chan repositories.SessionStatusEvent
	// routeReconcile remembers, across reconciliation passes, since when a
	// routed runtime has been observed disconnected.
	routeReconcile      routeReconcileState
	githubTokenResolver interface {
		ResolveAccessToken(context.Context, *entities.User, string) (string, error)
		ResolveAccessTokenForOrganization(context.Context, *entities.User, string) (string, string, bool, error)
		IssueBrokerLeaseForOrganization(context.Context, string, string, string) (string, string, bool, error)
		IssueBrokerLeaseForRepositories(context.Context, string, string, string, string, []string, *entities.User) (string, string, bool, error)
		ResolveSessionConnection(context.Context, string, string) (string, string, string, error)
		RevokeBrokerLeases(context.Context, string) error
	}
	sessionTokenDebug     bool
	githubBrokerBaseURL   string
	scheduleSessionTTL    string
	webhookSessionTTL     string
	interactiveSessionTTL string
	slackbotSessionTTL    string
	sessionTTLDeletions   sessionttl.Repository
}

func WithGitHubTokenResolver(resolver interface {
	ResolveAccessToken(context.Context, *entities.User, string) (string, error)
	ResolveAccessTokenForOrganization(context.Context, *entities.User, string) (string, string, bool, error)
	IssueBrokerLeaseForOrganization(context.Context, string, string, string) (string, string, bool, error)
	IssueBrokerLeaseForRepositories(context.Context, string, string, string, string, []string, *entities.User) (string, string, bool, error)
	ResolveSessionConnection(context.Context, string, string) (string, string, string, error)
	RevokeBrokerLeases(context.Context, string) error
}) SessionControllerOption {
	return func(c *SessionController) { c.githubTokenResolver = resolver }
}

// WithSessionTokenDebug enables safe token-routing diagnostics. Token values are never logged.
func WithSessionTokenDebug(enabled bool) SessionControllerOption {
	return func(c *SessionController) { c.sessionTokenDebug = enabled }
}

// WithGitHubBrokerBaseURL sets the session-reachable broker base URL, including any API prefix.
func WithGitHubBrokerBaseURL(baseURL string) SessionControllerOption {
	return func(c *SessionController) { c.githubBrokerBaseURL = baseURL }
}

func WithScheduleExecutionManager(manager schedule.Manager) SessionControllerOption {
	return func(c *SessionController) { c.scheduleManager = manager }
}

func WithScheduleSessionTTL(ttl string) SessionControllerOption {
	return func(c *SessionController) { c.scheduleSessionTTL = ttl }
}

func WithWebhookSessionTTL(ttl string) SessionControllerOption {
	return func(c *SessionController) { c.webhookSessionTTL = ttl }
}

func WithInteractiveSessionTTL(ttl string) SessionControllerOption {
	return func(c *SessionController) { c.interactiveSessionTTL = ttl }
}

func WithSlackbotSessionTTL(ttl string) SessionControllerOption {
	return func(c *SessionController) { c.slackbotSessionTTL = ttl }
}

func WithSessionTTLDeletionRepository(repo sessionttl.Repository) SessionControllerOption {
	return func(c *SessionController) { c.sessionTTLDeletions = repo }
}

func applySessionTTLDefault(req *entities.StartRequest, defaultTTL string, reuseSession bool) {
	if defaultTTL == "" || reuseSession {
		return
	}
	if sessionuc.ResolveSessionTTL(req.Params) != "" {
		return
	}
	if req.Params == nil {
		req.Params = &entities.SessionParams{}
	}
	req.Params.SessionTTL = defaultTTL
}

func (c *SessionController) githubRepositoriesForSession(ctx context.Context, req entities.StartRequest, userID string, authzCtx *auth.AuthorizationContext) ([]string, error) {
	repositories := append([]string(nil), req.ProfileGitHubRepositories...)
	for _, repository := range req.ProfileRepositories {
		repositories = append(repositories, "^"+regexp.QuoteMeta(repository.FullName)+"$")
	}
	if len(repositories) == 0 && c.sessionProfileRepo != nil {
		profile, _, err := c.resolveSessionProfile(ctx, req.SessionProfileID, req.SessionProfileVersion, userID, req.Scope, req.TeamID, req.Tags, authzCtx)
		if err != nil {
			return nil, err
		}
		profileConfig, err := sessionuc.ResolveEffectiveSessionProfileConfigForTeams(ctx, c.sessionProfileRepo, profile, req.Scope, userID, req.TeamID, authorizationTeamIDs(authzCtx))
		if err != nil {
			return nil, err
		}
		repositories = append(repositories, profileConfig.GitHubRepositories()...)
		for _, repository := range profileConfig.ProfileRepositories() {
			repositories = append(repositories, "^"+regexp.QuoteMeta(repository.Repository)+"$")
		}
	}
	settingsName := ""
	switch req.Scope {
	case entities.ScopeTeam:
		settingsName = req.TeamID
	case entities.ScopeUser:
		settingsName = userID
	}
	if settingsName != "" && c.settingsRepo != nil {
		exists, err := c.settingsRepo.Exists(settingsaccess.Launch(ctx, settingsName), settingsName)
		if err != nil {
			return nil, fmt.Errorf("check scoped GitHub repositories: %w", err)
		}
		if exists {
			settings, err := c.settingsRepo.FindByName(settingsaccess.Launch(ctx, settingsName), settingsName)
			if err != nil {
				return nil, fmt.Errorf("load scoped GitHub repositories: %w", err)
			}
			if settings != nil {
				repositories = append(repositories, settings.GitHubRepositories()...)
			}
		}
	}
	return normalizeRepositoryPatterns(repositories)
}

func (c *SessionController) githubRoutingDefaults(ctx context.Context, req entities.StartRequest, userID string, authzCtx *auth.AuthorizationContext) (string, string, error) {
	repository := sessionRepository(req)
	connectionID := ""
	if req.Params != nil {
		connectionID = req.Params.ConnectionID
	}
	if c.sessionProfileRepo == nil || (repository != "" && connectionID != "") {
		return repository, connectionID, nil
	}
	profile, _, err := c.resolveSessionProfile(ctx, req.SessionProfileID, req.SessionProfileVersion, userID, req.Scope, req.TeamID, req.Tags, authzCtx)
	if err != nil {
		return "", "", err
	}
	config, err := sessionuc.ResolveEffectiveSessionProfileConfigForTeams(ctx, c.sessionProfileRepo, profile, req.Scope, userID, req.TeamID, authorizationTeamIDs(authzCtx))
	if err != nil {
		return "", "", err
	}
	if connectionID == "" && config.Params() != nil {
		connectionID = config.Params().ConnectionID
	}
	if repository == "" {
		if repositories := config.ProfileRepositories(); len(repositories) > 0 {
			repository = repositories[0].Repository
		}
	}
	return repository, connectionID, nil
}

// NewSessionController creates a new SessionController instance
func NewSessionController(
	sessionManagerProvider SessionManagerProvider,
	sessionCreator SessionCreator,
	opts ...SessionControllerOption,
) *SessionController {
	c := &SessionController{
		sessionManagerProvider: sessionManagerProvider,
		sessionCreator:         sessionCreator,
		validateTeamUC:         sessionuc.NewValidateTeamAccessUseCase(),
		statusSubscribers:      make(map[uint64]chan repositories.SessionStatusEvent),
		statusSubscriberLatest: make(map[string]repositories.SessionStatusEvent),
		routeStatusOrigin:      uuid.NewString(),
		routeStatusOutbox:      make(chan repositories.SessionStatusEvent, routeStatusOutboxSize),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// SessionControllerOption is a functional option for SessionController
type SessionControllerOption func(*SessionController)

// WithSessionRouteRepository sets the session route repository on the controller
func WithSessionRouteRepository(repo repositories.SessionRouteRepository) SessionControllerOption {
	return func(c *SessionController) {
		c.sessionRouteRepo = repo
	}
}

// WithSettingsRepository sets the settings repository on the controller
func WithSettingsRepository(repo repositories.SettingsRepository) SessionControllerOption {
	return func(c *SessionController) {
		c.settingsRepo = repo
	}
}

// WithSlackPosting enables session-scoped Slack posting grants.
func WithSlackPosting(controller *SlackPostingController) SessionControllerOption {
	return func(c *SessionController) { c.slackPosting = controller }
}

// WithSlackBotRepository enables authoritative admission checks for signed Slack triggers.
func WithSlackBotRepository(repo repositories.SlackBotRepository) SessionControllerOption {
	return func(c *SessionController) {
		c.slackBotRepo = repo
	}
}

// WithSessionProfileRepository sets the session profile repository on the controller
func WithSessionProfileRepository(repo repositories.SessionProfileRepository) SessionControllerOption {
	return func(c *SessionController) {
		c.sessionProfileRepo = repo
	}
}

func WithSessionContextTemplates(repo repositories.SessionContextTemplateRepository, store services.SessionStateStore) SessionControllerOption {
	return func(c *SessionController) { c.contextTemplateRepo, c.sessionStateStore = repo, store }
}

func WithESMControlTunnel(tunnel ESMControlTunnel) SessionControllerOption {
	return func(c *SessionController) { c.esmControlTunnel = tunnel }
}

type sessionRunnerAllocationStore interface {
	GetAllocation(context.Context, string) (*sessionrunnercore.Allocation, error)
}

func WithSessionRunnerStore(store sessionRunnerAllocationStore) SessionControllerOption {
	return func(c *SessionController) { c.sessionRunnerStore = store }
}

func WithSessionStatusUsageRecorder(recorder sessionStatusUsageRecorder) SessionControllerOption {
	return func(c *SessionController) { c.sessionStatusRecorder = recorder }
}

func (c *SessionController) SetSessionStatusUsageRecorder(recorder sessionStatusUsageRecorder) {
	c.sessionStatusRecorder = recorder
}

// getSessionManager returns the current session manager
func (c *SessionController) getSessionManager() repositories.SessionManager {
	return c.sessionManagerProvider.GetSessionManager()
}

// GetName returns the name of this handler for logging
func (c *SessionController) GetName() string {
	return "SessionController"
}

// RegisterRoutes registers session management routes
func (c *SessionController) RegisterRoutes(e *echo.Echo) error {
	// Session management routes
	e.POST("/start", c.StartSession)
	e.GET("/search", c.SearchSessions)
	e.PATCH("/sessions/:sessionId/annotations", c.UpdateSessionAnnotations)
	e.POST("/sessions/:sessionId/resume", c.ResumeSession)
	e.POST("/sessions/:sessionId/restart", c.RestartSession)
	e.GET("/sessions/:sessionId/restart", c.RestartStatus)
	e.POST("/sessions/:sessionId/pause", c.PauseSession)
	e.POST("/sessions/:sessionId/templateize", c.TemplateizeSession)
	e.POST("/sessions/:sessionId/workspace", c.SaveSessionAsWorkspace)
	e.POST("/workspaces/imports/claude", c.ImportClaudeWorkspace)
	e.GET("/workspaces", c.ListWorkspaces)
	e.GET("/workspaces/:workspaceId", c.GetWorkspace)
	e.PATCH("/workspaces/:workspaceId", c.UpdateWorkspace)
	e.DELETE("/workspaces/:workspaceId", c.DeleteWorkspace)
	e.GET("/session-context-templates", c.ListSessionContextTemplates)
	e.GET("/session-context-templates/:templateId", c.GetSessionContextTemplate)
	e.PATCH("/session-context-templates/:templateId", c.UpdateSessionContextTemplate)
	e.DELETE("/session-context-templates/:templateId", c.DeleteSessionContextTemplate)
	e.DELETE("/sessions/:sessionId", c.DeleteSession)

	// Session proxy route
	e.Any("/:sessionId/*", c.RouteToSession)

	log.Printf("Registered session management routes")
	return nil
}

// StartSession handles POST /start requests to start a new agentapi server
func (c *SessionController) StartSession(ctx echo.Context) error {
	return telemetry.LoggedOperationErr(ctx.Request().Context(), "controllers.SessionController.StartSession", func(requestCtx context.Context) error {
		ctx.SetRequest(ctx.Request().WithContext(requestCtx))
		return c.startSession(ctx)
	})
}

func (c *SessionController) startSession(ctx echo.Context) error {
	c.setCORSHeaders(ctx)
	dryRun := false
	if raw := ctx.QueryParam("dry_run"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "dry_run must be a boolean")
		}
		dryRun = parsed
	}

	sessionID := uuid.New().String()
	var startReq entities.StartRequest
	claims, triggered := ctx.Get("trigger_execution_claims").(executiontoken.ExecutionClaims)
	if triggered {
		sessionID = claims.SessionID
	}
	if err := ctx.Bind(&startReq); err != nil {
		log.Print("Invalid start body, using defaults")
	}
	if triggered && claims.SlackBotID != "" && (claims.SlackRequestHash == "" || claims.SlackDryRun != dryRun || claims.SlackRequestHash != executiontoken.WebhookRequestDigest(startReq)) {
		return echo.ErrForbidden
	}
	if triggered && claims.WebhookID != "" {
		if dryRun || !c.admitWebhook(ctx.Request().Context(), claims, startReq) {
			return echo.NewHTTPError(http.StatusConflict, "Webhook dispatch unavailable or already attempted")
		}
	} else if triggered && claims.ScheduleID != "" {
		manager, ok := c.scheduleManager.(interface {
			AdmitStart(context.Context, executiontoken.ExecutionClaims, *entities.StartRequest) error
		})
		if !ok || dryRun {
			return echo.NewHTTPError(http.StatusConflict, "Schedule admission unavailable")
		}
		if err := manager.AdmitStart(ctx.Request().Context(), claims, &startReq); err != nil {
			switch err {
			case schedule.ErrDispatchIdentity, schedule.ErrDispatchReference, schedule.ErrDispatchMembership:
				return echo.NewHTTPError(http.StatusConflict, err.Error())
			case schedule.ErrExecutionUnavailable:
				return echo.NewHTTPError(http.StatusConflict, "Schedule reservation expired or already attempted")
			}
			if errors.As(err, new(schedule.ErrScheduleNotFound)) {
				return echo.NewHTTPError(http.StatusConflict, "Schedule reservation not found")
			}

			return echo.NewHTTPError(http.StatusConflict, "Schedule dispatch unavailable or already attempted")
		}
	} else {
		if triggered && c.getSessionManager().GetSession(sessionID) != nil {
			return ctx.JSON(http.StatusOK, map[string]interface{}{"session_id": sessionID})
		}
	}
	sessionTTLDefault := c.interactiveSessionTTL
	if claims, ok := ctx.Get("trigger_execution_claims").(executiontoken.ExecutionClaims); ok {
		startReq.AutonomousLaunch = true
		switch {
		case claims.ScheduleID != "":
			sessionTTLDefault = c.scheduleSessionTTL
		case claims.WebhookID != "":
			sessionTTLDefault = c.webhookSessionTTL
		case claims.SlackBotID != "":
			sessionTTLDefault = c.slackbotSessionTTL
		default:
			sessionTTLDefault = ""
		}
		// Bind worker-triggered identity and ownership to the signed claims.
		startReq.Scope = claims.Scope
		startReq.TeamID = claims.TeamID
		startReq.TriggeredUserID = claims.TriggeredUserID
		if startReq.Tags == nil {
			startReq.Tags = make(map[string]string)
		}
		for key, id := range map[string]string{"slackbot_id": claims.SlackBotID, "schedule_id": claims.ScheduleID, "webhook_id": claims.WebhookID} {
			delete(startReq.Tags, key)
			if id != "" {
				startReq.Tags[key] = id
			}
		}
		credentialSource := ""
		if startReq.Params != nil {
			credentialSource = startReq.Params.CredentialSource
		}
		ctx.SetRequest(ctx.Request().WithContext(withTriggerCredentialPrincipal(ctx.Request().Context(), claims, credentialSource)))
		if claims.SlackBotID != "" {
			if err := c.authorizeSlackTrigger(ctx.Request().Context(), claims, startReq); err != nil {
				return err
			}
		}
	}
	explicitSandbox := startReq.Params != nil && startReq.Params.Sandbox != nil
	explicitDocker := startReq.Params != nil && startReq.Params.Docker != nil

	// Get authorization context from middleware (guaranteed to be non-nil by AuthMiddleware)
	if auth.GetAuthorizationContext(ctx) == nil || auth.GetAuthorizationContext(ctx).User == nil {
		return echo.ErrUnauthorized
	}
	authzCtx := auth.GetAuthorizationContext(ctx)
	user := authzCtx.User
	userID := string(user.ID())

	var userRole string
	if len(user.Roles()) > 0 {
		userRole = string(user.Roles()[0])
	} else {
		userRole = "user"
	}

	// Use pre-resolved team information from authorization context
	teams := authzCtx.TeamScope.Teams
	log.Printf("[SESSION_DEBUG] Using authz context for user %s, teams count: %d", userID, len(teams))

	// Normalize scope: default to "user" if not specified.
	// This prevents downstream failures (e.g. memory dump) that require a valid scope.
	if startReq.Scope == "" {
		startReq.Scope = entities.ScopeUser
	}

	// Service accounts cannot use user scope.
	// Automatically route to the service account's team scope.
	{
		resolvedScope, resolvedTeamID := authzCtx.ResolveScope(string(startReq.Scope), startReq.TeamID)
		if resolvedScope != string(startReq.Scope) || resolvedTeamID != startReq.TeamID {
			log.Printf("[SESSION_DEBUG] Service account %s: routing scope %q → %q (team %q)", userID, startReq.Scope, resolvedScope, resolvedTeamID)
		}
		startReq.Scope = entities.ResourceScope(resolvedScope)
		startReq.TeamID = resolvedTeamID
	}
	if startReq.Scope == entities.ScopeTeam && startReq.TeamID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "team_id is required for team scope")
	}
	if !sessionAllowed(ctx, entities.PermissionSessionStart, sessionID, userID, string(startReq.Scope), startReq.TeamID) {
		return echo.ErrForbidden
	}
	repository, profileConnectionID, err := c.githubRoutingDefaults(ctx.Request().Context(), startReq, userID, authzCtx)
	if err != nil {
		return sessionProfileResolutionHTTPError(err)
	}
	if fullName, parseErr := corerepo.FullNameFromURL(strings.TrimSpace(repository)); parseErr == nil {
		repository = fullName
	}
	if profileConnectionID != "" {
		if startReq.Params == nil {
			startReq.Params = &entities.SessionParams{}
		}
		if startReq.Params.ConnectionID == "" {
			startReq.Params.ConnectionID = profileConnectionID
		}
	}
	if claims, ok := ctx.Get("trigger_execution_claims").(executiontoken.ExecutionClaims); ok {
		ctx.SetRequest(ctx.Request().WithContext(c.bindGitHubAutomation(ctx.Request().Context(), claims, startReq, repository, profileConnectionID, authzCtx)))
	}
	brokerConfigured := false
	useBroker := shouldUseGitHubBroker(startReq, repository)
	log.Printf("[GITHUB_BROKER] Routing session %s scope=%s repository=%q use_broker=%t explicit_token=%t explicit_connection=%t resolver_available=%t",
		sessionID, startReq.Scope, repository, useBroker, startReq.Params != nil && startReq.Params.GithubToken != "", startReq.Params != nil && startReq.Params.ConnectionID != "", c.githubTokenResolver != nil)
	var allowedRepositories []string
	if !useBroker && (startReq.Scope == entities.ScopeTeam || startReq.Scope == entities.ScopeUser) && repository == "" && (startReq.Params == nil || startReq.Params.GithubToken == "") && c.githubTokenResolver != nil {
		allowedRepositories, err = c.githubRepositoriesForSession(ctx.Request().Context(), startReq, userID, authzCtx)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		useBroker = len(allowedRepositories) > 0
	}
	if useBroker && c.githubTokenResolver != nil {

		var lease, connectionID string
		var matched bool
		var err error
		preferredConnectionID := ""
		if startReq.Params != nil {
			// A request or profile can select a connection explicitly. Otherwise
			// the broker selects by repository organization.
			preferredConnectionID = startReq.Params.ConnectionID
		}
		var brokerUser *entities.User
		if startReq.Scope == entities.ScopeUser {
			brokerUser = user
		}
		if dryRun {
			if repository == "" {
				matched = len(allowedRepositories) > 0
				connectionID = preferredConnectionID
			} else if preferredConnectionID != "" {
				matched = true
				connectionID = preferredConnectionID
			} else {
				_, connectionID, matched, err = c.githubTokenResolver.ResolveAccessTokenForOrganization(ctx.Request().Context(), user, repositoryOwner(repository))
			}
			lease = "<generated-at-apply>"
		} else {
			if allowedRepositories == nil {
				allowedRepositories, err = c.githubRepositoriesForSession(ctx.Request().Context(), startReq, userID, authzCtx)
				if err != nil {
					return echo.NewHTTPError(http.StatusBadRequest, err.Error())
				}
			}
			lease, connectionID, matched, err = c.githubTokenResolver.IssueBrokerLeaseForRepositories(ctx.Request().Context(), sessionID, preferredConnectionID, repositoryOwner(repository), repository, allowedRepositories, brokerUser)
		}
		if err != nil {
			log.Printf("[GITHUB_BROKER] Failed to issue lease for session %s repository=%q connection_id=%q: %v", sessionID, repository, connectionID, err)
			if errors.Is(err, echo.ErrForbidden) {
				return echo.ErrForbidden
			}
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if matched {
			brokerConfigured = true
			if startReq.Params != nil {
				startReq.Params.GithubToken = ""
			}
			if startReq.Environment == nil {
				startReq.Environment = make(map[string]string)
			}
			if connectionID != "" {
				if err := c.applyGitHubConnectionURLs(ctx.Request().Context(), &startReq, connectionID); err != nil {
					if !dryRun {
						c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
					}
					if errors.Is(err, echo.ErrForbidden) {
						return echo.ErrForbidden
					}
					return echo.NewHTTPError(http.StatusBadRequest, err.Error())
				}
			}
			brokerURL, err := githubBrokerURL(ctx, sessionID, c.githubBrokerBaseURL)
			if err != nil {
				if !dryRun {
					c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
				}
				if errors.Is(err, echo.ErrForbidden) {
					return echo.ErrForbidden
				}
				return echo.NewHTTPError(http.StatusBadRequest, err.Error())
			}
			startReq.Environment["AGENTAPI_GITHUB_BROKER_URL"] = brokerURL
			startReq.Environment["AGENTAPI_GITHUB_BROKER_TOKEN"] = lease
			startReq.Environment["AGENTAPI_GITHUB_CONNECTION_ID"] = connectionID
			c.logSessionTokenRouting(sessionID, "team-broker", connectionID, "")
			log.Printf("[GITHUB_BROKER] Issued lease for session %s repository=%q connection_id=%q", sessionID, repository, connectionID)
		} else {
			log.Printf("[GITHUB_BROKER] No eligible connection for session %s repository=%q requested_connection_id=%q resolved_connection_id=%q; falling back to direct authentication", sessionID, repository, preferredConnectionID, connectionID)
		}
	}
	if !brokerConfigured && startReq.Params != nil && startReq.Params.ConnectionID != "" {
		if c.githubTokenResolver == nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "GitHub connection credentials are unavailable")
		}
		token, err := c.githubTokenResolver.ResolveAccessToken(ctx.Request().Context(), user, startReq.Params.ConnectionID)
		if err != nil {
			if errors.Is(err, echo.ErrForbidden) {
				return echo.ErrForbidden
			}
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		startReq.Params.GithubToken = token
		if err := c.applyGitHubConnectionURLs(ctx.Request().Context(), &startReq, startReq.Params.ConnectionID); err != nil {
			if errors.Is(err, echo.ErrForbidden) {
				return echo.ErrForbidden
			}
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		c.logSessionTokenRouting(sessionID, "explicit", startReq.Params.ConnectionID, startReq.Params.GithubToken)
	} else if !brokerConfigured && (startReq.Params == nil || startReq.Params.GithubToken == "") && repositoryOwner(repository) != "" && c.githubTokenResolver != nil {
		token, connectionID, matched, err := c.githubTokenResolver.ResolveAccessTokenForOrganization(ctx.Request().Context(), user, repositoryOwner(repository))
		if err != nil {
			if errors.Is(err, echo.ErrForbidden) {
				return echo.ErrForbidden
			}
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if matched {
			if startReq.Params == nil {
				startReq.Params = &entities.SessionParams{}
			}
			startReq.Params.GithubToken = token
			startReq.Params.ConnectionID = connectionID
			if err := c.applyGitHubConnectionURLs(ctx.Request().Context(), &startReq, connectionID); err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, err.Error())
			}
			c.logSessionTokenRouting(sessionID, "organization", connectionID, startReq.Params.GithubToken)
		} else {
			if err := populateLoginConnection(ctx, &startReq); err != nil {
				return err
			}
			if startReq.Params != nil && startReq.Params.ConnectionID != "" {
				if err := c.applyGitHubConnectionURLs(ctx.Request().Context(), &startReq, startReq.Params.ConnectionID); err != nil {
					return echo.NewHTTPError(http.StatusBadRequest, err.Error())
				}
			}
			if startReq.Params != nil {
				c.logSessionTokenRouting(sessionID, "login-connection", startReq.Params.ConnectionID, startReq.Params.GithubToken)
			}
		}
	} else if !brokerConfigured {
		if err := populateLoginConnection(ctx, &startReq); err != nil {
			return err
		}
		if startReq.Params != nil {
			if startReq.Params.ConnectionID != "" {
				if err := c.applyGitHubConnectionURLs(ctx.Request().Context(), &startReq, startReq.Params.ConnectionID); err != nil {
					return echo.NewHTTPError(http.StatusBadRequest, err.Error())
				}
			}
			c.logSessionTokenRouting(sessionID, "login-connection", startReq.Params.ConnectionID, startReq.Params.GithubToken)
		}
	}

	contextTemplate, err := c.resolveStartWorkspace(ctx, &startReq, dryRun)
	if err != nil {
		return err
	}

	if startReq.SessionProfileVersion < 0 || (startReq.SessionProfileVersion > 0 && startReq.SessionProfileID == "") {
		return echo.NewHTTPError(http.StatusBadRequest, "session_profile_version requires an explicit session_profile_id")
	}

	// Persist the explicit input before profile defaults are merged.
	input := startReq
	input.ReuseMatchTags, input.ReuseMessage, input.StopBeforeReuse = nil, "", false
	input.ReuseSession = false
	input.LimitMatchTags, input.MaxSessions = nil, 0
	startInput, err := json.Marshal(input)
	if err != nil {
		return echo.NewHTTPError(500, "failed to preserve session input")
	}
	profileResolution := map[string]interface{}{"reason": "profile_repository_unavailable"}
	var postingProfile *entities.SessionProfile
	if triggered && claims.ScheduleProfileHash != "" && c.sessionProfileRepo == nil {
		return echo.ErrForbidden
	}
	if c.sessionProfileRepo != nil {
		profile, profileReason, err := c.resolveSessionProfile(
			ctx.Request().Context(),
			startReq.SessionProfileID,
			startReq.SessionProfileVersion,
			userID,
			startReq.Scope,
			startReq.TeamID,
			startReq.Tags,
			authzCtx,
		)
		if err != nil {
			return err
		}
		profileResolution = map[string]interface{}{"reason": profileReason}
		if profile != nil {
			profileResolution["selected_profile_id"] = profile.ID()
			profileResolution["selected_profile_name"] = profile.Name()
			profileResolution["selected_profile_version"] = profile.Version()
			if tags := profile.SelectorTags(); len(tags) > 0 {
				profileResolution["selector_tags"] = tags
			}
		}
		profileCfg, err := sessionuc.ResolveEffectiveSessionProfileConfigForTeams(
			ctx.Request().Context(),
			c.sessionProfileRepo,
			profile,
			startReq.Scope,
			userID,
			startReq.TeamID,
			teams,
		)
		if err != nil {
			return sessionProfileResolutionHTTPError(err)
		}
		// AdmitStart consumed the reservation and reconstructed the stored request.
		if triggered && claims.ScheduleProfileHash != "" {
			if claims.ScheduleID == "" || claims.WebhookID != "" || claims.SlackBotID != "" ||
				claims.Scope != entities.ScopeUser || claims.TeamID != "" || claims.UserID != userID ||
				claims.ScheduleProfileHash != auth.ScheduleProfileDigest(profile, profileCfg, userID, startReq.SessionProfileID) {
				return echo.NewHTTPError(http.StatusForbidden, "schedule profile changed or unavailable")
			}
			digest := executiontoken.WebhookProfileRolesDigest(profile.ID(), profileCfg.APITokenRoles(), profileCfg.AuthorizedTeamIDs())
			ctx.SetRequest(ctx.Request().WithContext(context.WithValue(ctx.Request().Context(), triggerRolesKey{}, admittedRoles{claims, digest})))
		} else if profile != nil && !auth.AuthorizeProfileSettingsSecrets(ctx.Request().Context(), profile, profileCfg) &&
			(!triggered || !auth.AuthorizeWebhookProfileSecrets(ctx.Request().Context(), claims, startReq, profile, profileCfg)) {
			return echo.NewHTTPError(http.StatusForbidden, "settings secret use denied")
		}
		applySessionProfile(&startReq, profile, profileCfg, explicitSandbox, explicitDocker)
		postingProfile = profile
		if profile != nil && profile.Scope() == entities.ScopeTeam && startReq.Scope != entities.ScopeTeam {
			source, sourceErr := sessionuc.ResolvePersonalTeamProfileCredentialSource(
				ctx.Request().Context(), c.settingsRepo, userID, profile.ID(),
			)
			if sourceErr != nil {
				return echo.NewHTTPError(http.StatusInternalServerError, "failed to resolve team profile credential preference")
			}
			if startReq.Params == nil {
				startReq.Params = &entities.SessionParams{}
			}
			startReq.Params.CredentialSource = source
		}
		if !teamIDsSubset(startReq.ProfileAuthorizedTeamIDs, teams) {
			return echo.NewHTTPError(http.StatusForbidden, "session profile authorizes a team the current user cannot read")
		}
	}
	if triggered && claims.WebhookID != "" && (claims.WebhookProfileRolesHash != "" || len(startReq.ProfileAPITokenRoles) > 0) {
		if claims.WebhookProfileRolesHash == "" || claims.WebhookProfileRolesHash != executiontoken.WebhookProfileRolesDigest(startReq.ResolvedSessionProfileID, startReq.ProfileAPITokenRoles, startReq.ProfileAuthorizedTeamIDs) {
			return echo.NewHTTPError(http.StatusForbidden, "webhook profile roles changed or unavailable")
		}
		ctx.SetRequest(ctx.Request().WithContext(context.WithValue(ctx.Request().Context(), triggerRolesKey{}, admittedRoles{claims, claims.WebhookProfileRolesHash})))
	}
	if startReq.Params != nil && len(startReq.Params.Storages) > 0 {
		actor, ok := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
		if !ok || !actor.HasPermission(entities.PermissionStorageAttach) {
			return echo.NewHTTPError(http.StatusForbidden, "storage attachment denied")
		}
	}
	// Carry the denial through asynchronous allocation, where the original
	// HTTP principal is no longer present.
	if actor, ok := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context()); ok && !actor.HasPermission(entities.PermissionCredentialsUse) {
		if startReq.Params == nil {
			startReq.Params = &entities.SessionParams{}
		}
		startReq.Params.CredentialSource = "none"
	}
	launchActor, _ := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
	if len(startReq.ProfileAPITokenRoles) > 0 || launchActor.UsesSessionAPIRoles() {
		startReq.ReuseMatchTags, startReq.ReuseMessage = nil, ""
	}
	reuseResolution := map[string]interface{}{"reason": "reuse_not_requested", "requested": false}
	var policyBinding *sandboxPolicyBinding
	if startReq.Params != nil && startReq.Params.Sandbox != nil {
		policyBinding, err = bindSandboxPolicy(ctx.Request().Context(), c.sandboxPolicies, startReq.Params.Sandbox.PolicyID, startReq.Scope, startReq.TeamID)
		if err != nil {
			return err
		}
	}
	if contextTemplate != nil && startReq.SrcSessionID == "" {
		if err := c.checkWorkspaceLaunch(ctx, contextTemplate, startReq); err != nil {
			return err
		}
	}
	if dryRun {
		if existingID, reused, status, err := c.previewReuseStartSession(ctx, startReq, userID); err != nil {
			return err
		} else if reused {
			return ctx.JSON(http.StatusOK, map[string]interface{}{
				"dry_run": true, "session_id": existingID, "decision": "reuse",
				"reuse":      map[string]interface{}{"session_id": existingID, "status": status, "stop_before_reuse": startReq.StopBeforeReuse},
				"resolution": map[string]interface{}{"reuse": map[string]interface{}{"requested": true, "reason": "matching_live_session_selected", "session_id": existingID, "status": status}},
			})
		} else if len(startReq.ReuseMatchTags) > 0 && startReq.ReuseMessage != "" {
			reuseResolution = map[string]interface{}{"reason": "no_matching_live_session", "requested": true}
		}
	} else if existingID, reused, err := c.reuseStartSession(ctx, startReq, userID); err != nil {
		return err
	} else if reused {
		return ctx.JSON(http.StatusOK, map[string]interface{}{"session_id": existingID, "session_reused": true})
	}
	if startReq.MaxSessions > 0 && len(c.getSessionManager().ListSessions(entities.SessionFilter{Tags: startReq.LimitMatchTags})) >= startReq.MaxSessions {
		return echo.NewHTTPError(http.StatusTooManyRequests, fmt.Sprintf("session limit reached: maximum %d sessions", startReq.MaxSessions))
	}
	reuseSession := startReq.ReuseSession
	startReq.ReuseMatchTags, startReq.ReuseMessage, startReq.StopBeforeReuse = nil, "", false
	startReq.ReuseSession = false
	startReq.LimitMatchTags, startReq.MaxSessions = nil, 0
	applySessionTTLDefault(&startReq, sessionTTLDefault, reuseSession)
	var sessionTTLDuration time.Duration
	if ttlValue := sessionuc.ResolveSessionTTL(startReq.Params); ttlValue != "" {
		ttl, err := time.ParseDuration(ttlValue)
		if err != nil || ttl <= 0 {
			return echo.NewHTTPError(http.StatusBadRequest, "session_ttl must be a positive Go duration")
		}
		sessionTTLDuration = ttl
	}
	if !dryRun {
		if store, ok := c.sessionRunnerStore.(sessionConfigurationStore); ok {
			config := &sessionrunnercore.Configuration{SessionID: sessionID, TriggeredUserID: startReq.TriggeredUserID, Input: startInput, ProfileID: startReq.ResolvedSessionProfileID, UserID: userID, Scope: string(startReq.Scope), TeamID: startReq.TeamID, Teams: teams}
			if err := store.CreateConfiguration(ctx.Request().Context(), config); err != nil {
				return echo.NewHTTPError(503, "failed to preserve session input")
			}
		}
	}

	if dryRun {
		previewer, ok := c.sessionCreator.(sessionStartPreviewer)
		if !ok {
			return echo.NewHTTPError(http.StatusNotImplemented, "session start dry-run is not supported")
		}
		preview, err := previewer.PreviewSession(ctx.Request().Context(), sessionID, startReq, userID, userRole, teams)
		if err != nil {
			if errors.Is(err, sessionrunnercore.ErrUnauthorized) {
				return echo.NewHTTPError(http.StatusForbidden, "session workload identity is not allowed")
			}
			var quotaErr *sessionrunnercore.QuotaExceededError
			if errors.As(err, &quotaErr) {
				return ctx.JSON(http.StatusTooManyRequests, map[string]any{
					"error": quotaErr.Error(), "pool": quotaErr.Pool, "binding_id": quotaErr.BindingID,
					"max_concurrent": quotaErr.MaxConcurrent, "active": quotaErr.Active,
				})
			}
			var httpErr *echo.HTTPError
			if errors.As(err, &httpErr) {
				return httpErr
			}
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		effectiveRequest, requestRedactions, err := redactSessionStartPreview(startReq)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to encode effective request")
		}
		settings, settingsRedactions, err := redactSessionStartPreview(preview.Settings)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to encode session settings")
		}
		redactions := make([]string, 0, len(requestRedactions)+len(settingsRedactions))
		for _, path := range requestRedactions {
			redactions = append(redactions, "/effective_request"+path)
		}
		for _, path := range settingsRedactions {
			redactions = append(redactions, "/settings"+path)
		}
		sort.Strings(redactions)
		effects := []map[string]interface{}{{"kind": "persist_configuration", "would_execute": true}, {"kind": "create_session", "would_execute": true}}
		if sessionTTLDuration > 0 {
			effects = append(effects, map[string]interface{}{"kind": "schedule_ttl_deletion", "would_execute": true, "after_active": sessionTTLDuration.String()})
		}
		if startReq.SrcSessionID != "" {
			effects = append([]map[string]interface{}{{"kind": "create_workspace_snapshot", "would_execute": true}}, effects...)
		}
		if preview.Placement.Transport == repositories.SessionRouteTransportDirectRuntime {
			effects = append(effects, map[string]interface{}{"kind": "enqueue_allocation", "would_execute": true}, map[string]interface{}{"kind": "save_session_route", "would_execute": true})
		}
		resolution := map[string]interface{}{"reuse": reuseResolution, "profile": profileResolution}
		if placementResolution, ok := preview.Resolution.(map[string]interface{}); ok {
			for key, value := range placementResolution {
				resolution[key] = value
			}
		}
		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"dry_run": true, "session_id": sessionID, "decision": "create",
			"effective_request": effectiveRequest, "resolved_session_profile_id": startReq.ResolvedSessionProfileID,
			"resolved_session_profile_version": startReq.ResolvedSessionProfileVersion,
			"placement":                        preview.Placement, "settings": settings, "redactions": redactions,
			"resolution": resolution,
			"effects":    effects,
			"warnings":   []string{"Dry-run does not reserve capacity; a later start may resolve differently."},
		})
	}

	hasSlackPosting := postingProfile != nil && postingProfile.Config().SlackPosting() != nil
	if hasSlackPosting {
		if !sessionAllowed(ctx, entities.PermissionSessionStart, sessionID, userID, string(startReq.Scope), startReq.TeamID) {
			return echo.ErrForbidden
		}
		if c.slackPosting == nil {
			return echo.ErrServiceUnavailable
		}
		if err := c.slackPosting.bind(ctx.Request().Context(), sessionID, userID, startReq, postingProfile); err != nil {
			c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
			return err
		}
	}
	err = policyBinding.check(ctx.Request().Context())
	if err == nil {
		err = c.checkWorkspaceLaunch(ctx, contextTemplate, startReq)
	}
	if err != nil {
		if hasSlackPosting {
			c.slackPosting.deleteGrant(ctx.Request().Context(), sessionID)
		}
		c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
		return err
	}
	if !sessionAllowed(ctx, entities.PermissionSessionStart, sessionID, userID, string(startReq.Scope), startReq.TeamID) {
		if hasSlackPosting {
			c.slackPosting.deleteGrant(ctx.Request().Context(), sessionID)
		}
		return echo.ErrForbidden
	}
	session, err := c.sessionCreator.CreateSession(ctx.Request().Context(), sessionID, startReq, userID, userRole, teams)
	if err != nil {
		if hasSlackPosting {
			c.slackPosting.deleteGrant(ctx.Request().Context(), sessionID)
		}
		c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
		if errors.Is(err, sessionrunnercore.ErrUnauthorized) {
			return echo.NewHTTPError(http.StatusForbidden, "session workload identity is not allowed")
		}
		var quotaErr *sessionrunnercore.QuotaExceededError
		if errors.As(err, &quotaErr) {
			return ctx.JSON(http.StatusTooManyRequests, map[string]any{
				"error":          quotaErr.Error(),
				"pool":           quotaErr.Pool,
				"binding_id":     quotaErr.BindingID,
				"max_concurrent": quotaErr.MaxConcurrent,
				"active":         quotaErr.Active,
			})
		}
		var roleError *echo.HTTPError
		if errors.As(err, &roleError) {
			return roleError
		}
		log.Printf("Failed to create session: %v", err)
		var connectionErr *entities.ModelConnectionConfigurationError
		if errors.As(err, &connectionErr) {
			return echo.NewHTTPError(http.StatusInternalServerError, connectionErr.Error())
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to create session")
	}
	c.recordContextTemplateUse(ctx, contextTemplate, startReq)
	if owner, ok := session.(sessionConfigurationOwnerProvider); ok {
		if store, ok := c.sessionRunnerStore.(sessionConfigurationOwnerStore); ok {
			apiVersion, kind, name, uid := owner.ConfigurationOwnerReference()
			if err := store.SetConfigurationOwnerReference(ctx.Request().Context(), sessionID, sessionrunnercore.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: name, UID: uid}); err != nil {
				log.Printf("Failed to set configuration owner reference for session %s: %v", sessionID, err)
			}
		}
	}
	if sessionTTLDuration > 0 {
		if c.sessionTTLDeletions != nil {
			if err := c.sessionTTLDeletions.Schedule(ctx.Request().Context(), session.ID(), time.Now().UTC(), sessionTTLDuration); err != nil {
				if cleanupErr := c.sessionCreator.DeleteSessionByID(session.ID()); cleanupErr != nil {
					log.Printf("Failed to compensate session %s after TTL reservation failure: %v", session.ID(), cleanupErr)
				}
				return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to schedule session TTL deletion")
			}
		}
	}

	response := map[string]interface{}{"session_id": session.ID()}
	if contextTemplate != nil {
		response["workspace_id"] = contextTemplate.ID
		response["context_template_id"] = contextTemplate.ID
	}
	return ctx.JSON(http.StatusOK, response)
}

func (c *SessionController) authorizeSlackTrigger(ctx context.Context, claims executiontoken.ExecutionClaims, req entities.StartRequest) error {
	tags := req.Tags
	if tags["slack_channel"] == "" || tags["slack_thread_ts"] == "" || tags["slack_delivery_transport"] != "worker-rpc-v1" {
		return echo.NewHTTPError(http.StatusForbidden, "invalid Slack assignment")
	}
	var bot *entities.SlackBot
	var err error
	if strings.HasPrefix(claims.SlackBotID, slackHomeBotIDPrefix) {
		bot, err = resolveSlackHomeBotForRequest(ctx, c.settingsRepo, claims.SlackBotID, tags["slack_workspace_id"], tags["slack_member_id"])
	} else {
		if c.slackBotRepo == nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Slack trigger admission is unavailable")
		}
		bot, err = c.slackBotRepo.Get(ctx, claims.SlackBotID)
	}
	if err != nil || bot == nil {
		return echo.NewHTTPError(http.StatusForbidden, "unknown Slack assignment")
	}
	if !bot.ValidOwner() || bot.ID() != claims.SlackBotID || bot.Status() != entities.SlackBotStatusActive && !claims.SlackSimulation || bot.Revision() != claims.SlackBotRevision {
		return echo.ErrForbidden
	}
	if !strings.HasPrefix(bot.ID(), slackHomeBotIDPrefix) {
		if !slackbot.MatchesLaunch(bot, req, claims.SlackSimulation) {
			return echo.ErrForbidden
		}
		if bot.Revision() == "" || tags["slackbot_revision"] != bot.Revision() {
			return echo.ErrForbidden
		}
		manager, _ := c.scheduleManager.(*schedule.KubernetesManager)
		if !manager.ValidateSlackBotDispatch(ctx, bot, slackbot.SessionReferences(bot), claims.Teams) {
			return echo.ErrForbidden
		}
	}
	if claims.UserID != bot.UserID() || claims.Scope != bot.Scope() || claims.TeamID != bot.TeamID() {
		return echo.NewHTTPError(http.StatusForbidden, "Slack assignment ownership mismatch")
	}
	if !teamIDsSubset(claims.Teams, sessionuc.ResolveTeams(bot.Scope(), bot.TeamID(), bot.Teams())) {
		return echo.NewHTTPError(http.StatusForbidden, "Slack assignment teams are not authorized")
	}
	if !slackIdentityAllowed(ctx, c.settingsRepo, bot, tags["slack_workspace_id"], tags["slack_member_id"]) {
		return echo.NewHTTPError(http.StatusForbidden, "Slack member identity is not authorized")
	}
	return nil
}

func teamIDsSubset(requested, available []string) bool {
	allowed := make(map[string]struct{}, len(available))
	for _, teamID := range available {
		allowed[teamID] = struct{}{}
	}
	for _, teamID := range requested {
		if _, ok := allowed[teamID]; !ok {
			return false
		}
	}
	return true
}

func withTriggerCredentialPrincipal(ctx context.Context, claims executiontoken.ExecutionClaims, credentialSource string) context.Context {
	if claims.TriggeredUserID == "" || (credentialSource != "triggered_user" && credentialSource != "github_sender") {
		return ctx
	}
	principal, ok := authzscope.FromContext(ctx)
	if !ok {
		return ctx
	}
	for _, userID := range principal.DelegatedUserIDs {
		if userID == claims.TriggeredUserID {
			return ctx
		}
	}
	principal.DelegatedUserIDs = append(principal.DelegatedUserIDs, claims.TriggeredUserID)
	return authzscope.WithPrincipal(ctx, principal)
}

func (c *SessionController) previewReuseStartSession(ctx echo.Context, startReq entities.StartRequest, ownerUserID string) (string, bool, string, error) {
	if _, requested := startReq.Tags[sessionrunnercore.WorkloadIdentityTag]; requested {
		return "", false, "", nil
	}
	if len(startReq.ReuseMatchTags) == 0 || startReq.ReuseMessage == "" {
		return "", false, "", nil
	}
	if c.sessionRouteRepo != nil {
		var routes []*repositories.SessionRoute
		var err error
		if filtered, ok := c.sessionRouteRepo.(repositories.FilteredSessionRouteRepository); ok {
			routes, err = filtered.ListFiltered(ctx.Request().Context(), repositories.SessionRouteFilter{
				UserID: ownerUserID, Scope: string(startReq.Scope), TeamID: startReq.TeamID, Tags: startReq.ReuseMatchTags,
			})
		} else {
			routes, err = c.sessionRouteRepo.List(ctx.Request().Context(), ownerUserID)
		}
		if err != nil {
			return "", false, "", echo.NewHTTPError(http.StatusInternalServerError, "failed to list reusable sessions").SetInternal(err)
		}
		sort.SliceStable(routes, func(i, j int) bool { return routes[i].StartedAt.After(routes[j].StartedAt) })
		for _, route := range routes {
			if !sessionAllowed(ctx, entities.PermissionSessionStart, route.SessionID, route.UserID, route.Scope, route.TeamID) {
				continue
			}
			if route.WorkloadIdentityProfile != "" {
				continue
			}
			if route.Transport == repositories.SessionRouteTransportDirectRuntime && route.Scope == string(startReq.Scope) &&
				route.TeamID == startReq.TeamID && (startReq.Scope == entities.ScopeTeam || route.UserID == ownerUserID) &&
				tagsContain(route.Tags, startReq.ReuseMatchTags) && !terminalReuseStatus(route.Status) {
				return route.SessionID, true, route.Status, nil
			}
		}
	}
	for _, existing := range c.getSessionManager().ListSessions(entities.SessionFilter{Tags: startReq.ReuseMatchTags}) {
		status := strings.ToLower(existing.Status())
		if existing.Scope() == startReq.Scope && existing.TeamID() == startReq.TeamID &&
			(startReq.Scope == entities.ScopeTeam || existing.UserID() == ownerUserID) && !terminalReuseStatus(status) && status != "suspended" {
			return existing.ID(), true, existing.Status(), nil
		}
	}
	return "", false, "", nil
}

// reuseStartSession makes tag-based trigger reuse authoritative at /start.
// Direct-runtime prompts are appended to the durable reverse-RPC queue, so the
// request is not lost while a matching session is still connecting.
func (c *SessionController) reuseStartSession(ctx echo.Context, startReq entities.StartRequest, ownerUserID string) (string, bool, error) {
	if _, requested := startReq.Tags[sessionrunnercore.WorkloadIdentityTag]; requested {
		return "", false, nil
	}
	if len(startReq.ReuseMatchTags) == 0 || startReq.ReuseMessage == "" {
		return "", false, nil
	}
	// Direct runtimes are durable routes and are intentionally absent from the
	// API process's local SessionManager. Search the route repository first.
	if c.sessionRouteRepo != nil {
		var routes []*repositories.SessionRoute
		var err error
		routes, err = telemetry.LoggedOperation(ctx.Request().Context(), "controllers.SessionController.FindReusableRoutes", func(operationCtx context.Context) ([]*repositories.SessionRoute, error) {
			if filtered, ok := c.sessionRouteRepo.(repositories.FilteredSessionRouteRepository); ok {
				return filtered.ListFiltered(operationCtx, repositories.SessionRouteFilter{
					UserID: ownerUserID, Scope: string(startReq.Scope), TeamID: startReq.TeamID, Tags: startReq.ReuseMatchTags,
				})
			}
			return c.sessionRouteRepo.List(operationCtx, ownerUserID)
		}, telemetry.Int64("session.reuse_tag_count", int64(len(startReq.ReuseMatchTags))))
		if err != nil {
			return "", false, echo.NewHTTPError(http.StatusInternalServerError, "failed to list reusable sessions").SetInternal(err)
		}
		sort.SliceStable(routes, func(i, j int) bool { return routes[i].StartedAt.After(routes[j].StartedAt) })
		for _, route := range routes {
			if !sessionAllowed(ctx, entities.PermissionSessionStart, route.SessionID, route.UserID, route.Scope, route.TeamID) {
				continue
			}
			if route.WorkloadIdentityProfile != "" {
				continue
			}
			if route.Transport != repositories.SessionRouteTransportDirectRuntime ||
				route.Scope != string(startReq.Scope) || route.TeamID != startReq.TeamID ||
				(startReq.Scope != entities.ScopeTeam && route.UserID != ownerUserID) ||
				!tagsContain(route.Tags, startReq.ReuseMatchTags) || terminalReuseStatus(route.Status) {
				continue
			}
			enqueuer, ok := c.esmControlTunnel.(esmControlEnqueuer)
			if !ok {
				return "", false, echo.NewHTTPError(http.StatusServiceUnavailable, "session runtime queue is unavailable")
			}
			body, _ := json.Marshal(map[string]string{"content": startReq.ReuseMessage, "type": "user"})
			promptPath := "/internal/session-prompt"
			if startReq.StopBeforeReuse && strings.EqualFold(route.Status, "running") {
				promptPath = "/internal/session-interrupt-prompt"
			}
			req, reqErr := http.NewRequestWithContext(ctx.Request().Context(), http.MethodPost, "http://session.local"+promptPath, bytes.NewReader(body))
			if reqErr != nil {
				return "", false, echo.NewHTTPError(http.StatusInternalServerError, "failed to build reusable session message").SetInternal(reqErr)
			}
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			if strings.EqualFold(route.Status, "suspended") {
				resp, resumeErr := c.requestRemoteResume(ctx, route)
				if resumeErr != nil {
					return "", false, resumeErr
				}
				_ = resp.Body.Close()
				if resp.StatusCode < 200 || resp.StatusCode >= 300 {
					return "", false, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to resume reusable session")
				}
				// The Runner posts startup status before acknowledging resume.
				// Refresh the revision without following a replacement or a
				// route that no longer matches the original reuse decision.
				fresh, lookupErr := freshSessionRoute(ctx.Request().Context(), c.sessionRouteRepo, route.SessionID)
				if !sameSessionRoute(fresh, route, lookupErr) || fresh.Transport != route.Transport ||
					fresh.WorkloadIdentityProfile != "" || !tagsContain(fresh.Tags, startReq.ReuseMatchTags) ||
					!sessionAllowed(ctx, entities.PermissionSessionStart, fresh.SessionID, fresh.UserID, fresh.Scope, fresh.TeamID) {
					return "", false, echo.ErrConflict
				}
				switch fresh.Status {
				case entities.SessionStatusStarting, entities.SessionStatusResuming, entities.SessionStatusActive, entities.SessionStatusRunning:
					route = fresh
				default:
					return "", false, echo.ErrConflict
				}
			}
			commandID, err := telemetry.LoggedOperation(ctx.Request().Context(), "controllers.SessionController.EnqueueReusePrompt", func(operationCtx context.Context) (string, error) {
				return enqueuer.Enqueue(operationCtx, route.SessionID, route.SessionID, route.RemoteSessionID, req)
			}, telemetry.String("session.id", route.SessionID), telemetry.String("session.prompt_path", promptPath))
			if err != nil {
				return "", false, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to queue reusable session prompt").SetInternal(err)
			}
			// The prompt is now durable work for this session. Publish the busy
			// state immediately instead of leaving an idle `active` route visible
			// until the runtime polls the command and reports its next status.
			if err := c.recordRouteStatus(ctx.Request().Context(), route, entities.SessionStatusRunning); err != nil {
				return "", false, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to record reusable session status").SetInternal(err)
			}
			log.Printf("[SESSION_REUSE] Reused direct runtime %s command_id=%s for tags %v", route.SessionID, commandID, startReq.ReuseMatchTags)
			return route.SessionID, true, nil
		}
	}

	existingSessions, _ := telemetry.LoggedOperation(ctx.Request().Context(), "controllers.SessionController.FindReusableSessions", func(context.Context) ([]entities.Session, error) {
		return c.getSessionManager().ListSessions(entities.SessionFilter{Tags: startReq.ReuseMatchTags}), nil
	}, telemetry.Int64("session.reuse_tag_count", int64(len(startReq.ReuseMatchTags))))
	for _, existing := range existingSessions {
		if !sessionAllowed(ctx, entities.PermissionSessionStart, existing.ID(), existing.UserID(), string(existing.Scope()), existing.TeamID()) {
			continue
		}
		if existing.Scope() != startReq.Scope || existing.TeamID() != startReq.TeamID || (startReq.Scope != entities.ScopeTeam && existing.UserID() != ownerUserID) {
			continue
		}
		status := strings.ToLower(existing.Status())
		if terminalReuseStatus(status) || status == "suspended" {
			continue
		}
		if startReq.StopBeforeReuse && status == "running" {
			if err := telemetry.LoggedOperationErr(ctx.Request().Context(), "controllers.SessionController.StopReusableSession", func(operationCtx context.Context) error {
				return c.getSessionManager().StopAgent(operationCtx, existing.ID())
			}, telemetry.String("session.id", existing.ID())); err != nil {
				return "", false, echo.NewHTTPError(http.StatusInternalServerError, "failed to interrupt reusable session").SetInternal(err)
			}
		}
		if err := telemetry.LoggedOperationErr(ctx.Request().Context(), "controllers.SessionController.SendReuseMessage", func(operationCtx context.Context) error {
			return c.getSessionManager().SendMessage(operationCtx, existing.ID(), startReq.ReuseMessage)
		}, telemetry.String("session.id", existing.ID())); err != nil {
			return "", false, echo.NewHTTPError(http.StatusInternalServerError, "failed to route reusable session message").SetInternal(err)
		}
		return existing.ID(), true, nil
	}
	return "", false, nil
}

func tagsContain(tags, expected map[string]string) bool {
	for key, value := range expected {
		if tags[key] != value {
			return false
		}
	}
	return true
}

func terminalReuseStatus(status string) bool {
	switch strings.ToLower(status) {
	case "stopped", "failed", "terminated", "terminating":
		return true
	default:
		return false
	}
}

func shouldUseGitHubBroker(startReq entities.StartRequest, repository string) bool {
	if repository == "" {
		return false
	}
	if startReq.Params != nil && startReq.Params.GithubToken != "" {
		return false
	}
	switch startReq.Scope {
	case entities.ScopeUser:
		return true
	case entities.ScopeTeam:
		return startReq.Params == nil || startReq.Params.ConnectionID == ""
	default:
		return false
	}
}

func githubBrokerURL(ctx echo.Context, sessionID, baseURL string) (string, error) {
	endpoint := "/internal/sessions/" + url.PathEscape(sessionID) + "/github-credentials"
	if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
		base, err := url.Parse(baseURL)
		if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
			base.User != nil || strings.ContainsAny(baseURL, "?#") {
			return "", errors.New("github_broker_base_url must be an absolute HTTP(S) URL without userinfo, query, or fragment")
		}
		// The configured base is authoritative; do not append forwarded prefixes
		// from the browser-facing route when sessions use a different endpoint.
		return strings.TrimRight(base.String(), "/") + endpoint, nil
	}
	scheme := strings.TrimSpace(ctx.Request().Header.Get("X-Forwarded-Proto"))
	if scheme == "" {
		if ctx.Request().TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	host := strings.TrimSpace(ctx.Request().Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = ctx.Request().Host
	}
	if scheme != "http" && scheme != "https" {
		return "", errors.New("invalid GitHub broker scheme")
	}
	if host == "" || strings.ContainsAny(host, "\r\n/") {
		return "", errors.New("invalid GitHub broker host")
	}
	prefix := strings.TrimSuffix(strings.TrimSpace(ctx.Request().Header.Get("X-Forwarded-Prefix")), "/")
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") || strings.ContainsAny(prefix, "\r\n?#")) {
		return "", errors.New("invalid GitHub broker prefix")
	}
	return scheme + "://" + host + prefix + endpoint, nil
}

// Only the authenticated browser's linked connection may supply the personal
// fallback. Never reuse the incoming Authorization header as a GitHub token.
func populateLoginConnection(ctx echo.Context, startReq *entities.StartRequest) error {
	if startReq.Scope == entities.ScopeTeam {
		return nil
	}
	if startReq.Params == nil {
		startReq.Params = &entities.SessionParams{}
	}
	params := startReq.Params
	credential, _ := auth.GetCredentialContext(ctx)
	if params.GithubToken != "" || !credential.GitHubLoginConnection() || credential.ResolveGitHubToken == nil || (params.ConnectionID != "" && params.ConnectionID != credential.ConnectionID) {
		return nil
	}
	token, err := credential.ResolveGitHubToken(ctx.Request().Context())
	if err != nil || token == "" {
		return echo.NewHTTPError(http.StatusUnauthorized, "GitHub connection requires reauthentication")
	}
	params.GithubToken = token
	params.ConnectionID = credential.ConnectionID
	return nil
}

func (c *SessionController) logSessionTokenRouting(sessionID, source, connectionID, token string) {
	if !c.sessionTokenDebug {
		return
	}
	fingerprint := "none"
	if token != "" {
		sum := sha256.Sum256([]byte(token))
		fingerprint = fmt.Sprintf("%x", sum[:6])
	}
	log.Printf("[SESSION_TOKEN_DEBUG] session_id=%s source=%s connection_id=%q token_fingerprint=%s token_present=%t", sessionID, source, connectionID, fingerprint, token != "")
}

func (c *SessionController) applyGitHubConnectionURLs(ctx context.Context, startReq *entities.StartRequest, connectionID string) error {
	if c.githubTokenResolver == nil {
		return echo.ErrServiceUnavailable
	}
	var token string
	if startReq.Params != nil {
		token = startReq.Params.GithubToken
	}
	baseURL, apiURL, token, err := c.githubTokenResolver.ResolveSessionConnection(ctx, connectionID, token)
	if err != nil {
		return err
	}
	parsedBaseURL, err := url.Parse(baseURL)
	if err != nil || parsedBaseURL.Host == "" {
		return fmt.Errorf("selected GitHub connection has an invalid base URL")
	}
	if startReq.Environment == nil {
		startReq.Environment = make(map[string]string)
	}
	if startReq.Params != nil {
		startReq.Params.GithubToken = token
	}
	// These are part of the selected credential's routing context. Overwrite
	// request-provided values so a token is never sent to a different GitHub host.
	startReq.Environment["GITHUB_URL"] = baseURL
	startReq.Environment["GITHUB_API"] = apiURL
	// GH_HOST may already be present in deployment or team settings. Set it even
	// for github.com so gh cannot keep using a deployment-wide Enterprise host.
	startReq.Environment["GH_HOST"] = parsedBaseURL.Host
	return nil
}

func repositoryOwner(repoFullName string) string {
	parts := strings.SplitN(strings.TrimSpace(repoFullName), "/", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(parts[0]))
}

func sessionRepository(startReq entities.StartRequest) string {
	if startReq.Params != nil && strings.TrimSpace(startReq.Params.RepoFullName) != "" {
		return startReq.Params.RepoFullName
	}
	return startReq.Tags["repository"]
}

func containsAllocatorSelector(tags map[string]string) bool {
	for key := range tags {
		if strings.HasPrefix(key, "allocator.") {
			return true
		}
	}
	return false
}

func removeImplicitAllocatorCapabilities(params *entities.SessionParams, explicitSandbox, explicitDocker bool) {
	if params == nil {
		return
	}
	if !explicitSandbox {
		params.Sandbox = nil
	}
	if !explicitDocker {
		params.Docker = nil
	}
}

// resolveSessionModelOptions returns the ACP model switching candidates exposed
// for a session: the value snapshotted in the session's run request, falling
// back to the session profile it was created from.
func (c *SessionController) resolveSessionModelOptions(ctx context.Context, session entities.Session, cache map[string][]string) []string {
	if provider, ok := session.(sessionModelOptionsProvider); ok {
		if options := provider.ModelOptions(); len(options) > 0 {
			return options
		}
	}
	return c.sessionModelOptionsFromTags(ctx, session.Tags(), cache)
}

// sessionModelOptionsFromTags resolves model switching candidates from the
// session profile referenced by a session's tags. Sessions handled by an
// external session manager no longer carry the original run request, so the
// profile is the durable source of truth for the candidates.
func (c *SessionController) sessionModelOptionsFromTags(ctx context.Context, tags map[string]string, cache map[string][]string) []string {
	if c.sessionProfileRepo == nil {
		return nil
	}
	profileID := strings.TrimSpace(tags["session_profile_id"])
	if profileID == "" {
		return nil
	}
	if cached, ok := cache[profileID]; ok {
		return cached
	}
	var options []string
	profile, err := c.sessionProfileRepo.Get(ctx, profileID)
	if err != nil {
		log.Printf("[SESSION] Warning: could not resolve model options from session profile %q: %v", profileID, err)
	} else if profile != nil {
		cfg := profile.Config()
		if params := cfg.Params(); params != nil {
			options = append([]string(nil), params.ModelOptions...)
		}
	}
	if cache != nil {
		cache[profileID] = options
	}
	return options
}

// SearchSessions handles GET /search requests to list and filter active sessions
func (c *SessionController) SearchSessions(ctx echo.Context) error {
	request := ctx.Request()
	return telemetry.OperationErr(request.Context(), "controllers.SessionController.SearchSessions", func(requestCtx context.Context) error {
		ctx.SetRequest(request.WithContext(requestCtx))
		return c.searchSessions(ctx)
	},
		telemetry.String("search.scope", ctx.QueryParam("scope")),
		telemetry.String("search.status", ctx.QueryParam("status")),
		telemetry.Bool("search.team_filter", ctx.QueryParam("team_id") != ""),
	)
}

func (c *SessionController) searchSessions(ctx echo.Context) error {
	c.setCORSHeaders(ctx)
	if !sessionCollection(ctx, entities.PermissionSessionList) {
		return echo.ErrForbidden
	}

	// Get authorization context from middleware (guaranteed to be non-nil by AuthMiddleware)
	authzCtx := auth.GetAuthorizationContext(ctx)
	status := ctx.QueryParam("status")
	scopeFilter := ctx.QueryParam("scope")
	teamIDFilter := ctx.QueryParam("team_id")

	userID := authzCtx.PersonalScope.UserID
	userTeamIDs := authzCtx.TeamScope.Teams

	// Service accounts cannot use user scope.
	// Automatically route to the service account's team scope when scope is not explicitly "team".
	{
		resolvedScope, resolvedTeamID := authzCtx.ResolveScope(scopeFilter, teamIDFilter)
		if resolvedScope != scopeFilter || resolvedTeamID != teamIDFilter {
			log.Printf("[SESSION_DEBUG] Service account %s search: routing scope %q → %q (team %q)", userID, scopeFilter, resolvedScope, resolvedTeamID)
		}
		scopeFilter = resolvedScope
		teamIDFilter = resolvedTeamID
	}

	tagFilters := make(map[string]string)
	for paramName, paramValues := range ctx.QueryParams() {
		if strings.HasPrefix(paramName, "tag.") && len(paramValues) > 0 {
			tagKey := strings.TrimPrefix(paramName, "tag.")
			tagFilters[tagKey] = paramValues[0]
		}
	}
	telemetry.SetAttributes(ctx.Request().Context(), telemetry.Int64("search.tag_filter_count", int64(len(tagFilters))))

	// Build filter
	filter := entities.SessionFilter{
		Status:  status,
		Tags:    tagFilters,
		Scope:   entities.ResourceScope(scopeFilter),
		TeamID:  teamIDFilter,
		TeamIDs: userTeamIDs,
	}

	// For non-team scope, always filter by user ID - even admins should not see
	// other users' personal sessions. Admin privileges apply to team-scoped resources only.
	if scopeFilter != "team" && teamIDFilter == "" {
		filter.UserID = userID
	}

	// Local sessions and durable routes are independent inventories. Fetch them
	// together so a slow Kubernetes fallback does not add to route-store latency.
	var sessions []entities.Session
	var routes []*repositories.SessionRoute
	var routeErr error
	group, groupCtx := errgroup.WithContext(ctx.Request().Context())
	group.Go(func() error {
		sessions, _ = telemetry.Operation(groupCtx, "controllers.SessionController.SearchSessions.ListLocalSessions", func(context.Context) ([]entities.Session, error) {
			return c.getSessionManager().ListSessions(filter), nil
		})
		return nil
	})
	if c.sessionRouteRepo != nil {
		group.Go(func() error {
			routes, routeErr = telemetry.Operation(groupCtx, "controllers.SessionController.SearchSessions.ListRoutes", func(routeCtx context.Context) ([]*repositories.SessionRoute, error) {
				if scopeFilter == string(entities.ScopeTeam) {
					if filtered, ok := c.sessionRouteRepo.(repositories.FilteredSessionRouteRepository); ok {
						routeFilter := repositories.SessionRouteFilter{Scope: string(entities.ScopeTeam), TeamID: teamIDFilter}
						if teamIDFilter == "" && !authzCtx.TeamScope.IsAdmin {
							routeFilter.TeamIDs = userTeamIDs
						}
						return filtered.ListFiltered(routeCtx, routeFilter)
					}
					return c.sessionRouteRepo.List(routeCtx, "")
				}
				if filtered, ok := c.sessionRouteRepo.(repositories.FilteredSessionRouteRepository); ok {
					return filtered.ListFiltered(routeCtx, repositories.SessionRouteFilter{UserID: userID, Scope: string(entities.ScopeUser)})
				}
				return c.sessionRouteRepo.List(routeCtx, userID)
			})
			return nil
		})
	}
	_ = group.Wait()
	telemetry.SetAttributes(ctx.Request().Context(), telemetry.Int64("search.local_session_count", int64(len(sessions))))

	// Filter by user authorization using authorization context
	matchingSessions, _ := telemetry.Operation(ctx.Request().Context(), "controllers.SessionController.SearchSessions.FilterLocalSessions", func(context.Context) ([]entities.Session, error) {
		matching := make([]entities.Session, 0)
		for _, session := range sessions {
			// Scope isolation
			sessionScope := session.Scope()
			if scopeFilter == string(entities.ScopeTeam) {
				if sessionScope != entities.ScopeTeam {
					continue
				}
				if teamIDFilter != "" && session.TeamID() != teamIDFilter {
					continue
				}
			} else if sessionScope == entities.ScopeTeam {
				continue
			}

			// Check authorization using pre-resolved context. Admin bypasses are
			// handled within CanAccessResource for team-scoped resources only.
			if sessionAllowed(ctx, entities.PermissionSessionList, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
				matching = append(matching, session)
			}
		}
		return matching, nil
	})

	// Exclude hidden sessions by default (unless caller explicitly requests them via tag.hidden=true)
	_, hiddenExplicitlyRequested := tagFilters["hidden"]
	if !hiddenExplicitlyRequested {
		matchingSessions = filterHiddenSessions(matchingSessions)
	}
	telemetry.SetAttributes(ctx.Request().Context(), telemetry.Int64("search.matching_local_session_count", int64(len(matchingSessions))))

	// Load ESM routes before building the response so the allocated session IDs
	// can be removed from the local list. Only the parent proxy's SessionID is
	// public; RemoteSessionID is an implementation detail used for routing.
	allocatedSessions := make(map[string]entities.Session)
	if c.sessionRouteRepo != nil {
		if routeErr != nil {
			log.Printf("[SEARCH] Failed to list session routes: %v", routeErr)
			routes = nil
		} else {
			telemetry.SetAttributes(ctx.Request().Context(), telemetry.Int64("search.route_count", int64(len(routes))))
			telemetry.OperationVoid(ctx.Request().Context(), "controllers.SessionController.SearchSessions.ReconcileRoutes", func(reconcileCtx context.Context) {
				matchingSessions = excludeTemplatedSessions(matchingSessions, routes)
				removed := make([]bool, len(routes))
				reconcileGroup, reconcileCtx := errgroup.WithContext(reconcileCtx)
				reconcileGroup.SetLimit(8)
				for i, route := range routes {
					if route.Status == "templated" || route.DeletionRequestID == "" {
						continue
					}
					i, route := i, route
					reconcileGroup.Go(func() error {
						removed[i] = c.reconcileQueuedDeletion(reconcileCtx, route)
						return nil
					})
				}
				_ = reconcileGroup.Wait()
				activeRoutes := routes[:0]
				for i, route := range routes {
					// A templated session is retained as a tombstone so direct access can
					// explain where it went, but it is no longer a usable session and must
					// not appear in session listings.
					if route.Status == "templated" {
						continue
					}
					if removed[i] {
						continue
					}
					activeRoutes = append(activeRoutes, route)
				}
				routes = activeRoutes
				allocatedSessions = indexAllocatedSessions(matchingSessions, routes)
				matchingSessions = excludeAllocatedSessions(matchingSessions, routes)
			})
		}
	}

	filteredSessions := make([]map[string]interface{}, 0, len(matchingSessions))
	// Profiles are shared by many sessions, so resolve each one at most once per
	// request while building the response.
	modelOptionsCache := c.preloadSessionModelOptions(ctx.Request().Context(), matchingSessions, routes)
	// Track session IDs already present to avoid duplicates from route-based sessions
	localSessionIDs := make(map[string]struct{}, len(matchingSessions))
	telemetry.OperationVoid(ctx.Request().Context(), "controllers.SessionController.SearchSessions.BuildLocalResponse", func(buildCtx context.Context) {
		// Sort by start time (newest first)
		sort.Slice(matchingSessions, func(i, j int) bool {
			return matchingSessions[i].StartedAt().After(matchingSessions[j].StartedAt())
		})
		for _, session := range matchingSessions {
			localSessionIDs[session.ID()] = struct{}{}

			// Use session.Description() which returns the in-memory cached initial message.
			// This avoids reading from Kubernetes Secret (which is created asynchronously
			// after provisioning completes and would return empty for newly created sessions).
			// After a proxy restart, Description() is populated from the Secret during session
			// restoration in restoreSessionFromService.
			initialMessage := session.Description()

			annotations := getSessionAnnotations(session)
			description := initialMessage
			if annotations.Description != "" {
				description = annotations.Description
			}
			sessionData := map[string]interface{}{
				"session_id":      session.ID(),
				"user_id":         session.UserID(),
				"scope":           session.Scope(),
				"team_id":         session.TeamID(),
				"status":          session.Status(),
				"started_at":      session.StartedAt(),
				"updated_at":      session.UpdatedAt(),
				"last_message_at": session.LastMessageAt(),
				"addr":            session.Addr(),
				"tags":            session.Tags(),
				"annotations":     annotations,
				"metadata": map[string]interface{}{
					"description": description,
				},
			}
			if provider, ok := session.(sessionStatusMessageProvider); ok && provider.StatusMessage() != "" {
				sessionData["error_message"] = provider.StatusMessage()
			}
			if provider, ok := session.(sessionErrorCodeProvider); ok && provider.ErrorCode() != "" {
				sessionData["error_code"] = provider.ErrorCode()
			}
			if provider, ok := session.(sessionSandboxPolicyProvider); ok {
				if policyID := provider.SandboxPolicyID(); policyID != "" {
					sessionData["sandbox_policy_id"] = policyID
				}
			} else if ks, ok := session.(*services.KubernetesSession); ok {
				if req := ks.Request(); req != nil && req.Sandbox != nil {
					sessionData["sandbox_policy_id"] = req.Sandbox.PolicyID
				}
			}
			if modelOptions := c.resolveSessionModelOptions(buildCtx, session, modelOptionsCache); len(modelOptions) > 0 {
				sessionData["model_options"] = modelOptions
			}
			filteredSessions = append(filteredSessions, sessionData)
		}
	})

	// Include ESM-created sessions from session routes
	telemetry.OperationVoid(ctx.Request().Context(), "controllers.SessionController.SearchSessions.BuildRouteResponse", func(buildCtx context.Context) {
		for _, route := range routes {
			// Skip sessions already present in the local session manager
			if _, exists := localSessionIDs[route.SessionID]; exists {
				continue
			}
			// Apply scope filter
			if scopeFilter == string(entities.ScopeTeam) && route.Scope != string(entities.ScopeTeam) {
				continue
			}
			if scopeFilter != string(entities.ScopeTeam) && route.Scope == string(entities.ScopeTeam) {
				continue
			}
			if teamIDFilter != "" && route.TeamID != teamIDFilter {
				continue
			}
			if !sessionAllowed(ctx, entities.PermissionSessionList, route.SessionID, route.UserID, route.Scope, route.TeamID) {
				continue
			}
			tags := route.Tags
			if tags == nil {
				tags = map[string]string{}
			}
			// Apply tag filters
			match := true
			for k, v := range tagFilters {
				if tags[k] != v {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			status := routedSessionStatus(route, allocatedSessions)
			description := route.InitialMessage
			if route.Annotations.Description != "" {
				description = route.Annotations.Description
			}
			sessionData := map[string]interface{}{
				"session_id":           route.SessionID,
				"allocated_session_id": route.RemoteSessionID,
				"user_id":              route.UserID,
				"scope":                route.Scope,
				"team_id":              route.TeamID,
				"status":               status,
				"started_at":           route.StartedAt,
				"updated_at":           route.StartedAt,
				"last_message_at":      route.StartedAt,
				"addr":                 "",
				"tags":                 tags,
				"annotations":          route.Annotations,
				"metadata": map[string]interface{}{
					"description": description,
				},
			}
			if initialPoolRoute(route) {
				deadline := route.StartedAt.Add(sessionrunnercore.InitialClaimWait)
				switch status {
				case "creating":
					sessionData["claim_deadline"] = deadline
					sessionData["error_message"] = "選択されたマネージャーのランナーによる取得を待っています。待機期限 " + deadline.UTC().Format(time.RFC3339) + "。取り消して新しいセッションを作成できます。"
					if !time.Now().Before(deadline) {
						sessionData["error_message"] = "ランナーの取得待機期限を過ぎました。作成中のままの場合は取り消しを確認してから、新しいセッションを作成して再試行してください。"
					}
				case "timeout":
					sessionData["error_message"] = "期限内にランナーがセッションを取得しませんでした。新しいセッションを作成して再試行してください。"
				}
			}
			if route.Sandbox != nil && route.Sandbox.PolicyID != "" {
				sessionData["sandbox_policy_id"] = route.Sandbox.PolicyID
			}
			if route.ResumeFailure != "" && status == "error" {
				sessionData["error_message"] = resumeFailureMessage(route)
			}
			// External session managers keep the run request on their side, so the
			// candidates are recovered from the session profile referenced by the route.
			if modelOptions := c.sessionModelOptionsFromTags(buildCtx, tags, modelOptionsCache); len(modelOptions) > 0 {
				sessionData["model_options"] = modelOptions
			}
			filteredSessions = append(filteredSessions, sessionData)
		}
	})
	telemetry.SetAttributes(ctx.Request().Context(), telemetry.Int64("search.result_count", int64(len(filteredSessions))))

	return telemetry.OperationErr(ctx.Request().Context(), "controllers.SessionController.SearchSessions.WriteResponse", func(context.Context) error {
		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"sessions": filteredSessions,
		})
	})
}

func (c *SessionController) preloadSessionModelOptions(ctx context.Context, sessions []entities.Session, routes []*repositories.SessionRoute) map[string][]string {
	cache := make(map[string][]string)
	if c.sessionProfileRepo == nil {
		return cache
	}
	profileIDs := make(map[string]struct{})
	addTags := func(tags map[string]string) {
		if profileID := strings.TrimSpace(tags["session_profile_id"]); profileID != "" {
			profileIDs[profileID] = struct{}{}
		}
	}
	for _, session := range sessions {
		if provider, ok := session.(sessionModelOptionsProvider); ok && len(provider.ModelOptions()) > 0 {
			continue
		}
		addTags(session.Tags())
	}
	for _, route := range routes {
		if route != nil {
			addTags(route.Tags)
		}
	}

	var mu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for profileID := range profileIDs {
		profileID := profileID
		group.Go(func() error {
			var options []string
			profile, err := c.sessionProfileRepo.Get(groupCtx, profileID)
			if err != nil {
				log.Printf("[SESSION] Warning: could not preload model options from session profile %q: %v", profileID, err)
			} else if profile != nil {
				cfg := profile.Config()
				if params := cfg.Params(); params != nil {
					options = append([]string(nil), params.ModelOptions...)
				}
			}
			mu.Lock()
			cache[profileID] = options
			mu.Unlock()
			return nil
		})
	}
	_ = group.Wait()
	return cache
}

func routedSessionStatus(route *repositories.SessionRoute, allocatedSessions map[string]entities.Session) string {
	if route.Transport == repositories.SessionRouteTransportDirectRuntime && route.Status != "" {
		return route.Status
	}
	if route.RemoteSessionID == "" {
		return "creating"
	}
	if allocatedSession := allocatedSessions[route.RemoteSessionID]; allocatedSession != nil {
		return allocatedSession.Status()
	}
	if route.Status != "" {
		return route.Status
	}
	return "starting"
}

// RecordRemoteSessionStatus persists a status pushed by a direct runtime and
// immediately fans it out to the proxy-wide SSE subscribers.
func (c *SessionController) RecordRemoteSessionStatus(ctx context.Context, route *repositories.SessionRoute, runtimeStatus string) error {
	for attempt := 0; ; attempt++ {
		if route != nil {
			if route.Status == "resuming" || route.ResumeFailure != "" {
				switch runtimeStatus {
				case "active", "running", "stable":
				default:
					return nil
				}
			}
			switch route.Status {
			case "suspended", "templated", "terminating", "delete_failed", "terminated":
				return nil
			}
		}
		err := c.recordRouteStatus(ctx, route, runtimeStatus)
		if err == nil || !apierrors.IsConflict(err) || attempt > 0 || route == nil || c.sessionRouteRepo == nil {
			return err
		}
		// Runtime status and lifecycle/reconciliation writes can race on the
		// route Secret. Re-read after the repository invalidates its stale
		// snapshot, then retry only this observational status update. Lifecycle
		// writes keep their existing fail-on-conflict behavior.
		fresh, getErr := c.sessionRouteRepo.Get(ctx, route.SessionID)
		if getErr != nil {
			return getErr
		}
		if fresh == nil {
			// The session was deleted while its runtime was reporting status.
			return nil
		}
		if !sameSessionRoute(fresh, route, nil) {
			return nil
		}
		route = fresh
	}
}

func (c *SessionController) recordRouteStatus(ctx context.Context, route *repositories.SessionRoute, runtimeStatus string) error {
	if route == nil || runtimeStatus == "" {
		return nil
	}
	if route.DeletionRequestID != "" {
		// A late status push from a terminating Pod must not resurrect the route.
		return nil
	}
	status, valid := entities.NormalizeSessionStatus(runtimeStatus)
	if !valid {
		return fmt.Errorf("invalid session status %q", runtimeStatus)
	}
	previous := route.Status
	// StatusUpdatedAt is the completion timestamp used by session TTL cleanup.
	// Repeated /status reads and runtime retries must not move that deadline.
	if previous == status && !route.StatusUpdatedAt.IsZero() {
		return nil
	}
	if status == "resuming" && previous == "suspended" {
		route.LastSuspendedAt = route.StatusUpdatedAt
	}
	if status == "suspended" || status == "active" || status == "running" {
		route.ResumeFailure = ""
		if status != "suspended" {
			route.ResumeRetried = false
			route.LastSavedAt = time.Time{}
		}
	}
	route.Status, route.StatusUpdatedAt = status, time.Now()
	if err := c.sessionRouteRepo.Save(ctx, route); err != nil {
		return err
	}
	if previous != status {
		event := repositories.SessionStatusEvent{SessionID: route.SessionID, Status: status, Timestamp: route.StatusUpdatedAt}
		c.recordSessionStatusUsage(ctx, event)
		c.publishRemoteStatusEvent(event)
	}
	return nil
}

func (c *SessionController) recordSessionStatusUsage(ctx context.Context, event repositories.SessionStatusEvent) {
	if c.sessionStatusRecorder == nil {
		return
	}
	if err := c.sessionStatusRecorder.RecordStatus(ctx, event); err != nil {
		log.Printf("[SESSION_COUNT_EVENTS] Failed to record status for %s: %v", event.SessionID, err)
	}
}

func (c *SessionController) resolveSessionUsageDimensions(ctx context.Context, sessionID, deletePath string) *repositories.SessionUsageDimensions {
	if c.sessionStatusRecorder == nil {
		return nil
	}
	dimensions, err := c.sessionStatusRecorder.ResolveDimensions(ctx, sessionID)
	if err != nil {
		log.Printf("[SESSION_COUNT_EVENTS] session_usage_dimensions_resolve_failed session=%s delete_path=%s: %v", sessionID, deletePath, err)
		return nil
	}
	return &dimensions
}

func (c *SessionController) recordSessionTerminated(ctx context.Context, dimensions *repositories.SessionUsageDimensions, deletePath string, timestamp time.Time) {
	if c.sessionStatusRecorder == nil || dimensions == nil {
		return
	}
	if !dimensions.LastStatusAt.IsZero() && !timestamp.After(dimensions.LastStatusAt) {
		timestamp = dimensions.LastStatusAt.Add(time.Nanosecond)
	}
	event := repositories.SessionStatusEvent{SessionID: dimensions.SessionID, Status: "terminated", Timestamp: timestamp}
	if err := c.sessionStatusRecorder.RecordResolvedStatus(ctx, *dimensions, event); err != nil {
		log.Printf("[SESSION_COUNT_EVENTS] session_usage_terminal_event_failed session=%s delete_path=%s: %v", dimensions.SessionID, deletePath, err)
		return
	}
	log.Printf("[SESSION_COUNT_EVENTS] session_usage_terminal_event_recorded session=%s pool=%s scope=%s delete_path=%s", dimensions.SessionID, dimensions.Pool, dimensions.Scope, deletePath)
}

func (c *SessionController) rememberRemoteSessionStatus(ctx context.Context, route *repositories.SessionRoute, resp *http.Response) {
	if c.sessionRouteRepo == nil || resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	var payload struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Status == "" {
		return
	}
	if err := c.RecordRemoteSessionStatus(ctx, route, payload.Status); err != nil {
		log.Printf("[ROUTE] Failed to persist status for %s: %v", route.SessionID, err)
	}
}

func (c *SessionController) subscribeRemoteStatusEvents() (<-chan repositories.SessionStatusEvent, func()) {
	c.statusSubscribersMu.Lock()
	c.nextStatusSubscriberID++
	id := c.nextStatusSubscriberID
	ch := make(chan repositories.SessionStatusEvent, 32)
	c.statusSubscribers[id] = ch
	c.statusSubscribersMu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			c.statusSubscribersMu.Lock()
			delete(c.statusSubscribers, id)
			c.statusSubscribersMu.Unlock()
		})
	}
}

func (c *SessionController) publishRemoteStatusEvent(evt repositories.SessionStatusEvent) {
	c.deliverRemoteStatusEventLocal(evt)
	c.enqueueRouteStatusEvent(evt)
}

func (c *SessionController) deliverRemoteStatusEventLocal(evt repositories.SessionStatusEvent) {
	if evt.SessionID == "" || evt.Timestamp.IsZero() {
		return
	}
	c.statusSubscribersMu.Lock()
	defer c.statusSubscribersMu.Unlock()
	if latest, ok := c.statusSubscriberLatest[evt.SessionID]; ok &&
		(!evt.Timestamp.After(latest.Timestamp) || latest.Status == "terminated") {
		return
	}
	c.statusSubscriberLatest[evt.SessionID] = evt
	for _, ch := range c.statusSubscribers {
		select {
		case ch <- evt:
		default:
		}
	}
}

func indexAllocatedSessions(sessions []entities.Session, routes []*repositories.SessionRoute) map[string]entities.Session {
	allocatedIDs := make(map[string]struct{}, len(routes))
	for _, route := range routes {
		if route.RemoteSessionID != "" && route.RemoteSessionID != route.SessionID {
			allocatedIDs[route.RemoteSessionID] = struct{}{}
		}
	}

	allocatedSessions := make(map[string]entities.Session, len(allocatedIDs))
	for _, session := range sessions {
		if _, allocated := allocatedIDs[session.ID()]; allocated {
			allocatedSessions[session.ID()] = session
		}
	}
	return allocatedSessions
}

func excludeAllocatedSessions(sessions []entities.Session, routes []*repositories.SessionRoute) []entities.Session {
	allocatedIDs := make(map[string]struct{}, len(routes))
	for _, route := range routes {
		if route.RemoteSessionID != "" && route.RemoteSessionID != route.SessionID {
			allocatedIDs[route.RemoteSessionID] = struct{}{}
		}
	}

	filtered := make([]entities.Session, 0, len(sessions))
	for _, session := range sessions {
		if _, allocated := allocatedIDs[session.ID()]; !allocated {
			filtered = append(filtered, session)
		}
	}
	return filtered
}

func excludeTemplatedSessions(sessions []entities.Session, routes []*repositories.SessionRoute) []entities.Session {
	templatedIDs := make(map[string]struct{})
	for _, route := range routes {
		if route.Status != "templated" {
			continue
		}
		templatedIDs[route.SessionID] = struct{}{}
		if route.RemoteSessionID != "" {
			templatedIDs[route.RemoteSessionID] = struct{}{}
		}
	}
	if len(templatedIDs) == 0 {
		return sessions
	}

	filtered := make([]entities.Session, 0, len(sessions))
	for _, session := range sessions {
		if _, templated := templatedIDs[session.ID()]; !templated {
			filtered = append(filtered, session)
		}
	}
	return filtered
}

func getSessionAnnotations(session entities.Session) entities.SessionAnnotations {
	if annotated, ok := session.(sessionAnnotationsProvider); ok {
		return annotated.Annotations()
	}
	return entities.SessionAnnotations{}
}

// UpdateSessionAnnotations handles PATCH /sessions/:sessionId/annotations.
func (c *SessionController) UpdateSessionAnnotations(ctx echo.Context) error {
	c.setCORSHeaders(ctx)

	sessionID := ctx.Param("sessionId")
	if sessionID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Session ID is required")
	}

	session := c.getSessionManager().GetSession(sessionID)
	if session == nil {
		return c.updateRoutedSessionAnnotations(ctx, sessionID)
	}

	if !sessionAllowed(ctx, entities.PermissionSessionAnnotate, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to update this session")
	}

	var req entities.UpdateSessionAnnotationsRequest
	if err := ctx.Bind(&req); err != nil || req.ACPArchived != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	updater, ok := c.getSessionManager().(sessionAnnotationUpdater)
	if !ok {
		return echo.NewHTTPError(http.StatusInternalServerError, "Session annotations are not supported")
	}

	annotations, err := updater.UpdateSessionAnnotations(ctx.Request().Context(), sessionID, req)
	if err != nil {
		log.Printf("Failed to update session annotations for %s: %v", sessionID, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to update session annotations")
	}

	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"session_id":  sessionID,
		"annotations": annotations,
		"metadata": map[string]interface{}{
			"description": annotations.Description,
		},
	})
}

func (c *SessionController) updateRoutedSessionAnnotations(ctx echo.Context, sessionID string) error {
	if c.sessionRouteRepo == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}
	route, err := c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to resolve session route").SetInternal(err)
	}
	if route == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}

	if !sessionAllowed(ctx, entities.PermissionSessionAnnotate, route.SessionID, route.UserID, route.Scope, route.TeamID) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to update this session")
	}

	var req entities.UpdateSessionAnnotationsRequest
	if err := ctx.Bind(&req); err != nil || req.ACPArchived != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}
	if req.PRURL != nil {
		route.Annotations.PRURL = *req.PRURL
	}
	if req.IssueURL != nil {
		route.Annotations.IssueURL = *req.IssueURL
	}
	if req.Description != nil {
		route.Annotations.Description = *req.Description
	}
	if req.RunningTask != nil {
		route.Annotations.RunningTask = *req.RunningTask
	}
	if err := c.sessionRouteRepo.Save(ctx.Request().Context(), route); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to update session annotations").SetInternal(err)
	}

	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"session_id":  sessionID,
		"annotations": route.Annotations,
		"metadata": map[string]interface{}{
			"description": route.Annotations.Description,
		},
	})
}

// DeleteSession handles DELETE /sessions/:sessionId requests to terminate a session
func (c *SessionController) DeleteSession(ctx echo.Context) error {
	if err := c.checkRestartHold(ctx); err != nil {
		return err
	}
	c.setCORSHeaders(ctx)

	sessionID := ctx.Param("sessionId")
	clientIP := ctx.RealIP()

	log.Printf("Request: DELETE /sessions/%s from %s", sessionID, clientIP)

	if sessionID == "" {
		log.Printf("Delete session failed: missing session ID from %s", clientIP)
		return echo.NewHTTPError(http.StatusBadRequest, "Session ID is required")
	}

	session := c.getSessionManager().GetSession(sessionID)
	if ctx.QueryParam("finalize_failed") == "true" {
		if session != nil || c.sessionRouteRepo == nil {
			return echo.NewHTTPError(http.StatusConflict, "No failed session route")
		}
		reqCtx := ctx.Request().Context()
		route, err := freshSessionRoute(reqCtx, c.sessionRouteRepo, sessionID)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to look up session route").SetInternal(err)
		}
		if route == nil {
			return ctx.NoContent(http.StatusNoContent)
		}
		if !sessionAllowed(ctx, entities.PermissionSessionTerminate, route.SessionID, route.UserID, route.Scope, route.TeamID) {
			return echo.ErrForbidden
		}
		if route.Status != "delete_failed" || route.DeletionRequestID != "" {
			return echo.NewHTTPError(http.StatusConflict, "Only failed deletions can be finalized")
		}
		const path = "force_delete_failed"
		if err := c.finalizeRouteLocally(reqCtx, route, c.resolveSessionUsageDimensions(reqCtx, sessionID, path), path); err != nil {
			return echo.NewHTTPError(http.StatusConflict, "Failed to finalize session route").SetInternal(err)
		}
		return ctx.NoContent(http.StatusNoContent)
	}
	uncreatedAllocation := false
	if session == nil {
		// Check if it's a remote session
		if c.sessionRouteRepo != nil {
			route, err := freshSessionRoute(ctx.Request().Context(), c.sessionRouteRepo, sessionID)
			if err != nil {
				log.Printf("Delete session: failed to look up route for %s: %v", sessionID, err)
			} else if route != nil {
				if route.Status == "templated" {

					if !sessionAllowed(ctx, entities.PermissionSessionTerminate, route.SessionID, route.UserID, route.Scope, route.TeamID) {
						return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
					}
					return c.workspaceTombstone(ctx, route.ContextTemplateID)
				}
				if route.ManagerID == "" && route.RemoteSessionID != "" {
					return c.deleteLocalSessionAlias(ctx, route)
				}
				return c.deleteRemoteSession(ctx, route)
			}
		}
		session = findUncreatedSessionAllocation(c.getSessionManager().ListSessions(entities.SessionFilter{}), sessionID)
		if session == nil {
			// DELETE is idempotent. The UI may still hold a stale search result after
			// an orphaned route or allocation has already been cleaned up. Treating
			// that state as success lets the client remove the stale entry without
			// exposing whether an unknown session ID ever existed.
			log.Printf("Delete session: session %s is already absent (requested by %s)", sessionID, clientIP)
			return ctx.JSON(http.StatusOK, map[string]interface{}{
				"message":    "Session already absent",
				"session_id": sessionID,
				"status":     "terminated",
			})
		}
		uncreatedAllocation = true
	}

	// Check authorization using pre-resolved authorization context (guaranteed to be non-nil by AuthMiddleware)

	if !workerDeleteAllowed(ctx) && !sessionAllowed(ctx, entities.PermissionSessionTerminate, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		log.Printf("Delete session failed: user does not have access to session %s (requested by %s)", sessionID, clientIP)
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to delete this session")
	}

	log.Printf("Deleting session %s (status: %s, user: %s) requested by %s",
		sessionID, session.Status(), session.UserID(), clientIP)
	deletePath := "managed_session"
	if uncreatedAllocation {
		deletePath = "pending_allocation"
	}
	usageDimensions := c.resolveSessionUsageDimensions(ctx.Request().Context(), sessionID, deletePath)

	if uncreatedAllocation {
		deleter, ok := c.sessionCreator.(pendingSessionAllocationDeleter)
		if !ok {
			log.Printf("Failed to delete pending session allocation %s: deletion is unsupported", sessionID)
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete session allocation")
		}
		deleted, err := deleter.DeletePendingSessionAllocation(ctx.Request().Context(), sessionID)
		if err != nil {
			log.Printf("Failed to delete pending session allocation %s: %v", sessionID, err)
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete session allocation")
		}
		if !deleted {
			log.Printf("Pending session allocation %s was claimed before deletion", sessionID)
			return echo.NewHTTPError(http.StatusConflict, "Session allocation is no longer pending")
		}
		c.recordSessionTerminated(ctx.Request().Context(), usageDimensions, "pending_allocation", time.Now())
		log.Printf("Pending session allocation %s deletion completed successfully", sessionID)
		c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
		c.cleanupSessionConfiguration(ctx.Request().Context(), sessionID)
		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"message":    "Session allocation deleted successfully",
			"session_id": sessionID,
			"status":     "terminated",
		})
	}

	if err := c.sessionCreator.DeleteSessionByID(sessionID); err != nil {
		log.Printf("Failed to delete session %s: %v", sessionID, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete session")
	}
	c.recordSessionTerminated(ctx.Request().Context(), usageDimensions, "managed_session", time.Now())

	log.Printf("Session %s deletion completed successfully", sessionID)
	c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
	c.cleanupSessionConfiguration(ctx.Request().Context(), sessionID)

	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"message":    "Session terminated successfully",
		"session_id": sessionID,
		"status":     "terminated",
	})
}

// DeleteSessionFromWorker runs the durable deletion path for a request that was
// already authenticated by WorkerControlController. Worker cleanup is allowed
// to delete expired sessions regardless of their user or team owner.
func (c *SessionController) DeleteSessionFromWorker(ctx echo.Context) error {
	if !workerDeleteAllowed(ctx) {
		return echo.ErrForbidden
	}
	if g, ttl := ctx.Get(workerAuthorizedDeleteContextKey).(ttlDeleteGrant); ttl {
		if g.target.manager == "" || c.sessionRouteRepo == nil {
			return echo.ErrForbidden
		}
		route, err := freshSessionRoute(ctx.Request().Context(), c.sessionRouteRepo, g.id)
		if err != nil || !ttlRouteCurrent(ctx, route) {
			return echo.ErrForbidden
		}
		if err := c.checkRestartHold(ctx); err != nil {
			return err
		}
		return c.deleteRemoteSession(ctx, route)
	}
	return c.DeleteSession(ctx)
}

func (c *SessionController) revokeGitHubBrokerLeases(ctx context.Context, sessionID string) {
	if c.githubTokenResolver == nil {
		return
	}
	if err := c.githubTokenResolver.RevokeBrokerLeases(&githubRevocation{ctx, sessionID}, sessionID); err != nil {
		log.Printf("Failed to revoke GitHub broker lease for session %s: %v", sessionID, err)
	}
}

func findUncreatedSessionAllocation(sessions []entities.Session, sessionID string) entities.Session {
	for _, session := range sessions {
		if session.ID() == sessionID && (session.Status() == "pending" || session.Status() == "allocating" || session.Status() == "error") {
			return session
		}
	}
	return nil
}

// ResumeSession explicitly recreates a suspended session workload. Read-only
// status, message, and SSE endpoints deliberately do not wake a session.
func (c *SessionController) ResumeSession(ctx echo.Context) error {
	if err := c.checkRestartHold(ctx); err != nil {
		return err
	}
	sessionID := ctx.Param("sessionId")
	workloadSessionID := sessionID
	session := c.getSessionManager().GetSession(sessionID)
	if session == nil && c.sessionRouteRepo != nil {
		route, err := freshSessionRoute(ctx.Request().Context(), c.sessionRouteRepo, sessionID)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to look up session route")
		}
		if route != nil {
			if route.ManagerID != "" {
				return c.resumeRemoteSession(ctx, route)
			}
			if route.RemoteSessionID != "" {
				workloadSessionID = route.RemoteSessionID
				session = c.getSessionManager().GetSession(workloadSessionID)
			}
		}
	}
	if session == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}

	if !sessionAllowed(ctx, entities.PermissionSessionResume, ctx.Param("sessionId"), session.UserID(), string(session.Scope()), session.TeamID()) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
	}
	ensurer, ok := c.getSessionManager().(repositories.SessionWorkloadEnsurer)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "Session resume is not supported by this session manager")
	}
	ensured, restoring, err := ensurer.EnsureSessionWorkload(ctx.Request().Context(), workloadSessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, fmt.Sprintf("failed to restore session workload: %v", err))
	}
	status := "active"
	code := http.StatusOK
	if restoring {
		status = "resuming"
		code = http.StatusAccepted
		ctx.Response().Header().Set("Retry-After", "2")
	} else if ensured != nil {
		status = ensured.Status()
	}
	return ctx.JSON(code, map[string]interface{}{"session_id": sessionID, "status": status})
}

// SuspendSession asks the owning session manager to suspend the workload. The
// manager owns any checkpoint policy and does not expose it through this API.
func (c *SessionController) SuspendSession(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")
	session := c.getSessionManager().GetSession(sessionID)
	if session == nil && c.sessionRouteRepo != nil {
		route, err := c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to look up session route")
		}
		if route != nil && route.ManagerID != "" {
			return c.suspendRemoteSession(ctx, route)
		}
	}
	if session == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}

	if !sessionAllowed(ctx, entities.PermissionSessionSuspend, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
	}
	suspender, ok := c.getSessionManager().(repositories.SessionSuspender)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "Session suspend is not supported by this session manager")
	}
	if err := suspender.SuspendSession(ctx.Request().Context(), sessionID); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, fmt.Sprintf("failed to suspend session: %v", err))
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"session_id": sessionID, "status": "suspended"})
}

func (c *SessionController) suspendRemoteSession(ctx echo.Context, route *repositories.SessionRoute) error {

	if !sessionAllowed(ctx, entities.PermissionSessionSuspend, route.SessionID, route.UserID, route.Scope, route.TeamID) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
	}
	if route.Transport == repositories.SessionRouteTransportDirectRuntime {
		if route.Status != "suspended" {
			resp, err := c.runnerLifecycle(ctx.Request().Context(), route, "suspend", uuid.NewString())
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				switch resp.StatusCode {
				case http.StatusServiceUnavailable:
					return echo.NewHTTPError(http.StatusServiceUnavailable, "session is busy")
				case http.StatusTooEarly:
					return echo.NewHTTPError(http.StatusServiceUnavailable, "session setup has not completed")
				default:
					return echo.NewHTTPError(resp.StatusCode, "failed to suspend session")
				}
			}
			if err := c.recordRemoteLifecycleStatus(ctx.Request().Context(), route, "suspended"); err != nil {
				// Concurrent suspend callers can receive the same idempotent Runner
				// acknowledgement. Join only an already committed suspension for
				// this exact assignment. Never overwrite a newer transition.
				current, lookupErr := freshSessionRoute(ctx.Request().Context(), c.sessionRouteRepo, route.SessionID)
				if !sameSessionRoute(current, route, lookupErr) || current.Status != "suspended" {
					return echo.ErrConflict
				}
			}
		}
		return ctx.JSON(http.StatusOK, map[string]string{"session_id": route.SessionID, "status": "suspended"})
	}
	if route.RemoteSessionID == "" || c.esmControlTunnel == nil || !c.esmControlTunnel.IsConnected(ctx.Request().Context(), route.ManagerID) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "External session manager outbound control connection is unavailable")
	}
	if c.sessionRunnerStore == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Session resume data store is unavailable")
	}
	allocation, err := c.sessionRunnerStore.GetAllocation(ctx.Request().Context(), route.SessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusConflict, "Session resume data is unavailable; the session was not suspended")
	}
	if len(allocation.ProvisionSettings) == 0 || strings.TrimSpace(allocation.RuntimeToken) == "" || allocation.Generation <= 0 {
		return echo.NewHTTPError(http.StatusConflict, "Session resume data is incomplete; the session was not suspended")
	}
	var settings sessionsettings.SessionSettings
	if err := json.Unmarshal(allocation.ProvisionSettings, &settings); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to decode session resume data; the session was not suspended")
	}
	settings.ParentRuntime = refreshedParentRuntime(ctx, settings.ParentRuntime, route, allocation)
	settingsBody, err := json.Marshal(&settings)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to create session resume data; the session was not suspended")
	}
	doSuspend := func(sessionID string) (*http.Response, error) {
		targetURL := "http://esm.local/api/v1/sessions/" + url.PathEscape(sessionID) + "/suspend"
		req, requestErr := http.NewRequestWithContext(ctx.Request().Context(), http.MethodPost, targetURL, bytes.NewReader(settingsBody))
		if requestErr != nil {
			return nil, requestErr
		}
		req.Header.Set("Content-Type", "application/json")
		return c.esmControlTunnel.Do(ctx.Request().Context(), route.ManagerID, route.SessionID, route.RemoteSessionID, req)
	}
	resp, err := doSuspend(route.RemoteSessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadGateway, "Failed to reach external session manager")
	}
	if resp.StatusCode == http.StatusNotFound && route.SessionID != route.RemoteSessionID {
		_ = resp.Body.Close()
		resp, err = doSuspend(route.SessionID)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadGateway, "Failed to reach external session manager")
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return echo.NewHTTPError(resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := c.recordRemoteLifecycleStatus(ctx.Request().Context(), route, "suspended"); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to persist suspended session status")
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"session_id": route.SessionID, "status": "suspended"})
}

// recordRemoteLifecycleStatus keeps the public route and only the allocated
// session's local cache entry in sync after a remote lifecycle command.
func (c *SessionController) recordRemoteLifecycleStatus(ctx context.Context, route *repositories.SessionRoute, status string) error {
	if err := c.recordRouteStatus(ctx, route, status); err != nil {
		return err
	}
	if session := c.getSessionManager().GetSession(route.RemoteSessionID); session != nil {
		if updater, ok := session.(sessionStatusCacheUpdater); ok {
			updater.SetStatusSilent(status)
		}
	}
	return nil
}

func (c *SessionController) SetShareController(shares *ShareController) {
	c.shareController = shares
}

func (c *SessionController) canAccessRuntime(ctx echo.Context, owner, scope, team string) bool {

	if sessionAllowed(ctx, runtimeOperation(ctx), ctx.Param("sessionId"), owner, scope, team) {
		return true
	}
	if c.shareController == nil || !c.shareController.allowsRuntime(ctx, ctx.Param("sessionId")) || !c.shareController.recheck(ctx, owner, scope, team) {
		return false
	}
	ctx.Response().Before(func() {
		ctx.Response().Header().Set("Cache-Control", "private, no-store")
	})
	return true
}

func (c *SessionController) runtimeSessionRoute(ctx echo.Context, lookup func(context.Context, string) (*repositories.SessionRoute, error)) (*repositories.SessionRoute, error) {
	sessionID := ctx.Param("sessionId")
	requestCtx := ctx.Request().Context()
	route, err := lookup(requestCtx, sessionID)
	if route == nil && err == nil && c.shareController != nil && c.shareController.allowsRuntime(ctx, sessionID) {
		return getSharedSessionRoute(ctx, c.sessionRouteRepo, sessionID)
	}
	return route, err
}

// RouteToSession routes requests to the appropriate agentapi server instance.
func (c *SessionController) RouteToSession(ctx echo.Context) error {
	if path.Clean("/"+ctx.Param("*")) == acp.GatewayAuthBridgePath {
		return echo.NewHTTPError(http.StatusNotFound)
	}
	if ctx.Request().Method == http.MethodOptions {
		return ctx.NoContent(http.StatusNoContent)
	}
	if err := c.checkRestartHoldFor(ctx, c.canAccessRuntime); err != nil {
		return err
	}
	return telemetry.OperationErr(ctx.Request().Context(), "controllers.SessionController.RouteToSession", func(requestCtx context.Context) error {
		ctx.SetRequest(ctx.Request().WithContext(requestCtx))
		return c.routeToSession(ctx)
	}, telemetry.String("http.request.method", ctx.Request().Method))
}

func (c *SessionController) routeToSession(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")

	session := c.getSessionManager().GetSession(sessionID)
	if session == nil {
		// Check if this is a remote session on External Session Manager
		if c.sessionRouteRepo != nil {
			getRoute := c.sessionRouteRepo.Get
			if reader, ok := c.sessionRouteRepo.(interface {
				GetFresh(context.Context, string) (*repositories.SessionRoute, error)
			}); ok {
				getRoute = reader.GetFresh
			}
			route, err := c.runtimeSessionRoute(ctx, getRoute)
			if err != nil {
				log.Printf("[ROUTE] Failed to look up session route for %s: %v", sessionID, err)
			} else if route != nil {
				if route.Status == "templated" {

					if !sessionAllowed(ctx, runtimeOperation(ctx), route.SessionID, route.UserID, route.Scope, route.TeamID) {
						return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
					}
					return c.workspaceTombstone(ctx, route.ContextTemplateID)
				}
				if route.Transport == repositories.SessionRouteTransportDirectRuntime {
					return c.routeToRemoteSession(ctx, route)
				}
				if route.ManagerID == "" && route.RemoteSessionID != "" {
					session = c.getSessionManager().GetSession(route.RemoteSessionID)
					if session == nil {
						return echo.NewHTTPError(http.StatusNotFound, "Session not found")
					}
				} else {
					return c.routeToRemoteSession(ctx, route)
				}
			}
		}
		if session == nil {
			if c.contextTemplateRepo != nil {
				authzCtx := auth.GetAuthorizationContext(ctx)
				if authzCtx != nil {
					templates, listErr := c.listAuthorizedWorkspaces(ctx.Request().Context(), false)
					if listErr == nil {
						for _, template := range templates {
							if template.SourceSessionID == sessionID {
								return ctx.JSON(http.StatusGone, map[string]string{"error": "session_templated", "template_id": template.ID})
							}
						}
					}
				}
			}
			return echo.NewHTTPError(http.StatusNotFound, "Session not found")
		}
	}

	// Skip auth check for OPTIONS requests
	if ctx.Request().Method != "OPTIONS" {
		if !c.canAccessRuntime(ctx, session.UserID(), string(session.Scope()), session.TeamID()) {
			log.Printf("User does not have access to session %s", sessionID)
			return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
		}
	}

	// Runtime access is the resume boundary. Listing and proxy-level status
	// endpoints never reach this handler, so background polling cannot wake all
	// suspended sessions.
	if ctx.Request().Method != "OPTIONS" {
		if ctx.Request().Method == http.MethodGet && strings.HasSuffix(ctx.Request().URL.Path, "/status") && session.Status() == "suspended" {
			return ctx.JSON(http.StatusOK, map[string]string{"status": "suspended"})
		}
		manager := c.getSessionManager()
		canResume := sessionAllowed(ctx, entities.PermissionSessionResume, sessionID, session.UserID(), string(session.Scope()), session.TeamID())
		ensurer, canEnsure := manager.(repositories.SessionWorkloadEnsurer)
		if canResume && canEnsure {
			ensured, resuming, err := ensurer.EnsureSessionWorkload(ctx.Request().Context(), session.ID())
			if err != nil {
				return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to resume session workload").SetInternal(err)
			}
			if ensured != nil {
				if ensured.ID() != session.ID() || !c.canAccessRuntime(ctx, ensured.UserID(), string(ensured.Scope()), ensured.TeamID()) {
					return echo.ErrForbidden
				}
				session = ensured
			}
			if resuming {
				ctx.Response().Header().Set("Retry-After", "2")
				return ctx.JSON(http.StatusServiceUnavailable, map[string]interface{}{
					"error": map[string]string{"code": "session_resuming", "message": "Session workload is resuming", "session_id": sessionID, "status": "resuming"},
				})
			}
		} else if !canResume {
			if session.Status() == "suspended" {
				return echo.ErrForbidden
			}
			if checker, ok := manager.(repositories.RunningSessionWorkloadChecker); ok {
				if err := checker.CheckRunningSessionWorkload(ctx.Request().Context(), session.ID()); err != nil {
					return echo.NewHTTPError(http.StatusServiceUnavailable, "Session workload is unavailable").SetInternal(err)
				}
			}
		}
	}

	// Built-in Kubernetes sessions use the same outbound reverse-RPC transport
	// as externally allocated sessions. The local Session object remains the
	// workload owner, but runtime HTTP traffic must never dial its Pod Service.
	if c.sessionRouteRepo != nil {
		route, routeErr := c.runtimeSessionRoute(ctx, c.sessionRouteRepo.Get)
		if routeErr != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to resolve session runtime route").SetInternal(routeErr)
		}
		if route != nil && route.Transport == repositories.SessionRouteTransportDirectRuntime {
			return c.routeToRemoteSession(ctx, route)
		}
	}
	if manager, ok := c.getSessionManager().(interface{ RuntimeTrafficRequiresOutbound() bool }); ok && manager.RuntimeTrafficRequiresOutbound() {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Session outbound runtime connection is unavailable")
	}

	// Determine target URL using session address
	targetURL := fmt.Sprintf("http://%s", session.Addr())
	target, err := url.Parse(targetURL)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("Invalid target URL: %v", err))
	}

	// Capture first message for session description and update timestamp
	if ctx.Request().Method == "POST" && strings.HasSuffix(ctx.Request().URL.Path, "/message") {
		c.captureFirstMessage(ctx, session)
		c.updateSessionTimestamp(ctx, session)
	}

	req := ctx.Request()
	w := ctx.Response()

	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = time.Millisecond * 100
	proxy.Transport = otelhttp.NewTransport(http.DefaultTransport)

	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)

		if _, shared := ctx.Get(runtimeGrantKey).(auth.ShareRuntimeGrant); shared {
			stripShareCredentials(req.Header)
		}
		// Remove session ID from path before forwarding
		originalPath := req.URL.Path
		pathParts := strings.SplitN(originalPath, "/", 3)
		if len(pathParts) >= 3 {
			req.URL.Path = "/" + pathParts[2]
		} else {
			req.URL.Path = "/"
		}

		// Set forwarded headers
		originalHost := ctx.Request().Host
		if originalHost == "" {
			originalHost = ctx.Request().Header.Get("Host")
		}
		req.Header.Set("X-Forwarded-Host", originalHost)
		req.Header.Set("X-Forwarded-Proto", "http")
		if req.TLS != nil {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
	}

	originalModifyResponse := proxy.ModifyResponse
	proxy.ModifyResponse = func(resp *http.Response) error {
		// Set CORS headers
		resp.Header.Set("Access-Control-Allow-Origin", "*")
		resp.Header.Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, PATCH, POST, DELETE, OPTIONS")
		resp.Header.Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Forwarded-For, X-Forwarded-Proto, X-Forwarded-Host, X-API-Key")
		resp.Header.Set("Access-Control-Allow-Credentials", "true")
		resp.Header.Set("Access-Control-Max-Age", "86400")

		// Handle SSE streams
		if resp.Header.Get("Content-Type") == "text/event-stream" {
			resp.Header.Set("Cache-Control", "no-cache")
			resp.Header.Set("Connection", "keep-alive")
			resp.Header.Del("Content-Length")
		}

		if originalModifyResponse != nil {
			return originalModifyResponse(resp)
		}
		return nil
	}

	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("Proxy error for session %s: %v", sessionID, err)

		// When the request is for the agent's /status endpoint and agentapi is
		// unreachable, check the provisioner's own /status to distinguish a
		// permanent failure (provisioner error → HTTP 500) from a transient
		// startup delay (provisioner still pending/provisioning → HTTP 502).
		if strings.HasSuffix(r.URL.Path, "/status") {
			if ks, ok := session.(*services.KubernetesSession); ok {
				provisionerURL := fmt.Sprintf("http://%s:%d/status", ks.ServiceDNS(), services.ProvisionerPort)
				provClient := &http.Client{Timeout: 2 * time.Second}
				provResp, provErr := provClient.Get(provisionerURL)
				if provErr == nil {
					defer func() { _ = provResp.Body.Close() }()
					if provResp.StatusCode == http.StatusInternalServerError {
						// Provisioner has permanently failed; relay its JSON error body.
						body, _ := io.ReadAll(provResp.Body)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write(body)
						return
					}
				}
			}
		}

		http.Error(w, "Bad Gateway", http.StatusBadGateway)
	}

	if c.shareController != nil && !c.shareController.recheck(ctx, session.UserID(), string(session.Scope()), session.TeamID()) {
		return echo.ErrForbidden
	}
	proxy.ServeHTTP(w, req)
	return nil
}

func (c *SessionController) deleteLocalSessionAlias(ctx echo.Context, route *repositories.SessionRoute) error {
	if !workerDeleteAllowed(ctx) && !sessionAllowed(ctx, entities.PermissionSessionTerminate, route.SessionID, route.UserID, route.Scope, route.TeamID) {
		return echo.ErrForbidden
	}
	usageDimensions := c.resolveSessionUsageDimensions(ctx.Request().Context(), route.SessionID, "local_alias")
	session := c.getSessionManager().GetSession(route.RemoteSessionID)
	if session == nil {
		// The runtime may already have removed itself (for example via a oneshot
		// Stop hook). Authorize from the persisted route metadata and make DELETE
		// idempotently clean up the stale public alias.

		if !workerDeleteAllowed(ctx) && !sessionAllowed(ctx, entities.PermissionSessionTerminate, route.SessionID, route.UserID, route.Scope, route.TeamID) {
			return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to delete this session")
		}
		if err := c.deleteExpectedRoute(ctx.Request().Context(), route); err != nil {
			log.Printf("Failed to delete stale session alias %s: %v", route.SessionID, err)
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete session alias")
		}
		c.recordSessionTerminated(ctx.Request().Context(), usageDimensions, "stale_local_alias", time.Now())
		c.cleanupRemoteProvisionRequest(ctx.Request().Context(), route.SessionID)
		c.cleanupSessionConfiguration(ctx.Request().Context(), route.SessionID)
		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"message": "Stale session alias removed", "session_id": route.SessionID, "status": "terminated",
		})
	}

	if !workerDeleteAllowed(ctx) && !sessionAllowed(ctx, entities.PermissionSessionTerminate, ctx.Param("sessionId"), session.UserID(), string(session.Scope()), session.TeamID()) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to delete this session")
	}
	if err := c.sessionCreator.DeleteSessionByID(route.RemoteSessionID); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete session")
	}
	if err := c.deleteExpectedRoute(ctx.Request().Context(), route); err != nil {
		log.Printf("Failed to delete session alias %s: %v", route.SessionID, err)
		return echo.ErrConflict
	}
	c.recordSessionTerminated(ctx.Request().Context(), usageDimensions, "local_alias", time.Now())
	c.cleanupRemoteProvisionRequest(ctx.Request().Context(), route.SessionID)
	c.cleanupSessionConfiguration(ctx.Request().Context(), route.SessionID)
	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"message": "Session terminated successfully", "session_id": route.SessionID, "status": "terminated",
	})
}

// routeToRemoteSession sends session requests over an outbound connection opened
// by the Session Pod or external session manager. The parent never dials the manager.
func (c *SessionController) routeToRemoteSession(ctx echo.Context, route *repositories.SessionRoute) error {
	return telemetry.OperationErr(ctx.Request().Context(), "controllers.SessionController.routeToRemoteSession", func(requestCtx context.Context) error {
		ctx.SetRequest(ctx.Request().WithContext(requestCtx))
		return c.routeToRemoteSessionRequest(ctx, route)
	}, telemetry.String("session.transport", route.Transport))
}

type mcpMessageTarget struct{}

// WithMCPMessageTarget selects the ACP transport for an MCP user message.
// It carries no authority. The public /message route must authorize the
// operation, scope and current runtime before translating its destination.
func WithMCPMessageTarget(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, mcpMessageTarget{}, id)
}

func (c *SessionController) routeToRemoteSessionRequest(ctx echo.Context, route *repositories.SessionRoute) error {
	sessionID := ctx.Param("sessionId")
	if ctx.Request().Method == "OPTIONS" {
		return ctx.NoContent(http.StatusNoContent)
	}
	{
		authzCtx := auth.GetAuthorizationContext(ctx)
		if authzCtx == nil {
			return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
		}
		if route.SessionID != sessionID || !c.canAccessRuntime(ctx, route.UserID, route.Scope, route.TeamID) {
			return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
		}
	}
	if route.Transport != repositories.SessionRouteTransportDirectRuntime {
		return echo.NewHTTPError(http.StatusGone, "Legacy external session transport is no longer supported")
	}
	if route.ResumeFailure != "" {
		return resumeFailureResponse(ctx, route)
	}
	if (route.Status == "suspended" || route.Status == "resuming") && ctx.Request().Method == http.MethodGet && strings.HasSuffix(ctx.Request().URL.Path, "/status") {
		return ctx.JSON(http.StatusOK, map[string]string{"status": route.Status})
	}
	if route.Status == "suspended" {
		if !sessionAllowed(ctx, entities.PermissionSessionResume, route.SessionID, route.UserID, route.Scope, route.TeamID) {
			return echo.ErrForbidden
		}
		resp, err := c.requestRemoteResume(ctx, route)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to resume external session workload")
		}
		return sessionResumingResponse(ctx, route.SessionID)
	}
	if route.Status == "resuming" {
		return sessionResumingResponse(ctx, route.SessionID)
	}

	originalPath := ctx.Request().URL.Path

	// Buffer the body so the outbound runtime request can replay it.
	body, err := io.ReadAll(ctx.Request().Body)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Failed to read request body")
	}
	ctx.Request().Body = io.NopCloser(bytes.NewReader(body))

	if c.esmControlTunnel == nil || !c.esmControlTunnel.IsConnected(ctx.Request().Context(), route.SessionID) {
		ctx.Response().Header().Set("Retry-After", "2")
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Session runtime connection is unavailable")
	}
	suffix := strings.TrimPrefix(originalPath, "/"+sessionID)
	if suffix == "" {
		suffix = "/"
	}
	requestURL := &url.URL{Scheme: "http", Host: "session.local", Path: suffix, RawQuery: ctx.Request().URL.RawQuery}
	req, reqErr := http.NewRequestWithContext(ctx.Request().Context(), ctx.Request().Method, requestURL.String(), bytes.NewReader(body))
	if reqErr != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to build direct runtime request")
	}
	req.Header = ctx.Request().Header.Clone()
	telemetry.InjectHTTP(ctx.Request().Context(), req)
	if _, shared := ctx.Get(runtimeGrantKey).(auth.ShareRuntimeGrant); shared {
		if route.SessionID != sessionID || !c.shareController.recheck(ctx, route.UserID, route.Scope, route.TeamID) {
			return echo.ErrForbidden
		}
		stripShareCredentials(req.Header)
	}
	if !c.runtimeRouteCurrent(ctx, route) {
		return echo.ErrForbidden
	}
	if target, ok := ctx.Request().Context().Value(mcpMessageTarget{}).(string); ok {
		if target != sessionID || suffix != "/message" || runtimeOperation(ctx) != entities.PermissionSessionSendMessage || req.URL.RawQuery != "" {
			return echo.ErrForbidden
		}
		// Direct runtimes expose ACP /rpc, not the local AgentAPI /message.
		// The provisioner resolves the ACP session and acknowledges delivery.
		req.URL.Path = "/internal/session-prompt"
	}
	resp, tunnelErr := c.esmControlTunnel.Do(ctx.Request().Context(), route.SessionID, route.SessionID, route.RemoteSessionID, req)
	if tunnelErr != nil {
		return echo.NewHTTPError(http.StatusBadGateway, tunnelErr.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	if suffix == "/status" && ctx.Request().Method == http.MethodGet {
		c.rememberRemoteSessionStatus(ctx.Request().Context(), route, resp)
	}
	copyResponseHeaders(ctx.Response().Header(), resp.Header)
	return streamTunnelResponse(ctx, resp)
}

func sessionResumingResponse(ctx echo.Context, sessionID string) error {
	ctx.Response().Header().Set("Retry-After", "2")
	return ctx.JSON(http.StatusServiceUnavailable, map[string]interface{}{
		"error": map[string]string{"code": "session_resuming", "message": "Session workload is resuming", "session_id": sessionID, "status": "resuming"},
	})
}

func (c *SessionController) resumeRemoteSession(ctx echo.Context, route *repositories.SessionRoute) error {
	if !sessionAllowed(ctx, entities.PermissionSessionResume, route.SessionID, route.UserID, route.Scope, route.TeamID) {
		return echo.ErrForbidden
	}
	if route.ResumeFailure != "" && !c.canRetryResume(ctx.Request().Context(), route) {
		return resumeFailureResponse(ctx, route)
	}
	if route.Status == "resuming" {
		return sessionResumingResponse(ctx, route.SessionID)
	}
	resp, err := c.requestRemoteResume(ctx, route)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	// The Runner acknowledges the command before it publishes a fresh runtime
	// status. Expose the public session ID and the persisted transition.
	if route.Transport == repositories.SessionRouteTransportDirectRuntime && resp.StatusCode == http.StatusNoContent {
		ctx.Response().Header().Set("Retry-After", "2")
		return ctx.JSON(http.StatusAccepted, map[string]string{"session_id": route.SessionID, "status": "resuming"})
	}
	for key, values := range resp.Header {
		for _, value := range values {
			ctx.Response().Header().Add(key, value)
		}
	}
	return ctx.Stream(resp.StatusCode, resp.Header.Get("Content-Type"), resp.Body)
}

func (c *SessionController) requestRemoteResume(ctx echo.Context, route *repositories.SessionRoute) (*http.Response, error) {
	if route.Transport == repositories.SessionRouteTransportDirectRuntime {
		id := uuid.NewString()
		if c.sessionRunnerStore != nil {
			raw, err := c.remoteResumeSettings(ctx, route)
			if err != nil {
				return nil, err
			}
			if len(raw) == 0 {
				return nil, echo.ErrConflict
			}
			var settings sessionsettings.SessionSettings
			if json.Unmarshal(raw, &settings) != nil || settings.ParentRuntime == nil || settings.ParentRuntime.Generation != route.Generation || settings.Session.ID != route.SessionID {
				return nil, echo.ErrConflict
			}
			stager, ok := c.esmControlTunnel.(interface {
				StageResume(context.Context, string, string, string, []byte) (func(), error)
			})
			if !ok {
				return nil, echo.ErrServiceUnavailable
			}
			clear, err := stager.StageResume(ctx.Request().Context(), route.SessionID, id, settings.ParentRuntime.Token, raw)
			if err != nil {
				return nil, echo.ErrServiceUnavailable
			}
			defer clear()
		}
		previous := route.Status
		failure := route.ResumeFailure
		if failure != "" {
			route.ResumeRetried = true
			route.ResumeFailure = ""
		}
		if err := c.recordRemoteLifecycleStatus(ctx.Request().Context(), route, "resuming"); err != nil {
			return nil, echo.ErrConflict
		}
		resp, err := c.runnerLifecycle(ctx.Request().Context(), route, "resume", id)
		if err != nil || resp.StatusCode/100 != 2 {
			if failure != "" {
				route.ResumeFailure = failure + ". Retry failed; retry limit reached"
			}
			_ = c.recordRemoteLifecycleStatus(context.WithoutCancel(ctx.Request().Context()), route, previous)
		}
		return resp, err
	}
	if route.RemoteSessionID == "" {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "External session manager has not reported a session yet")
	}
	if c.esmControlTunnel == nil {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "External session manager outbound control connection is unavailable")
	}
	if route.Transport != repositories.SessionRouteTransportDirectRuntime && !c.esmControlTunnel.IsConnected(ctx.Request().Context(), route.ManagerID) {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "External session manager outbound control connection is unavailable")
	}
	body, settingsErr := c.remoteResumeSettings(ctx, route)
	if settingsErr != nil {
		return nil, settingsErr
	}
	buildResumeRequest := func(sessionID string) (*http.Request, error) {
		targetURL := "http://esm.local/api/v1/sessions/" + url.PathEscape(sessionID) + "/resume"
		req, requestErr := http.NewRequestWithContext(ctx.Request().Context(), http.MethodPost, targetURL, bytes.NewReader(body))
		if requestErr != nil {
			return nil, requestErr
		}
		if len(body) != 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		ts := hmacutil.NowTimestamp()
		msg := hmacutil.BuildMessage(req.Method, req.URL.RequestURI(), ts, body)
		req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(route.HMACSecret), msg))
		req.Header.Set(hmacutil.TimestampHeader, ts)
		if authzCtx := auth.GetAuthorizationContext(ctx); authzCtx != nil && authzCtx.PersonalScope.UserID != "" {
			req.Header.Set("X-Forwarded-User", authzCtx.PersonalScope.UserID)
		}
		if route.TeamID != "" {
			req.Header.Set("X-Forwarded-Team", route.TeamID)
		}
		return req, nil
	}
	previousStatus := route.Status
	if err := c.recordRemoteLifecycleStatus(ctx.Request().Context(), route, "resuming"); err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "Failed to persist resuming session status")
	}
	rollback := func() {
		if err := c.recordRemoteLifecycleStatus(context.Background(), route, previousStatus); err != nil {
			log.Printf("[ROUTE] Failed to roll back resume status for %s: %v", route.SessionID, err)
		}
	}
	req, err := buildResumeRequest(route.RemoteSessionID)
	if err != nil {
		rollback()
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "Failed to build resume request")
	}
	resp, err := c.esmControlTunnel.Do(ctx.Request().Context(), route.ManagerID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		rollback()
		return nil, echo.NewHTTPError(http.StatusBadGateway, "Failed to reach external session manager")
	}
	if resp.StatusCode == http.StatusNotFound && route.SessionID != route.RemoteSessionID {
		_ = resp.Body.Close()
		req, err = buildResumeRequest(route.SessionID)
		if err != nil {
			rollback()
			return nil, echo.NewHTTPError(http.StatusInternalServerError, "Failed to build resume request")
		}
		resp, err = c.esmControlTunnel.Do(ctx.Request().Context(), route.ManagerID, route.SessionID, route.RemoteSessionID, req)
		if err != nil {
			rollback()
			return nil, echo.NewHTTPError(http.StatusBadGateway, "Failed to reach external session manager")
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rollback()
	}
	return resp, nil
}

// remoteResumeSettings refreshes mutable policy values before an existing pool
// allocation is restored. This prevents a session created under an older idle
// timeout from reverting to that timeout after every resume.
func (c *SessionController) remoteResumeSettings(ctx echo.Context, route *repositories.SessionRoute) ([]byte, error) {
	if c.sessionRunnerStore == nil {
		return nil, nil
	}
	allocation, err := c.sessionRunnerStore.GetAllocation(ctx.Request().Context(), route.SessionID)
	if err != nil || allocation == nil || len(allocation.ProvisionSettings) == 0 {
		return nil, nil
	}
	var settings sessionsettings.SessionSettings
	if err := json.Unmarshal(allocation.ProvisionSettings, &settings); err != nil {
		return nil, nil
	}
	persistedParentRuntime := settings.ParentRuntime
	persistedAutoSuspendEnabled := settings.Session.AutoSuspendEnabled
	persistedAutoSuspendMinutes := settings.Session.AutoSuspendMinutes
	// Re-resolve the original startup input on every resume so credentials stay
	// out of durable allocation data while short-lived tokens and profile secrets
	// are refreshed before the replacement workload starts.
	if store, ok := c.sessionRunnerStore.(sessionConfigurationStore); ok {
		if cfg, cfgErr := store.GetConfiguration(ctx.Request().Context(), route.SessionID); cfgErr == nil && cfg != nil {
			az := auth.GetAuthorizationContext(ctx)
			if az == nil {
				return nil, echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
			}
			// Older startup inputs did not record the login connection. Supply
			// only its ID and let reload resolve credentials after profile selection.
			resumeCfg := *cfg
			credential, _ := auth.GetCredentialContext(ctx)
			if credential.GitHubLoginConnection() && cfg.Scope != string(entities.ScopeTeam) && route.Scope != string(entities.ScopeTeam) && az.User != nil && cfg.UserID == string(az.User.ID()) {
				var start entities.StartRequest
				if json.Unmarshal(cfg.Input, &start) == nil && start.Scope != entities.ScopeTeam && (start.Params == nil || start.Params.ConnectionID == "") {
					if start.Params == nil {
						start.Params = &entities.SessionParams{}
					}
					start.Params.ConnectionID = credential.ConnectionID
					if credential.Kind == auth.CredentialKindGitHub {
						start.Params.GithubToken = credential.LegacyGitHubToken
					}
					input, err := json.Marshal(start)
					if err != nil {
						return nil, err
					}
					resumeCfg.Input = input
				}
			}
			resolved, resolveErr := c.reloadSessionSettings(ctx.Request().Context(), &resumeCfg, resumeCfg.ProfileID, az, settings.Startup.AutonomousLaunch, &settings.AuthorizedTeamCapabilityToken)
			if resolveErr != nil {
				return nil, resolveErr
			}
			settings = *resolved
			// Auto-suspend is resolved separately from the startup settings. Keep
			// the allocation policy unless the scoped settings repository below
			// provides a newer explicit value. Otherwise a credential refresh can
			// silently replace an enabled policy with the resolver's zero value.
			settings.Session.AutoSuspendEnabled = persistedAutoSuspendEnabled
			settings.Session.AutoSuspendMinutes = persistedAutoSuspendMinutes
		}
	}
	if c.settingsRepo != nil {
		settingsName := route.UserID
		if route.Scope == string(entities.ScopeTeam) && route.TeamID != "" {
			settingsName = route.TeamID
		}
		if stored, findErr := c.settingsRepo.FindByName(settingsaccess.Launch(ctx.Request().Context(), settingsName), settingsName); findErr == nil && stored != nil && stored.AutoSuspend() != nil {
			policy := stored.AutoSuspend()
			settings.Session.AutoSuspendEnabled = &policy.Enabled
			settings.Session.AutoSuspendMinutes = policy.IdleTimeoutMinutes
		}
	}
	settings.Session.WorkloadIdentityTeamID = route.WorkloadIdentityTeamID
	settings.ParentRuntime = refreshedParentRuntime(ctx, persistedParentRuntime, route, allocation)
	body, err := json.Marshal(&settings)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "Failed to encode refreshed resume settings")
	}
	return body, nil
}

// refreshedParentRuntime keeps the endpoint recorded by the runner when it
// claimed the allocation. Internal triggers reach /start through loopback or a
// cluster Service, so their request headers do not describe an endpoint that
// the resumed workload can necessarily reach.
func refreshedParentRuntime(ctx echo.Context, persisted *sessionsettings.ParentRuntimeConfig, route *repositories.SessionRoute, allocation *sessionrunnercore.Allocation) *sessionsettings.ParentRuntimeConfig {
	endpoint := ""
	if persisted != nil {
		endpoint = strings.TrimSpace(persisted.Endpoint)
	}
	// Retain the request-derived endpoint for allocations created before the
	// runner started persisting its parent runtime settings.
	if endpoint == "" {
		scheme := strings.TrimSpace(ctx.Request().Header.Get("X-Forwarded-Proto"))
		if scheme == "" {
			scheme = "https"
		}
		host := strings.TrimSpace(ctx.Request().Header.Get("X-Forwarded-Host"))
		if host == "" {
			host = ctx.Request().Host
		}
		prefix := strings.TrimSuffix(strings.TrimSpace(ctx.Request().Header.Get("X-Forwarded-Prefix")), "/")
		endpoint = scheme + "://" + host + prefix
	}
	return &sessionsettings.ParentRuntimeConfig{
		Enabled: true, Endpoint: endpoint, SessionID: route.SessionID,
		ManagerID: route.ManagerID, Token: allocation.RuntimeToken, Generation: allocation.Generation,
	}
}

// deleteRemoteSession deletes a session on External Session Manager via the session manager API.
func (c *SessionController) deleteRemoteSession(ctx echo.Context, route *repositories.SessionRoute) error {
	return c.deleteRemoteSessionChecked(ctx, route, nil)
}

func (c *SessionController) deleteRemoteSessionChecked(ctx echo.Context, route *repositories.SessionRoute, confirm func() (bool, error)) error {
	sessionID := ctx.Param("sessionId")
	// Routed sessions never reach the managed-session ownership check in
	// DeleteSession, and the manager does not re-authorize the forwarded user.
	// Enforce ownership here so every remote deletion path, including the local
	// finalization below, is authorized. Worker-authorized deletes (TTL and route
	// reconciliation) may delete regardless of owner, like managed sessions.
	if !workerDeleteAllowed(ctx) {

		if !sessionAllowed(ctx, entities.PermissionSessionTerminate, route.SessionID, route.UserID, route.Scope, route.TeamID) {
			return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to delete this session")
		}
	}
	usageDimensions := c.resolveSessionUsageDimensions(ctx.Request().Context(), route.SessionID, "remote_session")
	if !ttlRouteCurrent(ctx, route) {
		return echo.ErrForbidden
	}
	if route.ManagerID == "" || route.RemoteSessionID == "" {
		if initialPoolRoute(route) && (route.Status == "creating" || route.Status == "timeout") && c.sessionRunnerStore != nil {
			a, err := c.sessionRunnerStore.GetAllocation(ctx.Request().Context(), sessionID)
			if !errors.Is(err, sessionrunnercore.ErrNotFound) && (err != nil || c.stopInitialWait(ctx.Request().Context(), route, a) != nil) {
				return echo.ErrConflict
			}
		}
		c.recordSessionStatusUsage(ctx.Request().Context(), repositories.SessionStatusEvent{SessionID: route.SessionID, Status: "terminating", Timestamp: time.Now()})
		routeDeleted := c.sessionRouteRepo == nil
		if c.sessionRouteRepo != nil {
			if err := c.deleteExpectedRoute(ctx.Request().Context(), route); err != nil {
				log.Printf("[REMOTE_DELETE] Warning: failed to delete pending route entry for session %s: %v", sessionID, err)
				return echo.ErrConflict
			} else {
				routeDeleted = true
			}
		}
		if routeDeleted {
			c.recordSessionTerminated(ctx.Request().Context(), usageDimensions, "pending_remote_route", time.Now())
		}
		c.cleanupRemoteProvisionRequest(ctx.Request().Context(), sessionID)
		c.cleanupSessionConfiguration(ctx.Request().Context(), sessionID)
		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"message":    "Pending external session removed",
			"session_id": sessionID,
			"status":     "terminated",
		})
	}

	var useTunnel bool
	if confirm != nil {
		var err error
		useTunnel, err = confirm()
		if err != nil {
			return err
		}
	} else {
		useTunnel = c.esmControlTunnel != nil && c.esmControlTunnel.IsConnected(ctx.Request().Context(), route.ManagerID)
	}
	if !useTunnel {
		// The parent's routes are authoritative. On every heartbeat a manager
		// receives orphaned_session_ids for workloads that no longer have a route
		// and removes them through its own idempotent delete path. Finalizing the
		// route locally is therefore safe even while the manager is unreachable:
		// a manager that comes back reaps the workload, and one that is gone for
		// good (for example a deleted runner pool) can no longer leave the route
		// stranded as an undeletable stale session. This is also what the former
		// force=true escape hatch did, so requests that still pass it behave the same.
		log.Printf("[REMOTE_DELETE] Manager %s is unreachable; finalizing session %s locally (remote ID: %s)",
			route.ManagerID, sessionID, route.RemoteSessionID)
		if !ttlRouteCurrent(ctx, route) {
			return echo.ErrForbidden
		}
		if err := c.finalizeRouteLocally(ctx.Request().Context(), route, usageDimensions, "manager_unreachable"); err != nil {
			log.Printf("[REMOTE_DELETE] Failed to finalize session %s locally: %v", sessionID, err)
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete session")
		}
		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"message":    "Session terminated successfully",
			"session_id": sessionID,
			"status":     "terminated",
		})
	}
	// The manager owns the allocated runner workload. The public session ID is
	// an API alias; deleting that alias on the manager would leave the Pod alive.
	targetURL := "http://esm.local/api/v1/sessions/" + route.RemoteSessionID

	req, err := http.NewRequestWithContext(ctx.Request().Context(), http.MethodDelete, targetURL, nil)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to build delete request")
	}

	// Compute HMAC signature over METHOD\nPATH?QUERY\nTIMESTAMP\n(empty body)
	ts := hmacutil.NowTimestamp()
	parsedTarget, _ := url.Parse(targetURL)
	msg := hmacutil.BuildMessage(http.MethodDelete, parsedTarget.RequestURI(), ts, nil)
	sig := hmacutil.Sign([]byte(route.HMACSecret), msg)
	req.Header.Set("X-Hub-Signature-256", sig)
	req.Header.Set(hmacutil.TimestampHeader, ts)
	if route.UserID != "" {
		req.Header.Set("X-Forwarded-User", route.UserID)
	}
	if route.TeamID != "" {
		req.Header.Set("X-Forwarded-Team", route.TeamID)
	}
	if route.Transport == repositories.SessionRouteTransportDirectRuntime {
		enqueuer, ok := c.esmControlTunnel.(esmControlEnqueuer)
		if !ok {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "External session manager lifecycle queue is unavailable")
		}
		if !ttlRouteCurrent(ctx, route) {
			return echo.ErrForbidden
		}
		if route.DeletionRequestID != "" {
			if c.reconcileQueuedDeletion(ctx.Request().Context(), route) {
				return ctx.JSON(http.StatusOK, map[string]interface{}{
					"message": "Session terminated successfully", "session_id": sessionID, "status": "terminated",
				})
			}
			return ctx.JSON(http.StatusAccepted, map[string]interface{}{
				"message": "Session deletion is still pending", "session_id": sessionID, "status": "terminating",
			})
		}
		if !ttlRouteCurrent(ctx, route) {
			return echo.ErrForbidden
		}
		if c.sessionRouteRepo == nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Session route repository is unavailable")
		}
		persist := func(requestID string) error {
			next := route
			if confirm != nil {
				snapshot := *route
				next = &snapshot
			}
			next.DeletionRequestID = requestID
			next.Status = "terminating"
			next.StatusUpdatedAt = time.Now()
			if err := c.sessionRouteRepo.Save(ctx.Request().Context(), next); err != nil {
				return err
			}
			route = next
			return nil
		}
		if confirm != nil {
			// A manager may consume a DELETE as soon as it is enqueued. Commit
			// the observed route revision first, so a conflict publishes nothing.
			queue, ok := enqueuer.(interface {
				EnqueueAfterCommit(context.Context, string, string, string, *http.Request, func(string) error) (string, error)
			})
			if !ok {
				return errRuntimeLossUnconfirmed
			}
			_, err = queue.EnqueueAfterCommit(ctx.Request().Context(), route.ManagerID, route.SessionID, route.RemoteSessionID, req, persist)
		} else {
			var requestID string
			requestID, err = enqueuer.Enqueue(ctx.Request().Context(), route.ManagerID, route.SessionID, route.RemoteSessionID, req)
			if err == nil {
				if err := persist(requestID); err != nil {
					return echo.NewHTTPError(http.StatusInternalServerError, "Failed to persist session deletion state")
				}
			}
		}
		if err != nil {
			log.Printf("[REMOTE_DELETE] Failed to enqueue direct-runtime deletion %s: %v", sessionID, err)
			return echo.NewHTTPError(http.StatusBadGateway, "Failed to queue external session deletion")
		}
		c.recordSessionStatusUsage(ctx.Request().Context(), repositories.SessionStatusEvent{SessionID: route.SessionID, Status: route.Status, Timestamp: route.StatusUpdatedAt})
		// The manager may have posted its final frame before Save made the
		// request ID visible to AppendFrames. Check once without waiting.
		if c.reconcileQueuedDeletion(ctx.Request().Context(), route) {
			return ctx.JSON(http.StatusOK, map[string]interface{}{
				"message": "Session terminated successfully", "session_id": sessionID, "status": "terminated",
			})
		}
		return ctx.JSON(http.StatusAccepted, map[string]interface{}{
			"message": "Session deletion queued", "session_id": sessionID, "status": "terminating",
		})
	}

	if !ttlRouteCurrent(ctx, route) {
		return echo.ErrForbidden
	}
	resp, err := c.esmControlTunnel.Do(ctx.Request().Context(), route.ManagerID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		log.Printf("[REMOTE_DELETE] Failed to delete remote session %s over outbound control: %v", route.RemoteSessionID, err)
		return echo.NewHTTPError(http.StatusBadGateway, "Failed to reach external session manager")
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK:
		// success
	case http.StatusNotFound:
		// Session already gone on External Session Manager — treat as success so we can
		// still clean up the local route entry.
		log.Printf("[REMOTE_DELETE] Remote session %s not found on External Session Manager (already deleted), cleaning up local route", route.RemoteSessionID)
	default:
		respBody, _ := io.ReadAll(resp.Body)
		log.Printf("[REMOTE_DELETE] External Session Manager returned status %d: %s", resp.StatusCode, string(respBody))
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete remote session")
	}

	// Clean up local route entry regardless of whether External Session Manager had the session.
	c.recordSessionStatusUsage(ctx.Request().Context(), repositories.SessionStatusEvent{SessionID: route.SessionID, Status: "terminating", Timestamp: time.Now()})
	if c.sessionRouteRepo != nil {
		if err := c.deleteExpectedRoute(ctx.Request().Context(), route); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to finalize session route").SetInternal(err)
		}
	}
	c.recordSessionTerminated(ctx.Request().Context(), usageDimensions, "esm_sync", time.Now())
	c.cleanupRemoteProvisionRequest(ctx.Request().Context(), sessionID)
	c.cleanupSessionConfiguration(ctx.Request().Context(), sessionID)

	log.Printf("[REMOTE_DELETE] Deleted remote session %s (remote ID: %s) over outbound control", sessionID, route.RemoteSessionID)
	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"message":    "Session terminated successfully",
		"session_id": sessionID,
		"status":     "terminated",
	})
}

// reconcileQueuedDeletion removes a route only after the manager has durably
// reported completion. It is intentionally called from both DELETE and search,
// making progress after API restarts without relying on in-memory goroutines.
func (c *SessionController) reconcileQueuedDeletion(ctx context.Context, route *repositories.SessionRoute) bool {
	if route == nil || route.DeletionRequestID == "" || c.sessionRouteRepo == nil {
		return false
	}
	reader, ok := c.esmControlTunnel.(esmControlCommandReader)
	if !ok {
		return false
	}
	done, status, err := reader.CommandResult(ctx, route.DeletionRequestID)
	if !done {
		return false
	}
	if err != nil || (status != http.StatusOK && status != http.StatusNoContent && status != http.StatusNotFound) {
		log.Printf("[REMOTE_DELETE] Manager deletion %s failed (status=%d): %v", route.DeletionRequestID, status, err)
		route.DeletionRequestID = ""
		route.Status = "delete_failed"
		route.StatusUpdatedAt = time.Now()
		_ = c.sessionRouteRepo.Save(ctx, route)
		return false
	}
	usageDimensions := c.resolveSessionUsageDimensions(ctx, route.SessionID, "direct_runtime_queued")
	if route.Status != "terminated" {
		route.Status = "terminated"
		route.StatusUpdatedAt = time.Now()
		if err := c.sessionRouteRepo.Save(ctx, route); err != nil {
			log.Printf("[REMOTE_DELETE] Failed to persist terminal route state %s: %v", route.SessionID, err)
			return false
		}
	}
	c.recordSessionTerminated(ctx, usageDimensions, "direct_runtime_queued", route.StatusUpdatedAt)
	if err := c.deleteExpectedRoute(ctx, route); err != nil {
		log.Printf("[REMOTE_DELETE] Failed to finalize route %s: %v", route.SessionID, err)
		return false
	}
	c.cleanupRemoteProvisionRequest(ctx, route.SessionID)
	c.cleanupSessionConfiguration(ctx, route.SessionID)
	log.Printf("[REMOTE_DELETE] Finalized queued deletion for session %s", route.SessionID)
	return true
}

func copyResponseHeaders(target, source http.Header) {
	for key, values := range source {
		for _, value := range values {
			target.Add(key, value)
		}
	}
}

func streamTunnelResponse(ctx echo.Context, resp *http.Response) error {
	ctx.Response().WriteHeader(resp.StatusCode)
	// The first tunnel frame already contains the upstream status and headers.
	// Flush them before waiting for a body frame so idle SSE streams transition
	// the browser's EventSource from CONNECTING to OPEN immediately.
	ctx.Response().Flush()
	buffer := make([]byte, 64*1024)
	for {
		n, err := resp.Body.Read(buffer)
		if n > 0 {
			if _, writeErr := ctx.Response().Write(buffer[:n]); writeErr != nil {
				return writeErr
			}
			ctx.Response().Flush()
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func (c *SessionController) cleanupRemoteProvisionRequest(ctx context.Context, sessionID string) {
	if cleaner, ok := c.sessionCreator.(interface {
		DeleteProvisionRequest(context.Context, string) error
	}); ok {
		if err := cleaner.DeleteProvisionRequest(ctx, sessionID); err != nil {
			log.Printf("[REMOTE_DELETE] Warning: failed to delete provision request for %s: %v", sessionID, err)
		}
	}
	if cleaner, ok := c.sessionCreator.(interface {
		DeleteSessionPoolAllocation(context.Context, string) error
	}); ok {
		if err := cleaner.DeleteSessionPoolAllocation(ctx, sessionID); err != nil {
			log.Printf("[REMOTE_DELETE] Warning: failed to delete session pool allocation for %s: %v", sessionID, err)
		}
	}
}

func (c *SessionController) cleanupSessionConfiguration(ctx context.Context, sessionID string) {
	if c.slackPosting != nil {
		c.slackPosting.deleteGrant(ctx, sessionID)
	}
	store, ok := c.sessionRunnerStore.(sessionConfigurationDeleter)
	if !ok {
		return
	}
	if err := store.DeleteConfiguration(ctx, sessionID); err != nil {
		log.Printf("Warning: failed to delete session configuration for %s: %v", sessionID, err)
	}
}

// captureFirstMessage captures the first message content for session description
func (c *SessionController) captureFirstMessage(ctx echo.Context, session entities.Session) {
	// Skip if description already exists
	if session.Tags() != nil {
		if _, exists := session.Tags()["description"]; exists {
			return
		}
	}

	body, err := io.ReadAll(ctx.Request().Body)
	if err != nil {
		return
	}

	// Restore the request body for further processing
	ctx.Request().Body = io.NopCloser(bytes.NewBuffer(body))

	var messageReq map[string]interface{}
	if err := json.Unmarshal(body, &messageReq); err != nil {
		return
	}
}

// updateSessionTimestamp updates the session's updated_at and last_message_at timestamps.
// Called on every POST /message request routed through the proxy.
func (c *SessionController) updateSessionTimestamp(ctx echo.Context, session entities.Session) {
	toucher, ok := c.getSessionManager().(repositories.SessionToucher)
	if !ok {
		return
	}
	now := time.Now()
	go func() {
		updateCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := toucher.TouchSession(updateCtx, session.ID(), now); err != nil {
			log.Printf("[SESSION] Failed to update activity timestamp for session %s: %v", session.ID(), err)
		}
	}()
}

// filterHiddenSessions removes sessions tagged with hidden=true from the list.
func filterHiddenSessions(sessions []entities.Session) []entities.Session {
	result := make([]entities.Session, 0, len(sessions))
	for _, s := range sessions {
		if s.Tags()["hidden"] != "true" {
			result = append(result, s)
		}
	}
	return result
}

// setCORSHeaders sets CORS headers for all session management endpoints
func (c *SessionController) setCORSHeaders(ctx echo.Context) {
	ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")
	ctx.Response().Header().Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, PATCH, POST, DELETE, OPTIONS")
	ctx.Response().Header().Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Forwarded-For, X-Forwarded-Proto, X-Forwarded-Host, X-API-Key")
	ctx.Response().Header().Set("Access-Control-Allow-Credentials", "true")
	ctx.Response().Header().Set("Access-Control-Max-Age", "86400")
}

// mergeSessionParams merges base (profile) params with override (request) params.
// For each field: if the override field is the zero value, the base value is used.
func mergeSessionParams(base, override *entities.SessionParams) *entities.SessionParams {
	merged := *base // start from profile defaults
	if override.Pool != "" {
		merged.Pool = override.Pool
	}
	if override.ResumeFrom != "" {
		merged.ResumeFrom = override.ResumeFrom
	}
	if override.Message != "" {
		merged.Message = override.Message
	}
	if override.GithubToken != "" {
		merged.GithubToken = override.GithubToken
	}
	if override.ConnectionID != "" {
		merged.ConnectionID = override.ConnectionID
	}
	if override.AgentType != "" {
		merged.AgentType = override.AgentType
	}
	if override.Model != "" {
		merged.Model = override.Model
	}
	if len(override.ModelOptions) > 0 {
		merged.ModelOptions = append([]string(nil), override.ModelOptions...)
	}
	if override.Slack != nil {
		merged.Slack = override.Slack
	}
	if override.Oneshot {
		merged.Oneshot = override.Oneshot
	}
	if override.InitialMessageWaitSecond != nil {
		merged.InitialMessageWaitSecond = override.InitialMessageWaitSecond
	}
	if override.ManagerID != "" {
		merged.ManagerID = override.ManagerID
	}
	if override.RepoFullName != "" {
		merged.RepoFullName = override.RepoFullName
	}
	if override.Sandbox != nil {
		merged.Sandbox = override.Sandbox
	}
	if override.Docker != nil {
		merged.Docker = override.Docker
	}
	if override.AuthProxy != nil {
		merged.AuthProxy = override.AuthProxy
	}
	if override.SessionTTL != "" {
		merged.SessionTTL = override.SessionTTL
	}
	if len(override.UnsyncedFilePaths) > 0 {
		merged.UnsyncedFilePaths = append([]string(nil), override.UnsyncedFilePaths...)
	}
	if override.CodexAuthMode != "" {
		merged.CodexAuthMode = override.CodexAuthMode
	}
	if override.ClaudeAuthMode != "" {
		merged.ClaudeAuthMode = override.ClaudeAuthMode
	}
	if override.CredentialSource != "" {
		merged.CredentialSource = override.CredentialSource
	}
	merged.Storages = mergeStorageAttachments(base.Storages, override.Storages)
	return &merged
}

// mergeStorageAttachments keeps profile ordering, replaces matching mount paths
// with explicit request entries, and appends request-only entries.
func mergeStorageAttachments(base, override []entities.StorageAttachment) []entities.StorageAttachment {
	if len(override) == 0 {
		return append([]entities.StorageAttachment(nil), base...)
	}
	overrides := make(map[string]entities.StorageAttachment, len(override))
	for _, attachment := range override {
		overrides[filepath.Clean(attachment.MountPath)] = attachment
	}
	result := make([]entities.StorageAttachment, 0, len(base)+len(override))
	seen := make(map[string]struct{}, len(base)+len(override))
	for _, attachment := range base {
		key := filepath.Clean(attachment.MountPath)
		if replacement, ok := overrides[key]; ok {
			attachment = replacement
		}
		result = append(result, attachment)
		seen[key] = struct{}{}
	}
	for _, attachment := range override {
		key := filepath.Clean(attachment.MountPath)
		if _, ok := seen[key]; ok {
			continue
		}
		result = append(result, attachment)
		seen[key] = struct{}{}
	}
	return result
}

func applyProfileSandboxDefaults(cfg entities.SessionProfileConfig, params *entities.SessionParams) {
	if params == nil {
		return
	}
	if cfg.SandboxPolicyID() != "" {
		if params.Sandbox == nil {
			params.Sandbox = &entities.SandboxParams{Enabled: true, PolicyID: cfg.SandboxPolicyID()}
		} else if params.Sandbox.PolicyID == "" {
			params.Sandbox.Enabled = true
			params.Sandbox.PolicyID = cfg.SandboxPolicyID()
		}
		return
	}
	if params.Sandbox == nil {
		params.Sandbox = &entities.SandboxParams{Enabled: true, CountMode: true}
	} else if params.Sandbox.PolicyID == "" {
		params.Sandbox.Enabled = true
		params.Sandbox.CountMode = true
	}
}

// SandboxDomainsResponse is the JSON body returned by GET /sessions/:sessionId/sandbox-domains.
type SandboxDomainsResponse struct {
	Allowed []string                            `json:"allowed"`
	Denied  []string                            `json:"denied"`
	Sandbox *repositories.SessionSandboxRuntime `json:"sandbox,omitempty"`
}

// GetSessionSandboxDomains handles GET /sessions/:sessionId/sandbox-domains.
// It forwards the request to the session's agent-provisioner /sandbox-domains endpoint,
// which in turn queries the network filter control server (127.0.0.1:3129/domains).
// Returns 404 when the session does not exist, 503 when the network filter is unavailable.
func (c *SessionController) GetSessionSandboxDomains(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")

	session := c.getSessionManager().GetSession(sessionID)
	if session == nil {
		return c.getRoutedSessionSandboxDomains(ctx, sessionID)
	}

	requestCtx := ctx.Request().Context()
	grant, ok := auth.AuthorizeSessionSandboxDomainsRead(requestCtx, sessionSandboxDomainTarget(session))
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
	}

	reader, ok := c.getSessionManager().(repositories.SessionSandboxDomainReader)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "Sandbox domains not available for this session type")
	}
	runtimeCtx, ok := grant.RuntimeRead(requestCtx, sessionSandboxDomainTarget(session))
	if !ok || !auth.SandboxDomainRuntimeReadAuthorized(runtimeCtx, sessionID) {
		return echo.NewHTTPError(http.StatusConflict, "Session changed before domain read")
	}
	domains, err := reader.GetSessionSandboxDomains(runtimeCtx, sessionID)
	if err != nil {
		log.Printf("[SESSION] Failed to fetch sandbox domains for %s: %v", sessionID, err)
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Network filter not available")
	}
	current := c.getSessionManager().GetSession(sessionID)
	if current == nil || !grant.Matches(requestCtx, sessionSandboxDomainTarget(current)) {
		return echo.NewHTTPError(http.StatusConflict, "Session changed during domain read")
	}
	response := SandboxDomainsResponse{Allowed: domains.Allowed, Denied: domains.Denied}
	if provider, ok := session.(repositories.SessionSandboxRuntimeProvider); ok {
		if sandbox, known := provider.SandboxRuntime(); known {
			response.Sandbox = &sandbox
		}
	}
	return ctx.JSON(http.StatusOK, response)
}

func sessionSandboxDomainTarget(session entities.Session) auth.SandboxDomainTarget {
	return auth.SandboxDomainSessionTarget(session)
}

func routedSandboxDomainTarget(route *repositories.SessionRoute) auth.SandboxDomainTarget {
	return auth.SandboxDomainTarget{
		ID: route.SessionID, Owner: route.UserID, Scope: route.Scope, Team: route.TeamID, CreatedAt: route.StartedAt,
		Runtime: route.ManagerID + "/" + route.RemoteSessionID, RuntimeGeneration: route.Generation,
	}
}

func (c *SessionController) getRoutedSessionSandboxDomains(ctx echo.Context, sessionID string) error {
	if c.sessionRouteRepo == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}
	route, err := c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Session route not available").SetInternal(err)
	}
	if route == nil || route.ManagerID == "" || route.RemoteSessionID == "" {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}
	requestCtx := ctx.Request().Context()
	grant, ok := auth.AuthorizeSessionSandboxDomainsRead(requestCtx, routedSandboxDomainTarget(route))
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to access this session")
	}
	if route.SessionID != sessionID || !grant.Matches(requestCtx, routedSandboxDomainTarget(route)) {
		return echo.NewHTTPError(http.StatusConflict, "Session route changed before domain read")
	}
	if route.Transport != repositories.SessionRouteTransportDirectRuntime || route.Generation <= 0 || c.esmControlTunnel == nil || !c.esmControlTunnel.IsConnected(requestCtx, route.SessionID) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Network filter not available")
	}
	req, err := esmcontrol.NewSandboxDomainsRequest(requestCtx, route.SessionID, route.RemoteSessionID, route.Generation)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to build sandbox domain request").SetInternal(err)
	}
	resp, err := c.esmControlTunnel.Do(requestCtx, route.SessionID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Network filter not available").SetInternal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Network filter not available")
	}
	var domains repositories.SandboxDomains
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&domains); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Network filter not available").SetInternal(err)
	}
	current, err := c.sessionRouteRepo.Get(requestCtx, sessionID)
	if err != nil || current == nil || !grant.Matches(requestCtx, routedSandboxDomainTarget(current)) {
		return echo.NewHTTPError(http.StatusConflict, "Session route changed during domain read")
	}
	response := SandboxDomainsResponse{Allowed: domains.Allowed, Denied: domains.Denied, Sandbox: route.Sandbox}
	if response.Allowed == nil {
		response.Allowed = []string{}
	}
	if response.Denied == nil {
		response.Denied = []string{}
	}
	return ctx.JSON(http.StatusOK, response)
}

// resolveSessionProfile returns the session profile to apply for a session creation request.
// If profileID is set, it fetches that profile directly.
// Otherwise it searches for a selector_tags match before falling back to the settings default,
// then the legacy profile-level default flag.
func (c *SessionController) resolveSessionProfile(
	ctx context.Context,
	profileID string,
	profileVersion int,
	userID string,
	scope entities.ResourceScope,
	teamID string,
	tags map[string]string,
	authzCtx *auth.AuthorizationContext,
) (*entities.SessionProfile, string, error) {
	if profileID != "" {
		var profile *entities.SessionProfile
		var err error
		if profileVersion > 0 {
			versionRepo, ok := c.sessionProfileRepo.(repositories.SessionProfileVersionRepository)
			if !ok {
				return nil, "", echo.NewHTTPError(http.StatusNotImplemented, "session profile versions are unavailable")
			}
			profile, err = versionRepo.GetVersion(ctx, profileID, profileVersion)
		} else {
			profile, err = c.sessionProfileRepo.Get(ctx, profileID)
		}
		if err != nil {
			log.Printf("[SESSION] Warning: could not resolve session_profile_id %q: %v", profileID, err)
			if _, ok := err.(entities.ErrSessionProfileNotFound); ok {
				return nil, "", echo.NewHTTPError(http.StatusNotFound, err.Error())
			}
			return nil, "", echo.NewHTTPError(http.StatusInternalServerError, "failed to resolve session profile")
		}
		if !c.canUseSessionProfile(authzCtx, profile, scope, teamID) {
			return nil, "", echo.NewHTTPError(
				http.StatusForbidden,
				entities.ErrSessionProfileAccessDenied{ID: profile.ID()}.Error(),
			)
		}
		if profile.Scope() == entities.ScopeTeam && scope == entities.ScopeUser {
			enabledProfiles, enabledErr := listEnabledTeamSessionProfiles(ctx, c.sessionProfileRepo, c.settingsRepo, userID, authzCtx.TeamScope.Teams)
			if enabledErr != nil {
				return nil, "", echo.NewHTTPError(http.StatusInternalServerError, "failed to resolve enabled team profiles")
			}
			enabled := false
			for _, candidate := range enabledProfiles {
				enabled = enabled || candidate.ID() == profile.ID()
			}
			if !enabled {
				return nil, "", echo.NewHTTPError(http.StatusForbidden, entities.ErrSessionProfileAccessDenied{ID: profile.ID()}.Error())
			}
		}
		return profile, "explicit_profile_selected", nil
	}

	filter := repositories.SessionProfileFilter{
		UserID: userID,
		Scope:  scope,
	}
	if scope == entities.ScopeTeam {
		filter.TeamID = teamID
	}
	profiles, err := c.sessionProfileRepo.List(ctx, filter)
	if err != nil {
		log.Printf("[SESSION] Warning: could not list session profiles for default lookup: %v", err)
		return nil, "profile_list_unavailable", nil
	}
	if scope == entities.ScopeUser {
		var userTeamIDs []string
		if authzCtx != nil {
			userTeamIDs = authzCtx.TeamScope.Teams
		}
		teamProfiles, teamErr := listEnabledTeamSessionProfiles(ctx, c.sessionProfileRepo, c.settingsRepo, userID, userTeamIDs)
		if teamErr != nil {
			log.Printf("[SESSION] Warning: could not list enabled team profiles: %v", teamErr)
			return nil, "profile_list_unavailable", nil
		}
		profiles = append(profiles, teamProfiles...)
	}
	if profile := selectSessionProfileByTags(profiles, tags); profile != nil {
		log.Printf("[SESSION] Applying tag-selected session profile %q (%s) for user %s", profile.ID(), profile.Name(), userID)
		return profile, "most_specific_selector_tags_match", nil
	}
	if profile := c.resolveSettingsDefaultSessionProfile(ctx, userID, scope, teamID, profiles, authzCtx); profile != nil {
		log.Printf("[SESSION] Applying settings default session profile %q (%s) for user %s", profile.ID(), profile.Name(), userID)
		return profile, "settings_default_selected", nil
	}
	for _, p := range profiles {
		if p.IsDefault() {
			log.Printf("[SESSION] Applying default session profile %q (%s) for user %s", p.ID(), p.Name(), userID)
			return p, "legacy_default_selected", nil
		}
	}
	return nil, "no_matching_or_default_profile", nil
}

func (c *SessionController) canUseSessionProfile(
	authzCtx *auth.AuthorizationContext,
	profile *entities.SessionProfile,
	requestedScope entities.ResourceScope,
	requestedTeamID string,
) bool {
	if authzCtx == nil || profile == nil {
		return false
	}
	switch profile.Scope() {
	case entities.ScopeUser:
		return requestedScope == entities.ScopeUser && authzCtx.CanAccessResource(profile.UserID(), string(profile.Scope()), profile.TeamID())
	case entities.ScopeTeam:
		if requestedScope == entities.ScopeTeam {
			return authzscope.Allows(authzscope.TeamScope(profile.TeamID()), authzscope.TeamScope(requestedTeamID)) && authzCtx.CanAccessTeam(profile.TeamID())
		}
		return requestedScope == entities.ScopeUser && authzCtx.CanAccessTeam(profile.TeamID())
	default:
		return false
	}
}

func sessionProfileResolutionHTTPError(err error) error {
	var notFound entities.ErrSessionProfileNotFound
	if errors.As(err, &notFound) {
		return echo.NewHTTPError(http.StatusNotFound, notFound.Error())
	}
	var invalid entities.ErrInvalidSessionProfile
	if errors.As(err, &invalid) {
		return echo.NewHTTPError(http.StatusUnprocessableEntity, invalid.Error())
	}
	var accessDenied entities.ErrSessionProfileAccessDenied
	if errors.As(err, &accessDenied) {
		return echo.NewHTTPError(http.StatusForbidden, err.Error())
	}
	return echo.NewHTTPError(http.StatusInternalServerError, "failed to resolve session profile")
}

func (c *SessionController) resolveSettingsDefaultSessionProfile(
	ctx context.Context,
	userID string,
	scope entities.ResourceScope,
	teamID string,
	profiles []*entities.SessionProfile,
	authzCtx *auth.AuthorizationContext,
) *entities.SessionProfile {
	if c.settingsRepo == nil {
		return nil
	}
	settingsName := userID
	if scope == entities.ScopeTeam && teamID != "" {
		settingsName = teamID
	}
	settings, err := c.settingsRepo.FindByName(settingsaccess.Launch(ctx, settingsName), settingsName)
	if err != nil || settings == nil || settings.DefaultSessionProfileID() == "" {
		return nil
	}
	defaultID := settings.DefaultSessionProfileID()
	for _, p := range profiles {
		if p.ID() == defaultID {
			return p
		}
	}
	profile, err := c.sessionProfileRepo.Get(ctx, defaultID)
	if err != nil {
		log.Printf("[SESSION] Warning: could not resolve default_session_profile_id %q from settings %q: %v", defaultID, settingsName, err)
		return nil
	}
	if !c.canUseSessionProfile(authzCtx, profile, scope, teamID) {
		log.Printf("[SESSION] Warning: default session profile %q is not accessible from settings %q", defaultID, settingsName)
		return nil
	}
	return profile
}

func selectSessionProfileByTags(profiles []*entities.SessionProfile, tags map[string]string) *entities.SessionProfile {
	var matches []*entities.SessionProfile
	for _, p := range profiles {
		if p.MatchesSelectorTags(tags) {
			matches = append(matches, p)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].SelectorSpecificity() != matches[j].SelectorSpecificity() {
			return matches[i].SelectorSpecificity() > matches[j].SelectorSpecificity()
		}
		if matches[i].IsDefault() != matches[j].IsDefault() {
			return matches[i].IsDefault()
		}
		if matches[i].Name() != matches[j].Name() {
			return matches[i].Name() < matches[j].Name()
		}
		return matches[i].ID() < matches[j].ID()
	})
	return matches[0]
}

func applySessionProfile(
	startReq *entities.StartRequest,
	profile *entities.SessionProfile,
	cfg entities.SessionProfileConfig,
	explicitSandbox,
	explicitDocker bool,
) {
	// Resolve session profile: merge profile config into startReq fields.
	// When SessionProfileID is set, use that profile. Otherwise fall back to the
	// user/team's default profile. The profile is the base; explicit request fields override.
	if profile != nil {
		if startReq.Tags == nil {
			startReq.Tags = make(map[string]string)
		}
		startReq.Tags["session_profile_id"] = profile.ID()
		startReq.Tags["session_profile_version"] = strconv.Itoa(profile.Version())
		startReq.ResolvedSessionProfileID = profile.ID()
		startReq.ResolvedSessionProfileVersion = profile.Version()
		startReq.ProfileMCPServers = cfg.MCPServers()
		startReq.ProfileSkills = cfg.Skills()
		startReq.ProfileGitHubRepositories = cfg.GitHubRepositories()
		for _, repository := range cfg.ProfileRepositories() {
			startReq.ProfileRepositories = append(startReq.ProfileRepositories, sessionsettings.RepositoryConfig{
				FullName: repository.Repository, CloneDir: repository.Path, Branch: repository.Branch,
			})
		}
		startReq.ProfileCommandWrapper = cfg.CommandWrapperTemplate()
		startReq.ProfileSystemPrompt = cfg.SystemPrompt()
		startReq.ProfilePolicyYAML = cfg.PolicyYAML()
		startReq.ProfileAuthorizedTeamIDs = cfg.AuthorizedTeamIDs()
		startReq.ProfileAPITokenRoles = cfg.APITokenRoles()
		startReq.ProfileSecretIDs = cfg.SecretIDs()
		startReq.ProfileSecretReferences = cfg.ResolvedSecretReferences()
		startReq.SettingsTeamID = cfg.SettingsTeamID()
		if profile.Scope() == entities.ScopeTeam && startReq.Scope != entities.ScopeTeam && startReq.SettingsTeamID == "" {
			startReq.SettingsTeamID = profile.TeamID()
		}
		if profileFiles := cfg.ProfileFiles(); len(profileFiles) > 0 {
			startReq.ProfileFiles = make([]sessionsettings.ManagedFile, len(profileFiles))
			for i, file := range profileFiles {
				startReq.ProfileFiles[i] = sessionsettings.ManagedFile{
					Path:        file.Path,
					Content:     file.Content,
					Permissions: file.Permissions,
				}
			}
		}

		// Keep profile environment separate so it can override team/user
		// settings without overriding explicit request keys.
		if len(cfg.Environment()) > 0 {
			startReq.ProfileEnvironment = make(map[string]string, len(cfg.Environment()))
			for k, v := range cfg.Environment() {
				startReq.ProfileEnvironment[k] = v
			}
		}
		// Tags: profile is base, request keys override
		if len(cfg.Tags()) > 0 {
			if _, supplied := startReq.Tags[sessionrunnercore.WorkloadIdentityTag]; !supplied && profile.Scope() == entities.ScopeTeam {
				if _, inherited := cfg.Tags()[sessionrunnercore.WorkloadIdentityTag]; inherited {
					startReq.WorkloadIdentityTeamID = profile.TeamID()
				}
			}
			merged := make(map[string]string, len(cfg.Tags()))
			for k, v := range cfg.Tags() {
				merged[k] = v
			}
			for k, v := range startReq.Tags {
				merged[k] = v
			}
			startReq.Tags = merged
		}

		// Params: profile is base, request fields override per-field
		if cfg.Params() != nil {
			codexAuthModeExplicit := startReq.Params != nil && startReq.Params.CodexAuthMode != ""
			claudeAuthModeExplicit := startReq.Params != nil && startReq.Params.ClaudeAuthMode != ""
			if startReq.Params == nil {
				startReq.Params = cfg.Params()
			} else {
				startReq.Params = mergeSessionParams(cfg.Params(), startReq.Params)
			}
			startReq.ProfileCodexAuthMode = !codexAuthModeExplicit && cfg.Params().CodexAuthMode != ""
			startReq.ProfileClaudeAuthMode = !claudeAuthModeExplicit && cfg.Params().ClaudeAuthMode != ""
		}
		if cfg.Pool() != "" {
			if startReq.Params == nil {
				startReq.Params = &entities.SessionParams{}
			}
			if startReq.Params.Pool == "" {
				startReq.Params.Pool = cfg.Pool()
			}
		}
		if containsAllocatorSelector(startReq.Tags) {
			removeImplicitAllocatorCapabilities(startReq.Params, explicitSandbox, explicitDocker)
		}

		// SandboxPolicyID: apply profile's policy when request does not already specify one.
		if startReq.Params == nil {
			startReq.Params = &entities.SessionParams{}
		}
		// Native allocator sessions intentionally do not support sandboxing.
		// Do not let a profile's implicit sandbox default turn an otherwise valid
		// allocator.* request into an unsupported-capability request. An explicit
		// sandbox in the request remains intact and is rejected by the allocator
		// selection layer.
		if !containsAllocatorSelector(startReq.Tags) {
			applyProfileSandboxDefaults(cfg, startReq.Params)
		}

		// SessionTTL: apply profile's TTL when request does not already specify one.
		if cfg.SessionTTL() != "" {
			if startReq.Params == nil {
				startReq.Params = &entities.SessionParams{}
			}
			if startReq.Params.SessionTTL == "" {
				startReq.Params.SessionTTL = cfg.SessionTTL()
			}
		}
		if len(cfg.UnsyncedFilePaths()) > 0 {
			if startReq.Params == nil {
				startReq.Params = &entities.SessionParams{}
			}
			if len(startReq.Params.UnsyncedFilePaths) == 0 {
				startReq.Params.UnsyncedFilePaths = cfg.UnsyncedFilePaths()
			}
		}
		applyProfileSessionState(startReq, cfg.SessionState())
		startReq.AutonomousLaunch = startReq.AutonomousLaunch || startReq.Params.Oneshot
		startReq.ProfileACPCapabilities = cfg.ACPCapabilities().ForLaunch(startReq.AutonomousLaunch)
	}
}

func authorizationTeamIDs(authzCtx *auth.AuthorizationContext) []string {
	if authzCtx == nil {
		return nil
	}
	return authzCtx.TeamScope.Teams
}

func applyProfileSessionState(startReq *entities.StartRequest, state *entities.SessionStateConfig) {
	if state == nil || !state.Enabled || state.StorageID == "" {
		return
	}
	if startReq.Params == nil {
		startReq.Params = &entities.SessionParams{}
	}
	componentEnabled := func(value string) bool {
		for _, component := range state.Components {
			if component == value {
				return true
			}
		}
		return false
	}
	agentEnabled := func(value string) bool {
		for _, agent := range state.Agents {
			if agent == value {
				return true
			}
		}
		return false
	}
	appendManaged := func(storagePath, mountPath string) {
		startReq.Params.Storages = append(startReq.Params.Storages, entities.StorageAttachment{
			StorageID: state.StorageID, StoragePath: storagePath, MountPath: mountPath, Managed: true,
		})
	}
	if componentEnabled("agent_state") {
		agent := sessionStateAgent(startReq.Params.AgentType)
		// Codex keeps its resume index in SQLite. File-by-file object storage
		// synchronization cannot preserve a consistent database/WAL generation,
		// so persisted legacy profiles must not create a managed Codex mount.
		if agent == "" || agent == "claude" {
			if agentEnabled("claude") {
				appendManaged("session-state/claude", "/home/agentapi/.claude")
			}
		}
	}
	if componentEnabled("workspace") {
		appendManaged("workspace", "/home/agentapi/workdir")
	}
}

func (c *SessionController) routeCurrent(ctx context.Context, r *repositories.SessionRoute) bool {
	if r == nil || r.SessionID == "" || c.sessionRouteRepo == nil || ctx.Err() != nil {
		return false
	}
	current, err := freshSessionRoute(ctx, c.sessionRouteRepo, r.SessionID)
	return sameSessionRoute(current, r, err)
}
func (c *SessionController) runtimeRouteCurrent(ctx echo.Context, r *repositories.SessionRoute) bool {
	if _, shared := ctx.Get(runtimeGrantKey).(auth.ShareRuntimeGrant); shared {
		current, err := getSharedSessionRoute(ctx, c.sessionRouteRepo, r.SessionID)
		return sameSessionRoute(current, r, err)
	}
	return c.routeCurrent(ctx.Request().Context(), r)
}
func sameSessionRoute(current, r *repositories.SessionRoute, err error) bool {
	return err == nil && current != nil && current.SessionID == r.SessionID && current.UserID == r.UserID && current.TeamID == r.TeamID && current.Scope == r.Scope && current.RemoteSessionID == r.RemoteSessionID && current.ManagerID == r.ManagerID && current.Pool == r.Pool && current.Generation == r.Generation && current.AllocationID == r.AllocationID && current.RuntimeTokenHash == r.RuntimeTokenHash && current.StartedAt.Equal(r.StartedAt) && current.DeletionRequestID == "" && current.Status != "terminated"
}

// Delete the revision that was authorized, including after a queued manager ACK.
func (c *SessionController) deleteExpectedRoute(ctx context.Context, route *repositories.SessionRoute) error {
	if store, ok := c.sessionRouteRepo.(interface {
		DeleteRunnerRoute(context.Context, *repositories.SessionRoute) error
	}); ok {
		return store.DeleteRunnerRoute(ctx, route)
	}
	return c.sessionRouteRepo.Delete(ctx, route.SessionID)
}
