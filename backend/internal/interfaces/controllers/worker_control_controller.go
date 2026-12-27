package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/sessionttl"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/slackidentity"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"github.com/takutakahashi/agentapi-proxy/pkg/notification"
	"golang.org/x/sync/errgroup"
)

// WorkerControlController is the deliberately small API surface available to
// background workers. Its credential is not accepted by provisioner or
// session-manager endpoints.
type WorkerControlController struct {
	manager           repositories.SessionManager
	token             string
	slackToken        string
	executionTokenKey string
	teams             workerTeamEnsurer
	routes            repositories.SessionRouteRepository
	leaseNamespace    string
	leases            schedule.LeaseClient
	scheduleManager   schedule.Manager
	sessionDeleter    func(echo.Context) error
	allocationCleaner func(context.Context, string) error
	slackBots         repositories.SlackBotRepository
	slackConnection   slackbot.Connection
	slackTokens       workerSlackTokenResolver
	settings          repositories.SettingsRepository
	profiles          repositories.SessionProfileRepository
	sessionTTLDeletes sessionttl.Repository
	managedSlack      managedSlackWorkspaceRegistrar
	esmControlTunnel  ESMControlTunnel
	deliveries        repositories.DeliveryRepository
}

func (wc *WorkerControlController) WithDeliveryRepository(repo repositories.DeliveryRepository) *WorkerControlController {
	wc.deliveries = repo
	return wc
}

func (wc *WorkerControlController) WithESMControlTunnel(tunnel ESMControlTunnel) *WorkerControlController {
	wc.esmControlTunnel = tunnel
	return wc
}

type managedSlackWorkspaceRegistrar interface {
	ManagedSlackWorkspaceID(context.Context) (string, error)
	RegisterManagedSlackWorkspace(context.Context, string) error
}

func (wc *WorkerControlController) WithManagedSlackWorkspaceRegistrar(registrar managedSlackWorkspaceRegistrar) *WorkerControlController {
	wc.managedSlack = registrar
	return wc
}

func (wc *WorkerControlController) WithSettingsRepository(repo repositories.SettingsRepository) *WorkerControlController {
	wc.settings = repo
	return wc
}

func (wc *WorkerControlController) WithSessionProfileRepository(repo repositories.SessionProfileRepository) *WorkerControlController {
	wc.profiles = repo
	return wc
}

type workerSlackTokenResolver interface {
	GetSettingsSecretValue(context.Context, string, string, string) (string, error)
	GetBotToken(context.Context, string, string) (string, error)
}

func (wc *WorkerControlController) WithSlackBots(repo repositories.SlackBotRepository, tokens workerSlackTokenResolver) *WorkerControlController {
	wc.slackBots, wc.slackTokens = repo, tokens
	return wc
}

// WithSlackWorkerToken enables the isolated Slack worker surface. This token is
// deliberately not accepted by Authenticate and therefore cannot reach generic
// worker-control operations.
func (wc *WorkerControlController) WithSlackWorkerToken(token string) *WorkerControlController {
	wc.slackToken = token
	return wc
}

func (wc *WorkerControlController) AuthenticateSlack(next echo.HandlerFunc) echo.HandlerFunc {
	return wc.credentials().Slack(next)
}

func (wc *WorkerControlController) RegisterManagedSlackWorkspace(c echo.Context) error {
	if p, ok := serviceauth.FromContext(c.Request().Context()); !ok || p.Kind() != serviceauth.SlackWorker {
		return echo.ErrForbidden
	}
	if wc.managedSlack == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := c.Bind(&req); err != nil || !slackIdentifierPattern.MatchString(strings.TrimSpace(req.WorkspaceID)) {
		return echo.NewHTTPError(http.StatusBadRequest, "valid workspace_id is required")
	}
	if _, ok := auth.AuthorizeManagedWorkspace[auth.ManagedWorkspaceRegister](c.Request().Context(), auth.ManagedWorkspaceTarget{Workspace: strings.TrimSpace(req.WorkspaceID)}); !ok {
		return echo.ErrForbidden
	}
	if err := wc.managedSlack.RegisterManagedSlackWorkspace(c.Request().Context(), strings.TrimSpace(req.WorkspaceID)); err != nil {
		if errors.Is(err, notification.ErrManagedSlackWorkspaceConflict) {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to register managed Slack workspace")
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) credentials() serviceauth.Workers {
	return serviceauth.NewWorkers(wc.token, wc.slackToken)
}

func (wc *WorkerControlController) ListSlackBots(c echo.Context) error {
	p, authenticated := serviceauth.FromContext(c.Request().Context())
	if !authenticated || (p.Kind() != serviceauth.Worker && p.Kind() != serviceauth.SlackWorker) {
		return c.NoContent(http.StatusForbidden)
	}
	repo, ok := wc.slackBots.(repositories.SlackBotInternalRepository)
	if !ok {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	bots, err := repo.ListAll(c.Request().Context())
	if err != nil {
		return c.JSON(http.StatusBadGateway, map[string]string{"error": "failed to list slackbots"})
	}
	result := make([]*slackbot.SlackBotResponse, 0, len(bots))
	for _, bot := range bots {
		if !bot.ValidOwner() || !p.Matches(c.Request().Context()) {
			return c.NoContent(http.StatusForbidden)
		}
		response := slackbot.ToResponse(bot)
		if p.Kind() == serviceauth.SlackWorker && bot.Scope() == entities.ScopeUser && len(bot.Teams()) > 0 {
			manager, _ := wc.scheduleManager.(*schedule.KubernetesManager)
			teams, ok := manager.SlackBotTeams(c.Request().Context(), bot)
			if !ok {
				continue
			}
			response.Teams = teams
		}
		if p.Kind() != serviceauth.SlackWorker {
			response.AllowedUserIDs = nil
			response.Secret = nil
			response.BotTokenSecretName = ""
			response.BotTokenSecretKey = ""
		}
		result = append(result, response)
	}
	return c.JSON(http.StatusOK, result)
}

func (wc *WorkerControlController) WithScheduleManager(manager schedule.Manager) *WorkerControlController {
	wc.scheduleManager = manager
	return wc
}

func (wc *WorkerControlController) WithSessionDeleter(deleter func(echo.Context) error) *WorkerControlController {
	wc.sessionDeleter = deleter
	return wc
}

func (wc *WorkerControlController) WithSessionPoolAllocationCleaner(cleaner func(context.Context, string) error) *WorkerControlController {
	wc.allocationCleaner = cleaner
	return wc
}

func (wc *WorkerControlController) WithSessionTTLDeletionRepository(repo sessionttl.Repository) *WorkerControlController {
	wc.sessionTTLDeletes = repo
	return wc
}

// Authenticate rejects requests before they reach any worker-control handler.
// Handler-level checks are intentionally retained as defense in depth.
func (wc *WorkerControlController) Authenticate(next echo.HandlerFunc) echo.HandlerFunc {
	if wc.manager == nil {
		return func(c echo.Context) error { return c.NoContent(http.StatusUnauthorized) }
	}
	return wc.credentials().Control(next)
}

type scheduleJob struct {
	LeaseExpiresUnix int64  `json:"lease_expires_unix"`
	ScheduleID       string `json:"schedule_id"`
	ExecutionID      string `json:"execution_id"`
	SessionID        string `json:"session_id"`
	ExecutionToken   string `json:"execution_token"`
}

func (wc *WorkerControlController) ClaimDueSchedules(c echo.Context) error {
	if !wc.authorized(c) || !workerPermit[claimSchedules](c).matches(c) || c.Param("id") != "" {
		return c.NoContent(http.StatusUnauthorized)
	}
	if wc.executionTokenKey == "" {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	if wc.scheduleManager == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	items, err := wc.claimScheduledJobs(c, workerPermit[claimSchedules](c))
	if err != nil {
		return c.JSON(http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
	jobs := make([]scheduleJob, 0, len(items))
	for _, item := range items {
		resolver, ok := wc.scheduleManager.(interface {
			ExecutionTeams(context.Context, *schedule.Schedule) ([]string, error)
		})
		if !ok {
			return echo.ErrServiceUnavailable
		}
		teams, err := resolver.ExecutionTeams(c.Request().Context(), item)
		if err != nil {
			continue
		}
		claims := executiontoken.ExecutionClaims{ScheduleID: item.ID, ExecutionID: item.PendingExecution.ExecutionID, SessionID: item.PendingExecution.SessionID, UserID: item.UserID, Scope: item.GetScope(), TeamID: item.TeamID, Teams: teams, ExpiresAt: item.PendingExecution.ExpiresAt.Unix()}
		token, err := executiontoken.SignExecutionToken([]byte(wc.executionTokenKey), claims)
		if err != nil {
			return err
		}
		jobs = append(jobs, scheduleJob{LeaseExpiresUnix: claims.ExpiresAt, ScheduleID: item.ID, ExecutionID: claims.ExecutionID, SessionID: claims.SessionID, ExecutionToken: token})
	}
	return c.JSON(http.StatusOK, map[string]any{"jobs": jobs})
}

func (wc *WorkerControlController) FinalizeSchedule(c echo.Context) error {
	if !wc.authorized(c) || !workerPermit[finalizeSchedule](c).matches(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	if wc.scheduleManager == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req struct {
		LeaseExpiresUnix int64  `json:"lease_expires_unix"`
		ExecutionID      string `json:"execution_id"`
		SessionID        string `json:"session_id"`
		Status           string `json:"status"`
		Error            string `json:"error"`
		SessionReused    bool   `json:"session_reused"`
		Retryable        bool   `json:"retryable"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if req.ExecutionID == "" || req.LeaseExpiresUnix <= 0 || (req.Status != "success" && req.Status != "failed") {
		return echo.NewHTTPError(http.StatusBadRequest, "execution_id, lease_expires_unix, and a valid status are required")
	}
	if req.Status == "success" && req.SessionID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "session_id is required for successful execution")
	}
	if req.Retryable && (req.Status != "failed" || req.SessionID == "") {
		return echo.NewHTTPError(http.StatusBadRequest, "retryable execution requires a failed status and session_id")
	}
	permit := workerPermit[finalizeSchedule](c)
	permit.execution, permit.session, permit.expires = req.ExecutionID, req.SessionID, req.LeaseExpiresUnix
	if req.SessionReused {
		item, err := wc.scheduleManager.Get(c.Request().Context(), c.Param("id"))
		if err != nil || item == nil || item.PendingExecution == nil || item.PendingExecution.ExecutionID != req.ExecutionID {
			return echo.ErrConflict
		}
		if item.PendingExecution.SessionID != req.SessionID {
			session := wc.manager.GetSession(req.SessionID)
			if !item.SessionConfig.ReuseSession || session == nil || session.Tags()["schedule_id"] != item.ID || session.Scope() != item.GetScope() || session.TeamID() != item.TeamID || (item.GetScope() == entities.ScopeUser && session.UserID() != item.UserID) {
				return echo.ErrConflict
			}
		}
	}
	record := schedule.ExecutionRecord{ExecutionID: req.ExecutionID, SessionID: req.SessionID, Status: req.Status, Error: req.Error, ExecutedAt: time.Now(), SessionReused: req.SessionReused, Retryable: req.Retryable}
	if err := wc.finalizeScheduledJob(c, permit, record); err != nil {
		return c.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

type workerTeamEnsurer interface {
	EnsureTeamServiceAccount(context.Context, string) error
	EnsurePersonalAPIKey(context.Context, string) error
}

type workerStockManager interface {
	CreateStockSession(context.Context, bool) error
	CountStockSessions(context.Context, bool) (int, error)
	PurgeStaleStockSessions(context.Context) error
}

type workerSessionLister interface {
	ListSessionsContext(context.Context, entities.SessionFilter) ([]entities.Session, error)
}

type workerSessionInfo struct {
	ID            string                 `json:"id"`
	UserID        string                 `json:"user_id"`
	Scope         entities.ResourceScope `json:"scope"`
	TeamID        string                 `json:"team_id"`
	Tags          map[string]string      `json:"tags"`
	Status        string                 `json:"status"`
	StatusMessage string                 `json:"status_message,omitempty"`
	StartedAt     time.Time              `json:"started_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	LastMessageAt time.Time              `json:"last_message_at"`
	SessionReused bool                   `json:"session_reused,omitempty"`
	Description   string                 `json:"description,omitempty"`
}

func workerSessionInfoFrom(session entities.Session) workerSessionInfo {
	tags := make(map[string]string, len(session.Tags())+1)
	for key, value := range session.Tags() {
		tags[key] = value
	}
	if provider, ok := session.(interface {
		Request() *entities.RunServerRequest
	}); ok && provider.Request() != nil {
		if provider.Request().SessionTTL != "" {
			tags["session_ttl"] = provider.Request().SessionTTL
		}
	}
	statusMessage := ""
	if provider, ok := session.(interface{ StatusMessage() string }); ok {
		statusMessage = provider.StatusMessage()
	}
	reused := false
	if aware, ok := session.(interface{ SessionReused() bool }); ok {
		reused = aware.SessionReused()
	}
	return workerSessionInfo{ID: session.ID(), UserID: session.UserID(), Scope: session.Scope(), TeamID: session.TeamID(), Tags: tags, Status: session.Status(), StatusMessage: statusMessage, StartedAt: session.StartedAt(), UpdatedAt: session.UpdatedAt(), LastMessageAt: session.LastMessageAt(), SessionReused: reused, Description: session.Description()}
}

func NewWorkerControlController(manager repositories.SessionManager, token string, executionTokenKey string, teams workerTeamEnsurer, routes repositories.SessionRouteRepository) *WorkerControlController {
	controller := &WorkerControlController{leaseNamespace: "default", manager: manager, token: token, executionTokenKey: executionTokenKey}
	controller.teams = teams
	controller.routes = routes
	return controller
}

func (wc *WorkerControlController) WithLeases(client schedule.LeaseClient) *WorkerControlController {
	wc.leases = client
	return wc
}

type workerLeaseRequest struct {
	Action     string `json:"action"`
	Identity   string `json:"identity"`
	DurationMS int64  `json:"duration_ms"`
}

func (wc *WorkerControlController) runtimeID(ctx context.Context, publicID string) string {
	if wc.routes == nil {
		return publicID
	}
	route, err := wc.routes.Get(ctx, publicID)
	if err == nil && route != nil && route.ManagerID == "" && route.RemoteSessionID != "" {
		return route.RemoteSessionID
	}
	return publicID
}

func (wc *WorkerControlController) authorized(c echo.Context) bool {
	return wc != nil && wc.manager != nil && wc.credentials().AcceptsControl(c.Request())
}

func (wc *WorkerControlController) slackBotForRequest(ctx context.Context, botID, workspaceID, memberID string) (*entities.SlackBot, error) {
	principal, ok := serviceauth.FromContext(ctx)
	if !ok {
		return nil, fmt.Errorf("slack worker required")
	}
	return wc.lookupSlackBot(ctx, slackBotLookup{principal, wc, botID, workspaceID, memberID})
}

const slackHomeBotIDPrefix = "slack-home:"

// resolveSlackHomeBotForRequest reconstructs the synthetic personal-DM bot
// from the verified Slack identity. Slack home bots are intentionally not
// persisted as SlackBot resources, so every API boundary that authorizes one
// must derive the same principal from Settings instead of looking it up in the
// SlackBot repository.
func resolveSlackHomeBotForRequest(ctx context.Context, repo repositories.SettingsRepository, botID, workspaceID, memberID string) (*entities.SlackBot, error) {
	settings, err := resolveSlackHomeSettingsForWorker(ctx, repo, workspaceID, memberID)
	if err != nil || botID != slackHomeBotIDPrefix+settings.Name() {
		return nil, fmt.Errorf("Slack home identity is not authorized")
	}
	bot := entities.NewSlackBot(botID, "Slack home", settings.Name())
	bot.SetAllowedEventTypes([]string{"message"})
	bot.SetAllowedUserIDs([]string{memberID})
	bot.SetPersonalFeaturesEnabled(true)
	return bot, nil
}

func resolveSlackHomeSettingsForWorker(ctx context.Context, repo repositories.SettingsRepository, workspaceID, memberID string) (*entities.Settings, error) {
	if repo == nil {
		return nil, fmt.Errorf("settings repository is required")
	}
	var owner string
	if bindings, ok := repo.(repositories.SlackIdentityBindingRepository); ok {
		resolved, err := bindings.ResolveVerifiedSlackIdentity(ctx, "managed", workspaceID, memberID)
		if err != nil {
			return nil, err
		}
		owner = resolved
	}
	if owner != "" {
		settings, err := repo.FindByName(settingsaccess.Slack(ctx, owner), owner)
		if err != nil || !validSlackHomeSettingsForWorker(settings, workspaceID, memberID) {
			return nil, fmt.Errorf("Slack home channel is disabled")
		}
		return settings, nil
	}
	all, err := repo.List(settingsaccess.HomeIndex(ctx))
	if err != nil {
		return nil, err
	}
	var matched *entities.Settings
	for _, settings := range all {
		if validSlackHomeSettingsForWorker(settings, workspaceID, memberID) {
			if matched != nil {
				return nil, fmt.Errorf("ambiguous Slack identity")
			}
			matched = settings
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("Slack home identity not found")
	}
	return matched, nil
}

func validSlackHomeSettingsForWorker(settings *entities.Settings, workspaceID, memberID string) bool {
	if settings == nil || !settings.SlackHomeChannelEnabled() || settings.SlackIdentity() == nil {
		return false
	}
	identity := settings.SlackIdentity()
	return identity.ConnectionID == "managed" && identity.Assurance == "dm_verified" && identity.WorkspaceID == workspaceID && identity.MemberID == memberID
}

func (wc *WorkerControlController) slackIdentityAllowed(ctx context.Context, bot *entities.SlackBot, workspaceID, memberID string) bool {
	if bot == nil {
		return false
	}
	if bot.SettingsSecretID() == "" && bot.BotTokenSecretName() == "" && bot.BotToken() == "" {
		if !workspaceAllowed[auth.ManagedWorkspaceDispatch](ctx, wc, auth.ManagedWorkspaceTarget{Workspace: workspaceID, Member: memberID, Bot: bot.ID()}) {
			return false
		}
	}
	return slackIdentityAllowed(ctx, wc.settings, bot, workspaceID, memberID)
}

// SlackCompleteIdentity accepts identity evidence only from the restricted
// Slack worker credential. member_id is taken from Slack's authenticated event.
func (wc *WorkerControlController) SlackCompleteIdentity(c echo.Context) error {
	if p, ok := serviceauth.FromContext(c.Request().Context()); !ok || p.Kind() != serviceauth.SlackWorker {
		return echo.ErrForbidden
	}
	if wc.settings == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req struct {
		ConnectionID string `json:"connection_id"`
		WorkspaceID  string `json:"workspace_id"`
		MemberID     string `json:"member_id"`
		ChannelType  string `json:"channel_type"`
		EventID      string `json:"event_id"`
		Code         string `json:"code"`
	}
	if c.Bind(&req) != nil || req.ChannelType != "im" || (req.ConnectionID != "" && req.ConnectionID != "managed") || !slackIdentifierPattern.MatchString(req.WorkspaceID) || !slackIdentifierPattern.MatchString(req.MemberID) || req.EventID == "" || req.Code == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "authenticated Slack DM evidence is required")
	}
	if !workspaceAllowed[auth.ManagedWorkspaceComplete](c.Request().Context(), wc, auth.ManagedWorkspaceTarget{Workspace: req.WorkspaceID, Member: req.MemberID, Event: req.EventID}) {
		return echo.ErrConflict
	}
	if _, err := slackidentity.Complete(c.Request().Context(), wc.settings, req.WorkspaceID, req.MemberID, req.Code); err != nil {
		// Never expose whether the code, CCPlant owner, or Slack identity caused
		// the rejection.
		return echo.NewHTTPError(http.StatusConflict, "Slack identity link could not be completed")
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) SlackResolveHome(c echo.Context) error {
	if p, ok := serviceauth.FromContext(c.Request().Context()); !ok || p.Kind() != serviceauth.SlackWorker {
		return echo.ErrForbidden
	}
	target := auth.ManagedWorkspaceTarget{Workspace: c.QueryParam("workspace_id"), Member: c.QueryParam("member_id")}
	if !workspaceAllowed[auth.ManagedWorkspaceHome](c.Request().Context(), wc, target) {
		return echo.ErrForbidden
	}
	settings, err := resolveSlackHomeSettingsForWorker(c.Request().Context(), wc.settings, c.QueryParam("workspace_id"), c.QueryParam("member_id"))
	if err != nil {
		return echo.NewHTTPError(http.StatusForbidden, "Slack home identity is not authorized")
	}
	if !workspaceAllowed[auth.ManagedWorkspaceHome](c.Request().Context(), wc, target) {
		return echo.ErrForbidden
	}
	return c.JSON(http.StatusOK, map[string]string{"owner": settings.Name()})
}

func slackIdentityAllowed(ctx context.Context, settingsRepo repositories.SettingsRepository, bot *entities.SlackBot, workspaceID, memberID string) bool {
	if bot == nil || workspaceID == "" || memberID == "" || !bot.IsUserIDAllowed(memberID) {
		return false
	}
	if !bot.PersonalFeaturesEnabled() {
		return true
	}
	if settingsRepo == nil {
		return false
	}
	settings, err := settingsRepo.FindByName(settingsaccess.Slack(ctx, bot.UserID()), bot.UserID())
	if err != nil || settings.SlackIdentity() == nil {
		return false
	}
	return slackidentity.ManagedMatches(ctx, settingsRepo, settings, workspaceID, memberID)
}

func (wc *WorkerControlController) slackSession(ctx context.Context, id string) (entities.Session, error) {
	session, err := wc.sessionForSlackCommand(ctx, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(session.Tags()["slackbot_id"]) == "" || session.Tags()["slack_delivery_transport"] != "worker-rpc-v1" {
		return nil, echo.NewHTTPError(http.StatusForbidden, "session is not assigned to Slack")
	}
	return session, nil
}

func sessionFromRoute(route *repositories.SessionRoute) entities.Session {
	tags := make(map[string]string, len(route.Tags)+1)
	for key, value := range route.Tags {
		tags[key] = value
	}
	description := route.Annotations.Description
	if description == "" {
		description = route.InitialMessage
	}
	if description != "" {
		tags["description"] = description
	}
	session := entities.NewProxySessionWithStatus(
		route.SessionID, route.UserID, entities.ResourceScope(route.Scope), route.TeamID,
		tags, route.StartedAt, route.Status,
	)
	return session
}

func (wc *WorkerControlController) sessionForSlackCommand(ctx context.Context, id string) (entities.Session, error) {
	session := wc.manager.GetSession(id)
	if wc.routes != nil {
		route, err := wc.routes.Get(ctx, id)
		if err != nil {
			return nil, echo.NewHTTPError(http.StatusInternalServerError, "session route lookup failed").SetInternal(err)
		}
		if route != nil {
			// The parent-owned route is authoritative for a Slack attachment. It
			// survives worker and execution-plane restarts.
			session = sessionFromRoute(route)
		}
	}
	if session == nil {
		return nil, echo.NewHTTPError(http.StatusNotFound, "session not found")
	}
	return session, nil
}

// ValidateSlackRelay fences an event stream to one exact Slack assignment.
func (wc *WorkerControlController) ValidateSlackRelay(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.SlackWorker, "ValidateSlackRelay"); !ok {
		return echo.ErrUnauthorized
	}
	session, err := wc.slackSession(c.Request().Context(), c.Param("sessionId"))
	if err != nil {
		return err
	}
	assignment := slackAssignmentRequest{
		SlackBotID: c.QueryParam("slackbot_id"), Channel: c.QueryParam("channel"), ThreadTS: c.QueryParam("thread_ts"),
		WorkspaceID: c.QueryParam("workspace_id"), MemberID: c.QueryParam("member_id"),
	}
	if err := wc.authorizeSlackAssignment(c.Request().Context(), session, assignment); err != nil {
		return err
	}
	g := c.Get(workerAuthorizedDeleteContextKey).(workerSessionGrant)
	g.relay = true
	c.Set(workerAuthorizedDeleteContextKey, g)
	return nil
}

type slackAssignmentRequest struct {
	SlackBotID, Channel, ThreadTS, WorkspaceID, MemberID string
}

func (r *slackAssignmentRequest) bind(values map[string]string) {
	r.SlackBotID, r.Channel, r.ThreadTS = values["slackbot_id"], values["channel"], values["thread_ts"]
	r.WorkspaceID, r.MemberID = values["workspace_id"], values["member_id"]
}

func validateSlackSessionAssignment(session entities.Session, assignment slackAssignmentRequest) error {
	want := map[string]string{"slackbot_id": assignment.SlackBotID, "slack_channel": assignment.Channel, "slack_thread_ts": assignment.ThreadTS, "slack_workspace_id": assignment.WorkspaceID, "slack_member_id": assignment.MemberID}
	for key, value := range want {
		if value == "" || session.Tags()[key] != value {
			return echo.NewHTTPError(http.StatusForbidden, "Slack session assignment mismatch")
		}
	}
	return nil
}

func (wc *WorkerControlController) authorizeSlackAssignment(ctx context.Context, session entities.Session, assignment slackAssignmentRequest) error {
	if err := validateSlackSessionAssignment(session, assignment); err != nil {
		return err
	}
	bot, err := wc.slackBotForRequest(ctx, assignment.SlackBotID, assignment.WorkspaceID, assignment.MemberID)
	if err != nil || bot.UserID() != session.UserID() || bot.Scope() != session.Scope() || bot.TeamID() != session.TeamID() {
		return echo.NewHTTPError(http.StatusForbidden, "Slack session owner mismatch")
	}
	if !wc.slackIdentityAllowed(ctx, bot, assignment.WorkspaceID, assignment.MemberID) {
		return echo.NewHTTPError(http.StatusForbidden, "Slack member identity is not authorized")
	}
	return nil
}

// SlackListSessions accepts only the exact routing dimensions used by a Slack
// thread. Ownership is derived from the registered bot rather than caller input.
func (wc *WorkerControlController) SlackListSessions(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.SlackWorker, "SlackListSessions"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	botID := strings.TrimSpace(c.QueryParam("tag.slackbot_id"))
	channel := strings.TrimSpace(c.QueryParam("tag.slack_channel"))
	thread := strings.TrimSpace(c.QueryParam("tag.slack_thread_ts"))
	workspaceID := strings.TrimSpace(c.QueryParam("tag.slack_workspace_id"))
	memberID := strings.TrimSpace(c.QueryParam("tag.slack_member_id"))
	replyMemberID := strings.TrimSpace(c.QueryParam("reply_member_id"))
	if replyMemberID != "" {
		if memberID != "" || !entities.IsSharedSlackThread(channel, thread) {
			return echo.NewHTTPError(http.StatusBadRequest, "shared reply lookup requires a channel thread and a reply member")
		}
		memberID = replyMemberID
	}
	if channel == "" || workspaceID == "" || memberID == "" || (thread == "" && !strings.HasPrefix(channel, "D")) {
		return echo.NewHTTPError(http.StatusBadRequest, "slack_channel, slack_workspace_id, slack_member_id, and slack_thread_ts for non-DM channels are required")
	}
	tags := map[string]string{
		"slack_channel": channel, "slack_workspace_id": workspaceID, "slack_member_id": memberID,
		"slack_delivery_transport": "worker-rpc-v1",
	}
	if replyMemberID != "" {
		delete(tags, "slack_member_id")
	}
	if thread != "" {
		tags["slack_thread_ts"] = thread
	}
	if triggered := strings.TrimSpace(c.QueryParam("tag.triggered_user_id")); triggered != "" {
		tags["triggered_user_id"] = triggered
	}

	// A default Socket Mode connection does not know which durable bot identity
	// owns an attached thread. In that case, first perform an exact lookup using
	// only Slack-authenticated routing dimensions, then authorize every result
	// against its stored bot ID and owner before returning it. Callers that do
	// supply a bot ID retain the existing fail-closed assignment checks.
	var requestedBot *entities.SlackBot
	if botID != "" {
		bot, err := wc.slackBotForRequest(c.Request().Context(), botID, workspaceID, memberID)
		if err != nil {
			return echo.NewHTTPError(http.StatusForbidden, "unknown Slack assignment")
		}
		if !wc.slackIdentityAllowed(c.Request().Context(), bot, workspaceID, memberID) {
			return echo.NewHTTPError(http.StatusForbidden, "Slack member identity is not authorized")
		}
		requestedBot = bot
		tags["slackbot_id"] = botID
	}

	filter := entities.SessionFilter{Tags: tags}
	if requestedBot != nil {
		filter.UserID, filter.Scope, filter.TeamID = requestedBot.UserID(), requestedBot.Scope(), requestedBot.TeamID()
	}
	sessions := wc.manager.ListSessions(filter)
	byID := make(map[string]entities.Session, len(sessions))
	authorizeCandidate := func(session entities.Session) {
		if session == nil || !matchesSlackTags(session.Tags(), filter.Tags) {
			return
		}
		bot := requestedBot
		if bot == nil {
			storedBotID := strings.TrimSpace(session.Tags()["slackbot_id"])
			var err error
			bot, err = wc.slackBotForRequest(c.Request().Context(), storedBotID, workspaceID, memberID)
			if err != nil || !wc.slackIdentityAllowed(c.Request().Context(), bot, workspaceID, memberID) {
				return
			}
		}
		storedMemberID := session.Tags()["slack_member_id"]
		if replyMemberID != "" && (storedMemberID == "" || (storedMemberID != replyMemberID && bot.PersonalFeaturesEnabled())) {
			return
		}
		if slackSessionOwnedByBot(session, bot) {
			byID[session.ID()] = session
		}
	}
	for _, session := range sessions {
		authorizeCandidate(session)
	}
	if wc.routes != nil {
		routeFilter := repositories.SessionRouteFilter{Tags: filter.Tags}
		if requestedBot != nil {
			routeFilter.UserID, routeFilter.Scope, routeFilter.TeamID = requestedBot.UserID(), string(requestedBot.Scope()), requestedBot.TeamID()
		}
		var routes []*repositories.SessionRoute
		var routeErr error
		if filtered, ok := wc.routes.(repositories.FilteredSessionRouteRepository); ok {
			routes, routeErr = filtered.ListFiltered(c.Request().Context(), routeFilter)
		} else {
			userID := ""
			if requestedBot != nil {
				userID = requestedBot.UserID()
			}
			routes, routeErr = wc.routes.List(c.Request().Context(), userID)
		}
		if routeErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "session route lookup failed").SetInternal(routeErr)
		}
		for _, route := range routes {
			authorizeCandidate(sessionFromRoute(route))
		}
	}
	result := make([]workerSessionInfo, 0, len(byID))
	for _, session := range byID {
		result = append(result, workerSessionInfoFrom(session))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return c.JSON(http.StatusOK, result)
}

func matchesSlackTags(actual, wanted map[string]string) bool {
	for key, value := range wanted {
		if actual[key] != value {
			return false
		}
	}
	return true
}

func slackCommandAssignment(c echo.Context) slackAssignmentRequest {
	return slackAssignmentRequest{
		SlackBotID:  strings.TrimSpace(c.QueryParam("slackbot_id")),
		WorkspaceID: strings.TrimSpace(c.QueryParam("workspace_id")),
		MemberID:    strings.TrimSpace(c.QueryParam("member_id")),
	}
}

func slackAttachableStatus(status string) bool {
	status, valid := entities.NormalizeSessionStatus(strings.ToLower(strings.TrimSpace(status)))
	if !valid {
		return false
	}
	switch status {
	case "creating", "starting", "active", "running":
		return true
	default:
		return false
	}
}

func slackSessionOwnedByBot(session entities.Session, bot *entities.SlackBot) bool {
	return session != nil && session.UserID() == bot.UserID() && session.Scope() == bot.Scope() && session.TeamID() == bot.TeamID()
}

func (wc *WorkerControlController) slackAttachableSessions(ctx context.Context, bot *entities.SlackBot) ([]entities.Session, error) {
	filter := entities.SessionFilter{UserID: bot.UserID(), Scope: bot.Scope(), TeamID: bot.TeamID()}
	sessions := wc.manager.ListSessions(filter)
	byID := make(map[string]entities.Session, len(sessions))
	for _, session := range sessions {
		if slackSessionOwnedByBot(session, bot) && slackAttachableStatus(session.Status()) {
			byID[session.ID()] = session
		}
	}
	if wc.routes != nil {
		routes, err := wc.routes.List(ctx, bot.UserID())
		if err != nil {
			return nil, err
		}
		for _, route := range routes {
			session := sessionFromRoute(route)
			if slackSessionOwnedByBot(session, bot) && slackAttachableStatus(session.Status()) {
				byID[session.ID()] = session
			}
		}
	}
	result := make([]entities.Session, 0, len(byID))
	for _, session := range byID {
		result = append(result, session)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].StartedAt().Equal(result[j].StartedAt()) {
			return result[i].ID() < result[j].ID()
		}
		return result[i].StartedAt().After(result[j].StartedAt())
	})
	return result, nil
}

// SlackListAttachableSessions lists only sessions owned by the Slack bot's
// authoritative user/team principal.
func (wc *WorkerControlController) SlackListAttachableSessions(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.SlackWorker, "SlackListAttachableSessions"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	assignment := slackCommandAssignment(c)
	if assignment.SlackBotID == "" || assignment.WorkspaceID == "" || assignment.MemberID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "slackbot_id, workspace_id, and member_id are required")
	}
	bot, err := wc.slackBotForRequest(c.Request().Context(), assignment.SlackBotID, assignment.WorkspaceID, assignment.MemberID)
	if err != nil || !wc.slackIdentityAllowed(c.Request().Context(), bot, assignment.WorkspaceID, assignment.MemberID) {
		return echo.NewHTTPError(http.StatusForbidden, "Slack member identity is not authorized")
	}
	sessions, err := wc.slackAttachableSessions(c.Request().Context(), bot)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "session lookup failed").SetInternal(err)
	}
	result := make([]workerSessionInfo, 0, len(sessions))
	for _, session := range sessions {
		result = append(result, workerSessionInfoFrom(session))
	}
	return c.JSON(http.StatusOK, result)
}

// SlackAttachSession binds one existing session to an exact Slack thread.
func (wc *WorkerControlController) SlackAttachSession(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.SlackWorker, "SlackAttachSession"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	var values map[string]string
	if err := c.Bind(&values); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid Slack assignment")
	}
	var assignment slackAssignmentRequest
	assignment.bind(values)
	if assignment.SlackBotID == "" || assignment.Channel == "" || assignment.ThreadTS == "" || assignment.WorkspaceID == "" || assignment.MemberID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "complete Slack assignment is required")
	}
	bot, err := wc.slackBotForRequest(c.Request().Context(), assignment.SlackBotID, assignment.WorkspaceID, assignment.MemberID)
	if err != nil || !wc.slackIdentityAllowed(c.Request().Context(), bot, assignment.WorkspaceID, assignment.MemberID) {
		return echo.NewHTTPError(http.StatusForbidden, "Slack member identity is not authorized")
	}
	sessionID := strings.TrimSpace(c.Param("sessionId"))
	session, err := wc.sessionForSlackCommand(c.Request().Context(), sessionID)
	if err != nil {
		return err
	}
	if len(bot.AllowedChannelNames()) > 0 && !bot.IsChannelNameAllowed(assignment.Channel) {
		return echo.ErrForbidden
	}
	if !slackSessionOwnedByBot(session, bot) {
		return echo.NewHTTPError(http.StatusForbidden, "Slack session owner mismatch")
	}
	if !slackAttachableStatus(session.Status()) {
		return echo.NewHTTPError(http.StatusConflict, "session is not attachable")
	}
	tags := map[string]string{
		"slackbot_id": assignment.SlackBotID, "slack_channel": assignment.Channel, "slack_thread_ts": assignment.ThreadTS,
		"slack_workspace_id": assignment.WorkspaceID, "slack_member_id": assignment.MemberID, "slack_delivery_transport": "worker-rpc-v1",
	}
	persisted := false
	if wc.routes != nil {
		route, routeErr := wc.routes.Get(c.Request().Context(), sessionID)
		if routeErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "session route lookup failed").SetInternal(routeErr)
		}
		if route != nil {
			if route.Tags == nil {
				route.Tags = make(map[string]string)
			}
			for key, value := range tags {
				route.Tags[key] = value
			}
			if routeErr = wc.routes.Save(c.Request().Context(), route); routeErr != nil {
				return echo.NewHTTPError(http.StatusConflict, "session attachment changed concurrently").SetInternal(routeErr)
			}
			persisted = true
		}
	}
	if !persisted {
		if updater, ok := wc.manager.(repositories.SessionTagUpdater); ok {
			if updateErr := updater.UpdateSessionTags(c.Request().Context(), sessionID, tags); updateErr != nil {
				return echo.NewHTTPError(http.StatusInternalServerError, "failed to persist Slack attachment").SetInternal(updateErr)
			}
			persisted = true
		}
	}
	if !persisted {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session attachments are not supported by this runtime")
	}
	info := workerSessionInfoFrom(session)
	for key, value := range tags {
		info.Tags[key] = value
	}
	return c.JSON(http.StatusOK, info)
}

func (wc *WorkerControlController) SlackCreateSession(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.SlackWorker, "SlackCreateSession"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	var req entities.RunServerRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	bot, err := wc.slackBotForRequest(c.Request().Context(), req.Tags["slackbot_id"], req.Tags["slack_workspace_id"], req.Tags["slack_member_id"])
	if err != nil || req.Tags["slack_channel"] == "" || req.Tags["slack_thread_ts"] == "" || req.Tags["slack_delivery_transport"] != "worker-rpc-v1" {
		return echo.NewHTTPError(http.StatusForbidden, "invalid Slack assignment")
	}
	if !wc.slackIdentityAllowed(c.Request().Context(), bot, req.Tags["slack_workspace_id"], req.Tags["slack_member_id"]) {
		return echo.NewHTTPError(http.StatusForbidden, "Slack member identity is not authorized")
	}
	if !wc.checkBotLaunch(c.Request().Context(), bot, &req) || req.UserID != bot.UserID() || req.Scope != bot.Scope() || req.TeamID != bot.TeamID() {
		return echo.NewHTTPError(http.StatusForbidden, "Slack assignment ownership mismatch")
	}
	if wc.teams != nil {
		if req.Scope == entities.ScopeTeam && req.TeamID != "" {
			err = wc.teams.EnsureTeamServiceAccount(c.Request().Context(), req.TeamID)
		} else {
			err = wc.teams.EnsurePersonalAPIKey(c.Request().Context(), req.UserID)
		}
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	}
	// Slack delivery belongs to the worker; never allow the caller to smuggle a
	// bot token or channel into the agent runtime.
	req.SlackParams = nil
	profileID := ""
	if bot.SessionConfig() != nil {
		profileID = bot.SessionConfig().SessionProfileID()
	}
	launcher := sessionuc.NewLaunchUseCase(wc.manager).WithSessionProfileRepository(wc.profiles).WithSettingsRepository(wc.settings)
	result, err := launcher.Launch(c.Request().Context(), c.Param("sessionId"), sessionuc.LaunchRequest{
		UserID: req.UserID, TriggeredUserID: req.TriggeredUserID, Scope: req.Scope, TeamID: req.TeamID, Teams: req.Teams,
		Environment: req.Environment, Tags: req.Tags, InitialMessage: req.InitialMessage, GithubToken: req.GithubToken,
		AgentType: req.AgentType, Model: req.Model, ModelOptions: req.ModelOptions, Pool: req.Pool, ManagerID: req.ManagerID,
		RepoInfo: req.RepoInfo, InitialMessageWaitSecond: req.InitialMessageWaitSecond, Sandbox: req.Sandbox, Docker: req.Docker, AuthProxy: req.AuthProxy,
		CycleMessage: req.CycleMessage, CycleMaxCount: req.CycleMaxCount, SessionTTL: req.SessionTTL, UnsyncedFilePaths: req.UnsyncedFilePaths,
		CredentialSource: req.CredentialSource, CodexAuthMode: req.CodexAuthMode, ClaudeAuthMode: req.ClaudeAuthMode,
		ReuseSession: req.ReuseSession, ReuseMatchTags: req.ReuseMatchTags, ReuseMessage: req.ReuseMessage, StopBeforeReuse: req.StopBeforeReuse,
		MaxSessions: req.MaxSessions, LimitMatchTags: req.LimitMatchTags, SessionProfileID: profileID,
	})
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusCreated, workerSessionInfoFrom(result.Session))
}

func (wc *WorkerControlController) SlackSendMessage(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.SlackWorker, "SlackSendMessage"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	session, err := wc.slackSession(c.Request().Context(), c.Param("sessionId"))
	if err != nil {
		return err
	}
	var values map[string]string
	if err := c.Bind(&values); err != nil || strings.TrimSpace(values["message"]) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "message is required")
	}
	var assignment slackAssignmentRequest
	assignment.bind(values)
	if err := wc.authorizeSlackAssignment(c.Request().Context(), session, assignment); err != nil {
		return err
	}
	if err := wc.sendMessage(c.Request().Context(), c.Param("sessionId"), values["message"]); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) sendMessage(ctx context.Context, publicID, message string) error {
	if wc.routes != nil {
		route, err := wc.routes.Get(ctx, publicID)
		if err != nil {
			return fmt.Errorf("session route lookup failed: %w", err)
		}
		if route != nil && route.ManagerID != "" && route.RemoteSessionID != "" {
			return wc.sendRemoteMessage(ctx, route, message)
		}
	}
	return wc.manager.SendMessage(ctx, wc.runtimeID(ctx, publicID), message)
}

func (wc *WorkerControlController) sendRemoteMessage(ctx context.Context, route *repositories.SessionRoute, message string) error {
	bridgeSessionID, _ := wc.remoteBridgeSessionID(ctx, route)

	path := "/message"
	payload := any(map[string]string{"content": message, "type": "user"})
	if bridgeSessionID != "" {
		path = "/rpc"
		payload = map[string]any{
			"jsonrpc": "2.0", "id": time.Now().UnixNano(), "method": "session/prompt",
			"params": map[string]any{
				"sessionId": bridgeSessionID,
				"prompt":    []map[string]string{{"type": "text", "text": message}},
			},
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode remote message: %w", err)
	}
	resp, err := wc.doRemoteSessionRequest(ctx, route, http.MethodPost, path, body)
	if err != nil {
		return fmt.Errorf("send remote message: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("remote message returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (wc *WorkerControlController) remoteBridgeSessionID(ctx context.Context, route *repositories.SessionRoute) (string, error) {
	infoResp, err := wc.doRemoteSessionRequest(ctx, route, http.MethodGet, "/session", nil)
	if err != nil {
		return "", fmt.Errorf("resolve remote session: %w", err)
	}
	defer func() { _ = infoResp.Body.Close() }()
	if infoResp.StatusCode < http.StatusOK || infoResp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("resolve remote session returned HTTP %d", infoResp.StatusCode)
	}
	var info struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(infoResp.Body).Decode(&info); err != nil {
		return "", fmt.Errorf("decode remote session: %w", err)
	}
	return info.SessionID, nil
}

func (wc *WorkerControlController) doRemoteSessionRequest(ctx context.Context, route *repositories.SessionRoute, method, path string, body []byte) (*http.Response, error) {
	if route.Transport != repositories.SessionRouteTransportDirectRuntime {
		return nil, fmt.Errorf("legacy external session transport is unsupported")
	}
	if wc.esmControlTunnel == nil {
		return nil, fmt.Errorf("session outbound runtime connection is unavailable")
	}
	tunnelKey := route.SessionID
	target := "http://session.local" + path
	if !wc.esmControlTunnel.IsConnected(ctx, tunnelKey) {
		return nil, fmt.Errorf("session outbound runtime connection is unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	return wc.esmControlTunnel.Do(ctx, tunnelKey, route.SessionID, route.RemoteSessionID, req)
}

func (wc *WorkerControlController) SlackStopAgent(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.SlackWorker, "SlackStopAgent"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	session, err := wc.slackSession(c.Request().Context(), c.Param("sessionId"))
	if err != nil {
		return err
	}
	var values map[string]string
	if err := c.Bind(&values); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid assignment")
	}
	var assignment slackAssignmentRequest
	assignment.bind(values)
	if err := wc.authorizeSlackAssignment(c.Request().Context(), session, assignment); err != nil {
		return err
	}
	if err := wc.stopAgent(c.Request().Context(), c.Param("sessionId")); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) stopAgent(ctx context.Context, publicID string) error {
	if wc.routes != nil {
		route, err := wc.routes.Get(ctx, publicID)
		if err != nil {
			return fmt.Errorf("session route lookup failed: %w", err)
		}
		if route != nil && route.ManagerID != "" && route.RemoteSessionID != "" {
			bridgeSessionID, err := wc.remoteBridgeSessionID(ctx, route)
			if err != nil {
				return err
			}
			if bridgeSessionID == "" {
				return fmt.Errorf("remote session did not expose an ACP session ID")
			}
			body, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": time.Now().UnixNano(), "method": "session/cancel",
				"params": map[string]string{"sessionId": bridgeSessionID},
			})
			if err != nil {
				return fmt.Errorf("encode remote cancel: %w", err)
			}
			resp, err := wc.doRemoteSessionRequest(ctx, route, http.MethodPost, "/rpc", body)
			if err != nil {
				return fmt.Errorf("stop remote session: %w", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
				return fmt.Errorf("remote cancel returned HTTP %d", resp.StatusCode)
			}
			return nil
		}
	}
	return wc.manager.StopAgent(ctx, wc.runtimeID(ctx, publicID))
}

func (wc *WorkerControlController) CreateSession(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.Worker, "CreateSession"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	if !wc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	var req entities.RunServerRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	if req.Scope == entities.ScopeTeam && req.TeamID != "" && wc.teams != nil {
		if err := wc.teams.EnsureTeamServiceAccount(c.Request().Context(), req.TeamID); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	} else if wc.teams != nil {
		if err := wc.teams.EnsurePersonalAPIKey(c.Request().Context(), req.UserID); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	}
	session, err := wc.manager.CreateSession(c.Request().Context(), c.Param("sessionId"), &req, nil)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusCreated, workerSessionInfoFrom(session))
}

func (wc *WorkerControlController) ListSessions(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.Worker, "ListSessions"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	if !wc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	filter := entities.SessionFilter{
		UserID: c.QueryParam("user_id"), Status: c.QueryParam("status"),
		Scope: entities.ResourceScope(c.QueryParam("scope")), TeamID: c.QueryParam("team_id"),
		Tags: make(map[string]string),
	}
	if teamIDs := c.QueryParam("team_ids"); teamIDs != "" {
		for _, teamID := range strings.Split(teamIDs, ",") {
			if teamID = strings.TrimSpace(teamID); teamID != "" {
				filter.TeamIDs = append(filter.TeamIDs, teamID)
			}
		}
	}
	for name, values := range c.QueryParams() {
		if strings.HasPrefix(name, "tag.") && len(values) > 0 {
			filter.Tags[strings.TrimPrefix(name, "tag.")] = values[0]
		}
	}
	var sessions []entities.Session
	var routes []*repositories.SessionRoute
	group, groupCtx := errgroup.WithContext(c.Request().Context())
	group.Go(func() error {
		var err error
		if lister, ok := wc.manager.(workerSessionLister); ok {
			sessions, err = lister.ListSessionsContext(groupCtx, filter)
		} else {
			sessions = wc.manager.ListSessions(filter)
		}
		return err
	})
	if wc.routes != nil {
		group.Go(func() error {
			var err error
			if filtered, ok := wc.routes.(repositories.FilteredSessionRouteRepository); ok {
				routes, err = filtered.ListFiltered(groupCtx, repositories.SessionRouteFilter{
					UserID: filter.UserID, Scope: string(filter.Scope), TeamID: filter.TeamID, Tags: filter.Tags,
				})
			} else {
				routes, err = wc.routes.List(groupCtx, filter.UserID)
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return c.JSON(http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
	if wc.routes != nil {
		byID := make(map[string]entities.Session, len(sessions))
		for _, session := range sessions {
			byID[session.ID()] = session
		}
		aliasedRuntime := make(map[string]bool)
		for _, route := range routes {
			if route.Transport == repositories.SessionRouteTransportDirectRuntime && route.RemoteSessionID == "" {
				// Direct-runtime sessions are represented by their durable public route;
				// they do not have a separate remote session ID to alias. Excluding these
				// routes makes worker-side consumers (SlackBot cleanup/reuse) see an empty
				// session list while the session is queued or running.
				if byID[route.SessionID] != nil {
					continue
				}
				status := route.Status
				if status == "" {
					status = "creating"
				}
				session := entities.NewProxySessionWithStatus(route.SessionID, route.UserID, entities.ResourceScope(route.Scope), route.TeamID, route.Tags, route.StartedAt, status)
				if !route.StatusUpdatedAt.IsZero() {
					session.SetUpdatedAt(route.StatusUpdatedAt)
				}
				sessions = append(sessions, session)
				continue
			}
			if route.RemoteSessionID == "" {
				continue
			}
			if runtime := byID[route.RemoteSessionID]; runtime != nil {
				sessions = append(sessions, &workerAliasSession{Session: runtime, route: route})
				aliasedRuntime[route.RemoteSessionID] = true
			} else if route.Transport == repositories.SessionRouteTransportDirectRuntime || route.Tags["session_ttl"] != "" {
				// A claimed direct-runtime route has a runner ID, but that runner is not
				// necessarily present in the API session manager's local list. Keep the
				// durable public route visible to worker-side Slack thread reuse.
				status := route.Status
				if status == "" {
					status = "creating"
				}
				session := entities.NewProxySessionWithStatus(route.SessionID, route.UserID, entities.ResourceScope(route.Scope), route.TeamID, route.Tags, route.StartedAt, status)
				if !route.StatusUpdatedAt.IsZero() {
					session.SetUpdatedAt(route.StatusUpdatedAt)
				}
				sessions = append(sessions, session)
			}
		}
		filtered := make([]entities.Session, 0, len(sessions))
		for _, session := range sessions {
			if !aliasedRuntime[session.ID()] {
				filtered = append(filtered, session)
			}
		}
		sessions = filtered
	}
	result := make([]workerSessionInfo, 0, len(sessions))
	for _, session := range sessions {
		result = append(result, workerSessionInfoFrom(session))
	}
	return c.JSON(http.StatusOK, result)
}

func (wc *WorkerControlController) DeleteSession(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.Worker, "DeleteSession"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	if !wc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	publicID := c.Param("sessionId")
	if wc.routes != nil {
		route, err := wc.routes.Get(c.Request().Context(), publicID)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		if route != nil && route.ManagerID != "" && wc.sessionDeleter != nil {
			// Direct runtimes are owned by an external session manager. Reuse the
			// durable public deletion path so the workload is removed before its
			// route alias is reconciled away.
			if err := wc.sessionDeleter(c); err != nil {
				return err
			}
			// Direct-runtime deletion may be accepted asynchronously. TTL cleanup
			// will not issue another DELETE after a 2xx response, so remove the pool
			// allocation here instead of relying on later route reconciliation.
			if wc.allocationCleaner != nil {
				if err := wc.allocationCleaner(c.Request().Context(), publicID); err != nil {
					return err
				}
			}
			return nil
		}
	}
	if err := wc.manager.DeleteSession(wc.runtimeID(c.Request().Context(), publicID)); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	// A pool route can still have no manager assigned when TTL cleanup observes
	// it. This fallback path does not pass through SessionController's durable
	// remote deletion, so explicitly remove its allocation after the workload.
	if wc.allocationCleaner != nil {
		if err := wc.allocationCleaner(c.Request().Context(), publicID); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	}
	// Pool-backed sessions use a public route alias for the adopted runtime ID.
	// TTL cleanup must remove that alias after the runtime deletion succeeds or
	// /search continues to expose a session whose workload no longer exists.
	if wc.routes != nil {
		if err := wc.routes.Delete(c.Request().Context(), publicID); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	}
	return c.NoContent(http.StatusNoContent)
}

// ExecuteSessionTTLDeletions deletes every due session and acknowledges only
// reservations whose session deletion completed successfully. Failed requests
// remain durable and will be retried by the next worker trigger.
func (wc *WorkerControlController) ExecuteSessionTTLDeletions(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.Worker, "ExecuteSessionTTLDeletions"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	if !wc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	if wc.sessionTTLDeletes == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	due, err := wc.sessionTTLDeletes.ListDue(c.Request().Context(), time.Now())
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	succeeded, failed, deferred := 0, 0, 0
	for _, deletion := range due {
		status, ttl, exists, stateErr := wc.sessionTTLDeletionState(c.Request().Context(), deletion)
		if stateErr != nil {
			failed++
			continue
		}
		if ttl > 0 {
			deletion.TTL = ttl
		}
		if exists && sessionTTLDeletionBusy(status) {
			if deletion.Phase == sessionttl.PhaseScheduled {
				if err := wc.sessionTTLDeletes.Reschedule(c.Request().Context(), deletion, time.Now().UTC(), ""); err != nil {
					failed++
					continue
				}
			}
			deferred++
			continue
		}
		if exists && deletion.Phase != sessionttl.PhaseScheduled {
			if err := wc.sessionTTLDeletes.Reschedule(c.Request().Context(), deletion, time.Now().UTC().Add(ttl), sessionttl.PhaseScheduled); err != nil {
				failed++
				continue
			}
			deferred++
			continue
		}
		recorder := httptest.NewRecorder()
		child := c.Echo().NewContext(c.Request().Clone(c.Request().Context()), recorder)
		child.SetParamNames("sessionId")
		child.SetParamValues(deletion.SessionID)
		if err := wc.DeleteSession(child); err != nil || recorder.Code < 200 || recorder.Code >= 300 {
			failed++
			continue
		}
		if err := wc.sessionTTLDeletes.Delete(c.Request().Context(), deletion); err != nil {
			failed++
			continue
		}
		succeeded++
	}
	return c.JSON(http.StatusOK, map[string]int{"due": len(due), "succeeded": succeeded, "failed": failed, "deferred": deferred})
}

// sessionTTLDeletionState resolves the public route first because it owns the
// lifecycle status for pool-backed sessions. TTL is stored in new queue
// records; route/request metadata is retained as a rolling-upgrade fallback.
func (wc *WorkerControlController) sessionTTLDeletionState(ctx context.Context, deletion sessionttl.Deletion) (string, time.Duration, bool, error) {
	ttl := deletion.TTL
	publicID := deletion.SessionID
	var route *repositories.SessionRoute
	if wc.routes != nil {
		var err error
		route, err = wc.routes.Get(ctx, publicID)
		if err != nil {
			return "", 0, false, err
		}
		if route != nil {
			if ttl <= 0 && route.Tags["session_ttl"] != "" {
				ttl, err = time.ParseDuration(route.Tags["session_ttl"])
				if err != nil || ttl <= 0 {
					return "", 0, true, fmt.Errorf("invalid session TTL for %s", publicID)
				}
			}
			if route.Status != "" {
				if ttl <= 0 {
					return "", 0, true, fmt.Errorf("missing session TTL for %s", publicID)
				}
				return route.Status, ttl, true, nil
			}
		}
	}
	session := wc.manager.GetSession(wc.runtimeID(ctx, publicID))
	if session == nil {
		if route != nil {
			return entities.SessionStatusUnknown, ttl, true, nil
		}
		return "", ttl, false, nil
	}
	if ttl <= 0 {
		if provider, ok := session.(interface {
			Request() *entities.RunServerRequest
		}); ok && provider.Request() != nil {
			var err error
			ttl, err = time.ParseDuration(provider.Request().SessionTTL)
			if err != nil || ttl <= 0 {
				return "", 0, true, fmt.Errorf("invalid session TTL for %s", publicID)
			}
		}
	}
	if ttl <= 0 {
		return "", 0, true, fmt.Errorf("missing session TTL for %s", publicID)
	}
	return session.Status(), ttl, true, nil
}

func sessionTTLDeletionBusy(status string) bool {
	status, valid := entities.NormalizeSessionStatus(status)
	if !valid {
		return true
	}
	switch status {
	case entities.SessionStatusCreating,
		entities.SessionStatusStarting,
		entities.SessionStatusRunning,
		entities.SessionStatusSuspending,
		entities.SessionStatusResuming,
		entities.SessionStatusUnknown:
		return true
	default:
		return false
	}
}

func (wc *WorkerControlController) SendMessage(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.Worker, "SendMessage"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	if !wc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	var req struct {
		Message string `json:"message"`
	}
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	if err := wc.manager.SendMessage(c.Request().Context(), wc.runtimeID(c.Request().Context(), c.Param("sessionId")), req.Message); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) StopAgent(c echo.Context) error {
	if _, ok := grantWorker(c, serviceauth.Worker, "StopAgent"); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	if !wc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	if err := wc.manager.StopAgent(c.Request().Context(), wc.runtimeID(c.Request().Context(), c.Param("sessionId"))); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

type workerAliasSession struct {
	entities.Session
	route *repositories.SessionRoute
}

func (s *workerAliasSession) ID() string { return s.route.SessionID }

// Tags combines runtime metadata with the durable public route. Route values
// win because they contain the policy attached to the public session, while a
// claimed pool runtime may still expose metadata from its stock lifecycle.
func (s *workerAliasSession) Tags() map[string]string {
	tags := make(map[string]string, len(s.Session.Tags())+len(s.route.Tags))
	for key, value := range s.Session.Tags() {
		tags[key] = value
	}
	for key, value := range s.route.Tags {
		tags[key] = value
	}
	return tags
}

func (s *workerAliasSession) Status() string {
	if s.route.Status != "" {
		return s.route.Status
	}
	return s.Session.Status()
}

func (s *workerAliasSession) UpdatedAt() time.Time {
	if !s.route.StatusUpdatedAt.IsZero() {
		return s.route.StatusUpdatedAt
	}
	return s.Session.UpdatedAt()
}

// Preserve cleanup settings that are not part of the embedded Session interface.
func (s *workerAliasSession) Request() *entities.RunServerRequest {
	var request *entities.RunServerRequest
	if provider, ok := s.Session.(interface {
		Request() *entities.RunServerRequest
	}); ok {
		request = provider.Request()
	}
	if ttl := s.route.Tags["session_ttl"]; ttl != "" {
		if request == nil {
			return &entities.RunServerRequest{SessionTTL: ttl}
		}
		copy := *request
		copy.SessionTTL = ttl
		return &copy
	}
	return request
}

type claimSchedules struct{}
type finalizeSchedule struct{}
type scheduleWorkerGrant[Op claimSchedules | finalizeSchedule] struct {
	principal              serviceauth.Principal
	request                *http.Request
	id, execution, session string
	expires                int64
}

func workerPermit[Op claimSchedules | finalizeSchedule](c echo.Context) scheduleWorkerGrant[Op] {
	p, _ := serviceauth.FromContext(c.Request().Context())
	return scheduleWorkerGrant[Op]{principal: p, request: c.Request(), id: c.Param("id")}
}
func (g scheduleWorkerGrant[Op]) matches(c echo.Context) bool {
	return g.principal.Kind() == serviceauth.Worker && g.principal.Matches(c.Request().Context()) && g.request == c.Request() && g.id == c.Param("id")
}

func (wc *WorkerControlController) claimScheduledJobs(c echo.Context, g scheduleWorkerGrant[claimSchedules]) ([]*schedule.Schedule, error) {
	if !g.matches(c) || g.id != "" {
		return nil, echo.ErrForbidden
	}
	return wc.scheduleManager.ClaimDueSchedules(c.Request().Context(), time.Now(), schedule.ExecutionLeaseDuration)
}

func (wc *WorkerControlController) finalizeScheduledJob(c echo.Context, g scheduleWorkerGrant[finalizeSchedule], result schedule.ExecutionRecord) error {
	if !g.matches(c) || g.id == "" || g.execution == "" || g.execution != result.ExecutionID || g.session != result.SessionID || g.expires <= 0 {
		return echo.ErrForbidden
	}
	return wc.scheduleManager.FinalizeClaim(c.Request().Context(), g.id, g.execution, g.expires, result)
}

func workspaceAllowed[Op interface {
	auth.ManagedWorkspaceComplete | auth.ManagedWorkspaceHome | auth.ManagedWorkspaceDispatch
}](ctx context.Context, wc *WorkerControlController, t auth.ManagedWorkspaceTarget) bool {
	grant, ok := auth.AuthorizeManagedWorkspace[Op](ctx, t)
	if !ok || wc.managedSlack == nil {
		return false
	}
	current, err := wc.managedSlack.ManagedSlackWorkspaceID(ctx)
	return err == nil && current == t.Workspace && grant.Matches(ctx, t)
}
