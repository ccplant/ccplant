package controllers_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infrarepos "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	runnerstore "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"k8s.io/client-go/kubernetes/fake"
)

type ensuringSessionManager struct {
	*fakeSessionManager
	ensuredIDs []string
	restoring  bool
}

func (m *ensuringSessionManager) EnsureSessionWorkload(_ context.Context, id string) (entities.Session, bool, error) {
	m.ensuredIDs = append(m.ensuredIDs, id)
	return m.GetSession(id), m.restoring, nil
}

type routeSessionManagerProvider struct {
	manager repositories.SessionManager
}

type statusWatchingSessionManager struct {
	*fakeSessionManager
	events chan repositories.SessionStatusEvent
}

func (m *statusWatchingSessionManager) SubscribeStatusEvents() (<-chan repositories.SessionStatusEvent, func()) {
	return m.events, func() {}
}

type directRuntimeTunnel struct {
	managerID string
	path      string
}

type sandboxDomainTunnel struct {
	managerID, sessionID, remoteID, path string
}

func (t *sandboxDomainTunnel) IsConnected(_ context.Context, managerID string) bool {
	return managerID == "public-id"
}

func (t *sandboxDomainTunnel) Do(_ context.Context, managerID, sessionID, remoteID string, req *http.Request) (*http.Response, error) {
	t.managerID, t.sessionID, t.remoteID, t.path = managerID, sessionID, remoteID, req.URL.Path
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"allowed":["ok.example"],"denied":["audit.example"]}`))}, nil
}

type lifecycleTunnel struct {
	staged   []byte
	path     string
	paths    []string
	body     []byte
	enqueued bool
	done     bool
	status   int
	statuses []int
	onDo     func()
}

type statusUsageRecorder struct {
	dimensions repositories.SessionUsageDimensions
	events     []repositories.SessionStatusEvent
}

func (r *statusUsageRecorder) RecordStatus(_ context.Context, event repositories.SessionStatusEvent) error {
	r.events = append(r.events, event)
	return nil
}

func (r *statusUsageRecorder) ResolveDimensions(_ context.Context, sessionID string) (repositories.SessionUsageDimensions, error) {
	dimensions := r.dimensions
	dimensions.SessionID = sessionID
	return dimensions, nil
}

func (r *statusUsageRecorder) RecordResolvedStatus(_ context.Context, _ repositories.SessionUsageDimensions, event repositories.SessionStatusEvent) error {
	r.events = append(r.events, event)
	return nil
}

func (t *lifecycleTunnel) IsConnected(_ context.Context, managerID string) bool {
	return managerID == "manager-a"
}

func (t *lifecycleTunnel) StageResume(_ context.Context, _, _, _ string, raw []byte) (func(), error) {
	t.staged = raw
	return func() {}, nil
}
func (t *lifecycleTunnel) Do(_ context.Context, _, _, _ string, req *http.Request) (*http.Response, error) {
	if t.onDo != nil {
		t.onDo()
	}
	t.path = req.URL.Path
	t.paths = append(t.paths, req.URL.Path)
	if req.Body != nil {
		t.body, _ = io.ReadAll(req.Body)
	}
	status := t.status
	if len(t.statuses) >= len(t.paths) {
		status = t.statuses[len(t.paths)-1]
	}
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
}

type allocationReader struct {
	allocation           *sessionrunnercore.Allocation
	err                  error
	deletedConfiguration string
}

type resumeConfigurationStore struct {
	*allocationReader
	configuration *sessionrunnercore.Configuration
}

func (s *resumeConfigurationStore) CreateConfiguration(context.Context, *sessionrunnercore.Configuration) error {
	return nil
}
func (s *resumeConfigurationStore) GetConfiguration(context.Context, string) (*sessionrunnercore.Configuration, error) {
	return s.configuration, nil
}
func (s *resumeConfigurationStore) SaveConfiguration(context.Context, *sessionrunnercore.Configuration) error {
	return nil
}
func (s *resumeConfigurationStore) UpdateProvisionSettings(context.Context, string, []byte) error {
	return nil
}

type resumeSettingsCreator struct{ controllers.SessionCreator }

func (resumeSettingsCreator) ResolveRestartSettings(_ context.Context, id string, start entities.StartRequest, _ string, _ []string) (*sessionsettings.SessionSettings, error) {
	token := ""
	if start.Params != nil {
		token = start.Params.GithubToken
	}
	return &sessionsettings.SessionSettings{
		Session: sessionsettings.SessionMeta{ID: id, UserID: "user-1", Scope: string(entities.ScopeUser)},
		Env:     map[string]string{"GITHUB_TOKEN": token},
	}, nil
}

type resumeSettingsRepo struct{ settings *entities.Settings }

func (r *resumeSettingsRepo) Save(context.Context, *entities.Settings) error { return nil }
func (r *resumeSettingsRepo) FindByName(context.Context, string) (*entities.Settings, error) {
	return r.settings, nil
}
func (r *resumeSettingsRepo) Delete(context.Context, string) error         { return nil }
func (r *resumeSettingsRepo) Exists(context.Context, string) (bool, error) { return true, nil }
func (r *resumeSettingsRepo) List(context.Context) ([]*entities.Settings, error) {
	return []*entities.Settings{r.settings}, nil
}

func (s *allocationReader) GetAllocation(context.Context, string) (*sessionrunnercore.Allocation, error) {
	return s.allocation, s.err
}

func (s *allocationReader) DeleteConfiguration(_ context.Context, sessionID string) error {
	s.deletedConfiguration = sessionID
	return nil
}

func (t *lifecycleTunnel) Enqueue(_ context.Context, _, _, _ string, req *http.Request) (string, error) {
	t.path = req.URL.Path
	if req.Body != nil {
		t.body, _ = io.ReadAll(req.Body)
	}
	t.enqueued = true
	return "request-id", nil
}

func (t *lifecycleTunnel) CommandResult(_ context.Context, _ string) (bool, int, error) {
	return t.done, t.status, nil
}

func TestStartSessionReusesMatchingDirectRuntimeThroughPromptCommand(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"existing": {id: "existing", userID: "user-1", scope: entities.ScopeUser, status: "active", tags: map[string]string{"slack_thread_ts": "123", "slackbot_id": "bot-1"}},
	}}
	routes := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "existing", RemoteSessionID: "runner-1", ManagerID: "manager-a",
		Transport: repositories.SessionRouteTransportDirectRuntime, Status: "active",
		UserID: "user-1", Scope: string(entities.ScopeUser),
		Tags: map[string]string{"slack_thread_ts": "123", "slackbot_id": "bot-1"},
	}}
	tunnel := &lifecycleTunnel{}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routes), controllers.WithESMControlTunnel(tunnel),
	)
	body := `{"reuse_match_tags":{"slack_thread_ts":"123","slackbot_id":"bot-1"},"reuse_message":"follow up"}`
	req := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("user-1", entities.UserTypeRegular, "user-1"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanCreate: true, CanRead: true},
	})
	authenticateSessionFixture(ctx)

	if err := controller.StartSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_id":"existing"`) || !strings.Contains(rec.Body.String(), `"session_reused":true`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !tunnel.enqueued || tunnel.path != "/internal/session-prompt" {
		t.Fatalf("enqueued=%t path=%q", tunnel.enqueued, tunnel.path)
	}
	if got := string(tunnel.body); got != `{"content":"follow up","type":"user"}` {
		t.Fatalf("queued body = %s", got)
	}
	if routes.route.Status != entities.SessionStatusRunning || !routes.saved {
		t.Fatalf("reused route status=%q saved=%t, want running and persisted", routes.route.Status, routes.saved)
	}
}

func TestStartSessionInterruptsRunningDirectRuntimeBeforePrompt(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"existing": {id: "existing", userID: "user-1", scope: entities.ScopeUser, status: "running", tags: map[string]string{"slack_thread_ts": "123", "slackbot_id": "bot-1"}},
	}}
	routes := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "existing", RemoteSessionID: "runner-1", ManagerID: "manager-a",
		Transport: repositories.SessionRouteTransportDirectRuntime, Status: "running",
		UserID: "user-1", Scope: string(entities.ScopeUser),
		Tags: map[string]string{"slack_thread_ts": "123", "slackbot_id": "bot-1"},
	}}
	tunnel := &lifecycleTunnel{}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routes), controllers.WithESMControlTunnel(tunnel),
	)
	body := `{"reuse_match_tags":{"slack_thread_ts":"123","slackbot_id":"bot-1"},"reuse_message":"follow up","stop_before_reuse":true}`
	req := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("user-1", entities.UserTypeRegular, "user-1"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanCreate: true, CanRead: true},
	})
	authenticateSessionFixture(ctx)

	if err := controller.StartSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_reused":true`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !tunnel.enqueued || tunnel.path != "/internal/session-interrupt-prompt" {
		t.Fatalf("enqueued=%t path=%q", tunnel.enqueued, tunnel.path)
	}
}

func TestStartSessionStopsRunningManagedSessionBeforePrompt(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"existing": {id: "existing", userID: "user-1", scope: entities.ScopeUser, status: "running", tags: map[string]string{"slack_thread_ts": "123"}},
	}}
	controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: manager}, nil)
	body := `{"reuse_match_tags":{"slack_thread_ts":"123"},"reuse_message":"follow up","stop_before_reuse":true}`
	req := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("user-1", entities.UserTypeRegular, "user-1"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanCreate: true, CanRead: true},
	})
	authenticateSessionFixture(ctx)

	if err := controller.StartSession(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(manager.calls, []string{"stop", "send"}) {
		t.Fatalf("reuse calls = %#v", manager.calls)
	}
}

type deletionRouteRepo struct {
	route   *repositories.SessionRoute
	saved   bool
	deleted bool
}

type listRouteRepo struct {
	routes []*repositories.SessionRoute
}

type filteringListRouteRepo struct {
	routes     []*repositories.SessionRoute
	lastUserID string
	lastFilter repositories.SessionRouteFilter
}

func (r *filteringListRouteRepo) Save(context.Context, *repositories.SessionRoute) error { return nil }
func (r *filteringListRouteRepo) Get(context.Context, string) (*repositories.SessionRoute, error) {
	return nil, nil
}
func (r *filteringListRouteRepo) List(_ context.Context, userID string) ([]*repositories.SessionRoute, error) {
	r.lastUserID = userID
	if userID == "" {
		return r.routes, nil
	}
	var filtered []*repositories.SessionRoute
	for _, route := range r.routes {
		if route.UserID == userID {
			filtered = append(filtered, route)
		}
	}
	return filtered, nil
}
func (r *filteringListRouteRepo) ListFiltered(_ context.Context, filter repositories.SessionRouteFilter) ([]*repositories.SessionRoute, error) {
	r.lastFilter = filter
	var filtered []*repositories.SessionRoute
	for _, route := range r.routes {
		if filter.Scope != "" && route.Scope != filter.Scope {
			continue
		}
		if filter.TeamID != "" && route.TeamID != filter.TeamID {
			continue
		}
		if len(filter.TeamIDs) > 0 {
			matched := false
			for _, teamID := range filter.TeamIDs {
				if route.TeamID == teamID {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if filter.UserID != "" && route.UserID != filter.UserID {
			continue
		}
		filtered = append(filtered, route)
	}
	return filtered, nil
}

func TestSearchSessionsPushesPersonalOwnerIntoRouteQuery(t *testing.T) {
	routeRepo := &filteringListRouteRepo{routes: []*repositories.SessionRoute{
		{SessionID: "mine", UserID: "user-1", Scope: string(entities.ScopeUser), InitialMessage: "original", Annotations: entities.SessionAnnotations{Description: "annotated", RunningTask: "testing"}},
		{SessionID: "not-mine", UserID: "user-2", Scope: string(entities.ScopeUser)},
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
	)
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/search", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true}})
	authenticateSessionFixture(ctx)

	require.NoError(t, controller.SearchSessions(ctx))
	require.Equal(t, "user-1", routeRepo.lastFilter.UserID)
	require.Equal(t, string(entities.ScopeUser), routeRepo.lastFilter.Scope)
	require.Contains(t, rec.Body.String(), `"annotations":{"description":"annotated","running_task":"testing"}`)
	require.Contains(t, rec.Body.String(), `"metadata":{"description":"annotated"}`)
}

func TestSearchSessionsPushesAuthorizedTeamsIntoRouteQuery(t *testing.T) {
	routeRepo := &filteringListRouteRepo{routes: []*repositories.SessionRoute{
		{SessionID: "mine", UserID: "user-1", Scope: string(entities.ScopeTeam), TeamID: "acme/a"},
		{SessionID: "outside", UserID: "user-2", Scope: string(entities.ScopeTeam), TeamID: "other/team"},
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
	)
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/search?scope=team", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true},
		TeamScope:     auth.TeamScopeAuth{Teams: []string{"acme/a", "acme/b"}},
	})
	authenticateSessionFixture(ctx)

	require.NoError(t, controller.SearchSessions(ctx))
	require.ElementsMatch(t, []string{"acme/a", "acme/b"}, routeRepo.lastFilter.TeamIDs)
}
func (r *filteringListRouteRepo) Delete(context.Context, string) error { return nil }

// stubSessionProfileRepo resolves profiles by ID for session list rendering.
type stubSessionProfileRepo struct {
	repositories.SessionProfileRepository
	profiles map[string]*entities.SessionProfile
	started  *atomic.Int32
	release  <-chan struct{}
}

func (r *stubSessionProfileRepo) Get(_ context.Context, id string) (*entities.SessionProfile, error) {
	if r.started != nil {
		r.started.Add(1)
	}
	if r.release != nil {
		<-r.release
	}
	return r.profiles[id], nil
}

func (r *listRouteRepo) Save(context.Context, *repositories.SessionRoute) error { return nil }
func (r *listRouteRepo) Get(context.Context, string) (*repositories.SessionRoute, error) {
	return nil, nil
}
func (r *listRouteRepo) List(context.Context, string) ([]*repositories.SessionRoute, error) {
	return r.routes, nil
}
func (r *listRouteRepo) Delete(context.Context, string) error { return nil }

func (r *deletionRouteRepo) Save(_ context.Context, route *repositories.SessionRoute) error {
	r.route = route
	r.saved = true
	return nil
}
func (r *deletionRouteRepo) Get(_ context.Context, sessionID string) (*repositories.SessionRoute, error) {
	if r.route != nil && r.route.SessionID == sessionID {
		return r.route, nil
	}
	return nil, nil
}
func (r *deletionRouteRepo) List(context.Context, string) ([]*repositories.SessionRoute, error) {
	if r.route == nil {
		return nil, nil
	}
	return []*repositories.SessionRoute{r.route}, nil
}
func (r *deletionRouteRepo) Delete(context.Context, string) error {
	r.deleted = true
	r.route = nil
	return nil
}

func TestUpdateSessionAnnotationsPersistsRoutedSession(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	routes := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		UserID: "user-1", Scope: string(entities.ScopeUser),
		Annotations: entities.SessionAnnotations{PRURL: "https://example.test/old"},
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routes),
	)
	req := httptest.NewRequest(http.MethodPatch, "/sessions/public-id/annotations", strings.NewReader(`{"description":"updated","running_task":"testing"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.SetPath("/sessions/:sessionId/annotations")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("public-id")
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("user-1", entities.UserTypeRegular, "user-1"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanCreate: true, CanRead: true, CanUpdate: true},
	})
	authenticateSessionFixture(ctx)

	require.NoError(t, controller.UpdateSessionAnnotations(ctx))
	require.Equal(t, http.StatusOK, rec.Code)
	require.True(t, routes.saved)
	require.Equal(t, "updated", routes.route.Annotations.Description)
	require.Equal(t, "testing", routes.route.Annotations.RunningTask)
	require.Equal(t, "https://example.test/old", routes.route.Annotations.PRURL)
	require.JSONEq(t, `{"session_id":"public-id","annotations":{"pr_url":"https://example.test/old","description":"updated","running_task":"testing"},"metadata":{"description":"updated"}}`, rec.Body.String())
}

func TestUpdateSessionAnnotationsRejectsUnauthorizedRoutedSession(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	routes := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", UserID: "owner", Scope: string(entities.ScopeUser),
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routes),
	)
	req := httptest.NewRequest(http.MethodPatch, "/sessions/public-id/annotations", strings.NewReader(`{"description":"updated"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("public-id")
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("other", entities.UserTypeRegular, "other"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "other", CanUpdate: true},
	})
	authenticateSessionFixture(ctx)

	err := controller.UpdateSessionAnnotations(ctx)
	httpErr, ok := err.(*echo.HTTPError)
	require.True(t, ok)
	require.Equal(t, http.StatusForbidden, httpErr.Code)
	require.False(t, routes.saved)
}

func (t *directRuntimeTunnel) IsConnected(_ context.Context, managerID string) bool {
	return managerID == "public-id" || managerID == "shared-id"
}

func (t *directRuntimeTunnel) Do(_ context.Context, managerID, _, _ string, req *http.Request) (*http.Response, error) {
	t.managerID = managerID
	t.path = req.URL.Path
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"status":"stable"}`)),
	}, nil
}

func (p *routeSessionManagerProvider) GetSessionManager() repositories.SessionManager {
	return p.manager
}

func routeContext(e *echo.Echo, method, path, sessionID string) (echo.Context, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId", "*")
	ctx.SetParamValues(sessionID, strings.TrimPrefix(path, "/"+sessionID+"/"))
	ctx.Set("authz_context", &auth.AuthorizationContext{
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true},
	})
	authenticateSessionFixture(ctx)
	return ctx, rec
}

type sandboxDomainAuthService struct {
	services.AuthService
	user *entities.User
}

func (s sandboxDomainAuthService) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return s.user, nil
}

func TestGetSessionSandboxDomainsRoutesToExternalRuntime(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	tunnel := &sandboxDomainTunnel{}
	sandbox := &repositories.SessionSandboxRuntime{Enabled: true, CountMode: true, PolicyID: "policy-a"}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(&fakeACPRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
			Transport: repositories.SessionRouteTransportDirectRuntime, Generation: 1,
			UserID: "user-1", Scope: string(entities.ScopeUser), Sandbox: sandbox,
		}}),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, recorder := routeContext(echo.New(), http.MethodGet, "/sessions/public-id/sandbox-domains", "public-id")

	user := entities.NewUser("user-1", entities.UserTypeRegular, "user-1")
	user.MarkNamedAPIToken()
	user.AddPermission(entities.PermissionSandboxDomainReadSession)
	ctx.Request().Header.Set("X-API-Key", "sandbox-domain-test")
	service := sandboxDomainAuthService{user: user}
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, service)(controller.GetSessionSandboxDomains)(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "public-id", tunnel.managerID)
	require.Equal(t, "public-id", tunnel.sessionID)
	require.Equal(t, "remote-id", tunnel.remoteID)
	require.Equal(t, "/internal/sandbox-domains", tunnel.path)
	var response controllers.SandboxDomainsResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, []string{"ok.example"}, response.Allowed)
	require.Equal(t, []string{"audit.example"}, response.Denied)
	require.Equal(t, sandbox, response.Sandbox)
}

func TestSearchSessionsIsolatesRequestedTeamAcrossLocalAndRoutedSessions(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"local-a":  {id: "local-a", userID: "user-1", scope: entities.ScopeTeam, teamID: "acme/a", status: "active"},
		"local-b":  {id: "local-b", userID: "user-1", scope: entities.ScopeTeam, teamID: "acme/b", status: "active"},
		"personal": {id: "personal", userID: "user-1", scope: entities.ScopeUser, status: "active"},
	}}
	routeRepo := &listRouteRepo{routes: []*repositories.SessionRoute{
		{SessionID: "routed-a", UserID: "user-1", Scope: string(entities.ScopeTeam), TeamID: "acme/a"},
		{SessionID: "routed-b", UserID: "user-1", Scope: string(entities.ScopeTeam), TeamID: "acme/b"},
		{SessionID: "routed-personal", UserID: "user-1", Scope: string(entities.ScopeUser)},
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
	)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/search?scope=team&team_id=acme%2Fa", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true},
		TeamScope:     auth.TeamScopeAuth{Teams: []string{"acme/a", "acme/b"}},
	})
	authenticateSessionFixture(ctx)

	if err := controller.SearchSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool, len(response.Sessions))
	for _, session := range response.Sessions {
		got[session.SessionID] = true
	}
	if len(got) != 2 || !got["local-a"] || !got["routed-a"] {
		t.Fatalf("session IDs = %v, want only local-a and routed-a", got)
	}
}

func TestSearchSessionsIncludesTeamRouteOwnedByAnotherMember(t *testing.T) {
	routeRepo := &filteringListRouteRepo{routes: []*repositories.SessionRoute{
		{SessionID: "webhook-pool-session", UserID: "webhook-owner", Scope: string(entities.ScopeTeam), TeamID: "acme/a"},
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
	)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/search?scope=team&team_id=acme%2Fa", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		PersonalScope: auth.PersonalScopeAuth{UserID: "team-member", CanRead: true},
		TeamScope:     auth.TeamScopeAuth{Teams: []string{"acme/a"}},
	})
	authenticateSessionFixture(ctx)

	if err := controller.SearchSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 || response.Sessions[0].SessionID != "webhook-pool-session" {
		t.Fatalf("sessions = %#v, want webhook-pool-session", response.Sessions)
	}
	if routeRepo.lastFilter.UserID != "" || routeRepo.lastFilter.Scope != "team" || routeRepo.lastFilter.TeamID != "acme/a" {
		t.Fatalf("route filter = %#v, want team acme/a without user filter", routeRepo.lastFilter)
	}
}

func TestSearchSessionsExposesModelOptionsFromSessionProfileForRoutedSessions(t *testing.T) {
	profile := entities.NewSessionProfile("profile-1", "codex", "user-1")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{ModelOptions: []string{"sonnet", "opus"}})
	profile.SetConfig(cfg)

	routeRepo := &listRouteRepo{routes: []*repositories.SessionRoute{
		{
			SessionID: "routed-model", UserID: "user-1", Scope: string(entities.ScopeUser),
			Tags: map[string]string{"session_profile_id": "profile-1"},
		},
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}},
		nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithSessionProfileRepository(&stubSessionProfileRepo{
			profiles: map[string]*entities.SessionProfile{"profile-1": profile},
		}),
	)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/search", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true},
	})
	authenticateSessionFixture(ctx)

	if err := controller.SearchSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Sessions []struct {
			SessionID    string   `json:"session_id"`
			ModelOptions []string `json:"model_options"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 {
		t.Fatalf("sessions = %+v, want exactly the routed session", response.Sessions)
	}
	if got := response.Sessions[0].ModelOptions; !reflect.DeepEqual(got, []string{"sonnet", "opus"}) {
		t.Fatalf("model_options = %v, want [sonnet opus]", got)
	}
}

func TestSearchSessionsPreloadsDistinctProfilesConcurrently(t *testing.T) {
	profiles := make(map[string]*entities.SessionProfile)
	routes := make([]*repositories.SessionRoute, 0, 3)
	for i, id := range []string{"profile-1", "profile-2", "profile-3"} {
		profile := entities.NewSessionProfile(id, "codex", "user-1")
		cfg := entities.NewSessionProfileConfig()
		cfg.SetParams(&entities.SessionParams{ModelOptions: []string{id}})
		profile.SetConfig(cfg)
		profiles[id] = profile
		routes = append(routes, &repositories.SessionRoute{
			SessionID: fmt.Sprintf("route-%d", i), UserID: "user-1", Scope: string(entities.ScopeUser),
			Tags: map[string]string{"session_profile_id": id},
		})
	}
	var started atomic.Int32
	release := make(chan struct{})
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(&listRouteRepo{routes: routes}),
		controllers.WithSessionProfileRepository(&stubSessionProfileRepo{profiles: profiles, started: &started, release: release}),
	)

	done := make(chan error, 1)
	go func() {
		e := echo.New()
		ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/search", nil), httptest.NewRecorder())
		ctx.Set("authz_context", &auth.AuthorizationContext{PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true}})
		authenticateSessionFixture(ctx)
		done <- controller.SearchSessions(ctx)
	}()
	deadline := time.Now().Add(time.Second)
	for started.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := started.Load(); got != 3 {
		close(release)
		t.Fatalf("concurrent profile loads=%d, want 3", got)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRouteToSessionEnsuresLocalAliasWorkloadOnGet(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			t.Errorf("upstream path = %q, want /status", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"stable"}`))
	}))
	defer upstream.Close()

	manager := &ensuringSessionManager{fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{
		"remote-id": {id: "remote-id", addr: strings.TrimPrefix(upstream.URL, "http://"), userID: "user-1", scope: entities.ScopeUser},
	}}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager},
		nil,
		controllers.WithSessionRouteRepository(&fakeACPRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id",
		}}),
	)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/public-id/status", "public-id")

	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if len(manager.ensuredIDs) != 1 || manager.ensuredIDs[0] != "remote-id" {
		t.Fatalf("ensured IDs = %v, want [remote-id]", manager.ensuredIDs)
	}
}

func TestRouteToSessionEnsuresRegularLocalWorkloadOnGet(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	manager := &ensuringSessionManager{fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{
		"local-id": {id: "local-id", addr: strings.TrimPrefix(upstream.URL, "http://"), userID: "user-1", scope: entities.ScopeUser},
	}}}
	controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: manager}, nil)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/local-id/status", "local-id")

	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if len(manager.ensuredIDs) != 1 || manager.ensuredIDs[0] != "local-id" {
		t.Fatalf("ensured IDs = %v, want [local-id]", manager.ensuredIDs)
	}
}

func TestRouteToSessionReturnsStructuredResumingResponse(t *testing.T) {
	manager := &ensuringSessionManager{
		fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{
			"local-id": {id: "local-id", userID: "user-1", scope: entities.ScopeUser},
		}},
		restoring: true,
	}
	controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: manager}, nil)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/local-id/status", "local-id")

	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("status=%d retry-after=%q body=%s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"session_resuming"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestResumeSessionLocalAliasRestoringReturnsPublicSessionID(t *testing.T) {
	manager := &ensuringSessionManager{
		fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{
			"remote-id": {id: "remote-id", userID: "user-1", scope: entities.ScopeUser},
		}},
		restoring: true,
	}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager},
		nil,
		controllers.WithSessionRouteRepository(&fakeACPRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id",
		}}),
	)
	ctx, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/resume", "public-id")

	if err := controller.ResumeSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusAccepted {
		t.Fatalf("response status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	var response map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["session_id"] != "public-id" {
		t.Fatalf("response session_id = %v, want public-id", response["session_id"])
	}
	if response["status"] != "resuming" {
		t.Fatalf("response status = %v, want resuming", response["status"])
	}
	if len(manager.ensuredIDs) != 1 || manager.ensuredIDs[0] != "remote-id" {
		t.Fatalf("ensured IDs = %v, want [remote-id]", manager.ensuredIDs)
	}
}

func TestDeleteSessionAlreadyAbsentIsIdempotent(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	store := &allocationReader{}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRunnerStore(store),
	)
	ctx, rec := routeContext(echo.New(), http.MethodDelete, "/sessions/missing-id", "missing-id")

	if err := controller.DeleteSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var response map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["session_id"] != "missing-id" || response["status"] != "terminated" {
		t.Fatalf("response = %#v, want missing-id terminated", response)
	}
	if store.deletedConfiguration != "" {
		t.Fatalf("deleted configuration = %q, want no deletion without a verified target", store.deletedConfiguration)
	}
}

func TestDeleteManagedSessionRecordsTerminatedStatus(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"session-1": {id: "session-1", userID: "user-1", scope: entities.ScopeUser, status: "active"},
	}}
	creator := &fakeSessionCreator{}
	lastStatusAt := time.Now().Add(time.Hour)
	usageRecorder := &statusUsageRecorder{dimensions: repositories.SessionUsageDimensions{
		Pool: "linux", Scope: string(entities.ScopeUser), PrincipalID: "user-1", LastStatusAt: lastStatusAt,
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, creator,
		controllers.WithSessionStatusUsageRecorder(usageRecorder),
	)
	ctx, rec := routeContext(echo.New(), http.MethodDelete, "/sessions/session-1", "session-1")

	if err := controller.DeleteSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(creator.deleted, []string{"session-1"}) {
		t.Fatalf("deleted sessions = %v, want [session-1]", creator.deleted)
	}
	if len(usageRecorder.events) != 1 || usageRecorder.events[0].Status != "terminated" {
		t.Fatalf("usage events = %#v, want one terminated event", usageRecorder.events)
	}
	if want := lastStatusAt.Add(time.Nanosecond); !usageRecorder.events[0].Timestamp.Equal(want) {
		t.Fatalf("terminal timestamp = %s, want %s", usageRecorder.events[0].Timestamp, want)
	}
}

func TestDeleteLocalSessionAliasRemovesPoolAllocation(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"runtime-id": {id: "runtime-id", userID: "user-1", scope: entities.ScopeUser, status: "active"},
	}}
	creator := &fakeSessionCreator{}
	routes := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "runtime-id", UserID: "user-1", Scope: string(entities.ScopeUser),
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, creator,
		controllers.WithSessionRouteRepository(routes),
	)
	ctx, rec := routeContext(echo.New(), http.MethodDelete, "/sessions/public-id", "public-id")

	if err := controller.DeleteSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(creator.deleted, []string{"runtime-id"}) {
		t.Fatalf("deleted sessions = %v, want [runtime-id]", creator.deleted)
	}
	if !reflect.DeepEqual(creator.deletedAllocations, []string{"public-id"}) {
		t.Fatalf("deleted allocations = %v, want [public-id]", creator.deletedAllocations)
	}
	if !routes.deleted {
		t.Fatal("session route was not deleted")
	}
}

func TestDeleteDirectRuntimeUsesAllocatedRunnerID(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	creator := &fakeSessionCreator{}
	tunnel := &lifecycleTunnel{}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "allocated-runner-id", ManagerID: "manager-a",
		Transport: repositories.SessionRouteTransportDirectRuntime,
		UserID:    "user-1", Scope: string(entities.ScopeUser),
	}}
	store := &allocationReader{}
	usageRecorder := &statusUsageRecorder{dimensions: repositories.SessionUsageDimensions{
		Pool: "linux", Scope: string(entities.ScopeUser), PrincipalID: "user-1",
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, creator,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
		controllers.WithSessionRunnerStore(store),
		controllers.WithSessionStatusUsageRecorder(usageRecorder),
	)
	ctx, rec := routeContext(echo.New(), http.MethodDelete, "/sessions/public-id", "public-id")

	if err := controller.DeleteSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusAccepted {
		t.Fatalf("response status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	if tunnel.path != "/api/v1/sessions/allocated-runner-id" {
		t.Fatalf("delete path = %q, want allocated runner workload ID", tunnel.path)
	}
	if !tunnel.enqueued {
		t.Fatal("direct-runtime deletion was not durably enqueued")
	}
	if !routeRepo.saved || routeRepo.deleted || routeRepo.route.Status != "terminating" || routeRepo.route.DeletionRequestID == "" {
		t.Fatalf("route must remain terminating until manager completion: %#v", routeRepo)
	}

	tunnel.done = true
	tunnel.status = http.StatusNoContent
	ctx, rec = routeContext(echo.New(), http.MethodDelete, "/sessions/public-id", "public-id")
	if err := controller.DeleteSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !routeRepo.deleted {
		t.Fatalf("completed deletion was not finalized: status=%d repo=%#v", rec.Code, routeRepo)
	}
	if store.deletedConfiguration != "public-id" {
		t.Fatalf("deleted configuration = %q, want public-id", store.deletedConfiguration)
	}
	if !reflect.DeepEqual(creator.deletedAllocations, []string{"public-id"}) {
		t.Fatalf("deleted allocations = %v, want terminal delete of public-id", creator.deletedAllocations)
	}
	if got := []string{usageRecorder.events[0].Status, usageRecorder.events[1].Status}; !reflect.DeepEqual(got, []string{"terminating", "terminated"}) {
		t.Fatalf("usage statuses = %v, want [terminating terminated]", got)
	}
}

// Callers of the former force=true escape hatch keep working: an unreachable
// manager's route is now finalized locally regardless of the parameter.
func TestForceDeleteOrphanedRemoteSessionRemovesLocalRoute(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	tunnel := &lifecycleTunnel{}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "runner-id", ManagerID: "manager-gone",
		UserID: "user-1", Scope: string(entities.ScopeUser),
	}}
	store := &allocationReader{}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
		controllers.WithSessionRunnerStore(store),
	)
	ctx, rec := routeContext(echo.New(), http.MethodDelete, "/sessions/public-id?force=true", "public-id")

	if err := controller.DeleteSession(ctx); err != nil {
		t.Fatalf("force delete returned error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !routeRepo.deleted {
		t.Fatal("orphaned session route was not deleted")
	}
	if store.deletedConfiguration != "public-id" {
		t.Fatalf("deleted configuration = %q, want public-id", store.deletedConfiguration)
	}
}

// force=true must still enforce ownership: a user cannot force-delete another user's
// orphaned route.
func TestForceDeleteOrphanedRemoteSessionRequiresAuthorization(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	tunnel := &lifecycleTunnel{}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "runner-id", ManagerID: "manager-gone",
		UserID: "user-2", Scope: string(entities.ScopeUser),
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, _ := routeContext(echo.New(), http.MethodDelete, "/sessions/public-id?force=true", "public-id")

	err := controller.DeleteSession(ctx)
	he, ok := err.(*echo.HTTPError)
	if !ok || he.Code != http.StatusForbidden {
		t.Fatalf("expected 403 HTTPError, got %#v", err)
	}
	if routeRepo.deleted {
		t.Fatal("route must not be deleted when the caller is not authorized")
	}
}

func TestSuspendRemoteSessionUsesAllocatedSessionIDAndUpdatesOnlyAllocatedSessionCache(t *testing.T) {
	allocated := &fakeSession{id: "remote-id", status: "active", userID: "user-1", scope: entities.ScopeUser}
	unrelated := &fakeSession{id: "other-id", status: "active", userID: "user-1", scope: entities.ScopeUser}
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"remote-id": allocated,
		"other-id":  unrelated,
	}}
	tunnel := &lifecycleTunnel{}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		UserID: "user-1", Scope: string(entities.ScopeUser),
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
		controllers.WithSessionRunnerStore(&allocationReader{allocation: &sessionrunnercore.Allocation{
			SessionID: "public-id", RuntimeToken: "runtime-token", Generation: 2,
			ProvisionSettings: []byte(`{"session":{"user_id":"user-1","scope":"user"},"parent_runtime":{"endpoint":"http://parent.internal:8080"}}`),
		}}),
	)
	ctx, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/suspend", "public-id")

	if err := controller.SuspendSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if tunnel.path != "/api/v1/sessions/remote-id/suspend" {
		t.Fatalf("suspend path = %q, want allocated session path", tunnel.path)
	}
	var suspendSettings sessionsettings.SessionSettings
	if err := json.Unmarshal(tunnel.body, &suspendSettings); err != nil {
		t.Fatalf("suspend body is invalid: %v; body=%s", err, tunnel.body)
	}
	if suspendSettings.ParentRuntime == nil || suspendSettings.ParentRuntime.Endpoint != "http://parent.internal:8080" || suspendSettings.ParentRuntime.Token != "runtime-token" || suspendSettings.ParentRuntime.Generation != 2 {
		t.Fatalf("suspend parent runtime = %#v, want persisted endpoint with refreshed allocation credentials", suspendSettings.ParentRuntime)
	}
	if !routeRepo.saved || routeRepo.route.Status != "suspended" || routeRepo.route.StatusUpdatedAt.IsZero() {
		t.Fatalf("route status was not persisted: %#v", routeRepo.route)
	}
	if allocated.status != "suspended" {
		t.Fatalf("allocated cache status = %q, want suspended", allocated.status)
	}
	if unrelated.status != "active" {
		t.Fatalf("unrelated cache status = %q, want active", unrelated.status)
	}
}

func TestResumeRemoteSessionUsesSessionManagerAPIPath(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	tunnel := &lifecycleTunnel{}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		UserID: "user-1", Scope: string(entities.ScopeUser),
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/resume", "public-id")

	if err := controller.ResumeSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if tunnel.path != "/api/v1/sessions/remote-id/resume" {
		t.Fatalf("resume path = %q, want session manager API path", tunnel.path)
	}
}

func TestSuspendRemoteSessionFallsBackToPublicSessionID(t *testing.T) {
	tunnel := &lifecycleTunnel{statuses: []int{http.StatusNotFound, http.StatusOK}}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		UserID: "user-1", Scope: string(entities.ScopeUser),
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
		controllers.WithSessionRunnerStore(&allocationReader{allocation: &sessionrunnercore.Allocation{
			SessionID: "public-id", RuntimeToken: "runtime-token", Generation: 1,
			ProvisionSettings: []byte(`{"session":{"user_id":"user-1","scope":"user"}}`),
		}}),
	)
	ctx, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/suspend", "public-id")
	if err := controller.SuspendSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !reflect.DeepEqual(tunnel.paths, []string{
		"/api/v1/sessions/remote-id/suspend", "/api/v1/sessions/public-id/suspend",
	}) {
		t.Fatalf("status=%d paths=%v body=%s", rec.Code, tunnel.paths, rec.Body.String())
	}
}

func TestResumeDirectSessionNeverFallsBackToManager(t *testing.T) {
	tunnel := &lifecycleTunnel{statuses: []int{http.StatusNotFound, http.StatusOK}}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		Transport: repositories.SessionRouteTransportDirectRuntime, Generation: 1,
		UserID: "user-1", Scope: string(entities.ScopeUser), Status: "suspended",
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/resume", "public-id")
	if err := controller.ResumeSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNotFound || !reflect.DeepEqual(tunnel.paths, []string{
		"/internal/runtime-lifecycle",
	}) {
		t.Fatalf("status=%d paths=%v body=%s", rec.Code, tunnel.paths, rec.Body.String())
	}
}

func TestResumeRemoteSessionRefreshesAutoSuspendPolicy(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	tunnel := &lifecycleTunnel{}
	settings := entities.NewSettings("user-1")
	settings.SetAutoSuspend(&entities.AutoSuspendSettings{Enabled: true, IdleTimeoutMinutes: 1})
	oldEnabled := true
	oldProvisionSettings, err := json.Marshal(&sessionsettings.SessionSettings{
		Session: sessionsettings.SessionMeta{
			UserID: "user-1", Scope: string(entities.ScopeUser), AutoSuspendEnabled: &oldEnabled, AutoSuspendMinutes: 60,
		},
		ParentRuntime: &sessionsettings.ParentRuntimeConfig{Endpoint: "http://parent.internal:8080"},
	})
	if err != nil {
		t.Fatal(err)
	}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(&deletionRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
			UserID: "user-1", Scope: string(entities.ScopeUser),
		}}),
		controllers.WithESMControlTunnel(tunnel),
		controllers.WithSessionRunnerStore(&allocationReader{allocation: &sessionrunnercore.Allocation{ProvisionSettings: oldProvisionSettings, RuntimeToken: "runtime-token", Generation: 2}}),
		controllers.WithSettingsRepository(&resumeSettingsRepo{settings: settings}),
	)
	ctx, _ := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/resume", "public-id")
	if err := controller.ResumeSession(ctx); err != nil {
		t.Fatal(err)
	}
	var got sessionsettings.SessionSettings
	if err := json.Unmarshal(tunnel.body, &got); err != nil {
		t.Fatalf("resume body is invalid: %v; body=%s", err, tunnel.body)
	}
	if got.Session.AutoSuspendEnabled == nil || !*got.Session.AutoSuspendEnabled || got.Session.AutoSuspendMinutes != 1 {
		t.Fatalf("resume auto-suspend policy = enabled %v minutes %d, want true/1", got.Session.AutoSuspendEnabled, got.Session.AutoSuspendMinutes)
	}
	if got.ParentRuntime == nil || !got.ParentRuntime.Enabled || got.ParentRuntime.Endpoint != "http://parent.internal:8080" || got.ParentRuntime.SessionID != "public-id" || got.ParentRuntime.ManagerID != "manager-a" || got.ParentRuntime.Token != "runtime-token" || got.ParentRuntime.Generation != 2 {
		t.Fatalf("resume parent runtime = %#v, want restored allocation credentials", got.ParentRuntime)
	}
}

type resumeLoginResolver struct {
	*controllers.GitHubConnectionsController
}

func (resumeLoginResolver) ResolveAccessToken(_ context.Context, user *entities.User, id string) (string, error) {
	if id != "builtin" || user.ID() != "user-1" {
		return "", echo.ErrForbidden
	}
	return "fresh-token", nil
}

func (resumeLoginResolver) ResolveSessionConnection(_ context.Context, _ string, token string) (string, string, string, error) {
	return "https://github.com", "https://api.github.com", token, nil
}

func TestResumeRemoteSessionRefreshesCredentialsFromSavedInput(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	tunnel := &lifecycleTunnel{}
	autoSuspendEnabled := true
	oldProvisionSettings, err := json.Marshal(&sessionsettings.SessionSettings{
		Session: sessionsettings.SessionMeta{
			UserID: "user-1", Scope: string(entities.ScopeUser),
			AutoSuspendEnabled: &autoSuspendEnabled, AutoSuspendMinutes: 5,
		},
		ParentRuntime: &sessionsettings.ParentRuntimeConfig{Endpoint: "http://parent.internal:8080"},
	})
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(entities.StartRequest{Scope: entities.ScopeUser})
	if err != nil {
		t.Fatal(err)
	}
	store := &resumeConfigurationStore{
		allocationReader: &allocationReader{allocation: &sessionrunnercore.Allocation{
			ProvisionSettings: oldProvisionSettings, RuntimeToken: "runtime-token", Generation: 2,
		}},
		configuration: &sessionrunnercore.Configuration{
			SessionID: "public-id", UserID: "user-1", Scope: string(entities.ScopeUser), Input: input,
		},
	}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, resumeSettingsCreator{},
		controllers.WithGitHubTokenResolver(resumeLoginResolver{}),
		controllers.WithSessionRouteRepository(&deletionRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
			Transport: repositories.SessionRouteTransportDirectRuntime, Generation: 2,
			UserID: "user-1", Scope: string(entities.ScopeUser), Status: "suspended",
		}}),
		controllers.WithESMControlTunnel(tunnel),
		controllers.WithSessionRunnerStore(store),
	)
	ctx, _ := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/resume", "public-id")
	auth.SetCredentialContext(ctx, &auth.CredentialContext{Kind: auth.CredentialKindAPIKey, Provider: "github", ConnectionID: "builtin"})
	if err := controller.ResumeSession(ctx); err != nil {
		t.Fatal(err)
	}
	var got sessionsettings.SessionSettings
	require.NotContains(t, string(tunnel.body), "fresh-token")
	if err := json.Unmarshal(tunnel.staged, &got); err != nil {
		t.Fatal(err)
	}
	if got.Env["GITHUB_TOKEN"] != "fresh-token" {
		t.Fatalf("GITHUB_TOKEN = %q, want refreshed credential", got.Env["GITHUB_TOKEN"])
	}
	if got.Session.AutoSuspendEnabled == nil || !*got.Session.AutoSuspendEnabled || got.Session.AutoSuspendMinutes != 5 {
		t.Fatalf("resume auto-suspend policy = enabled %v minutes %d, want preserved true/5", got.Session.AutoSuspendEnabled, got.Session.AutoSuspendMinutes)
	}
	if got.ParentRuntime == nil || got.ParentRuntime.Endpoint != "http://parent.internal:8080" {
		t.Fatalf("resume parent runtime = %#v, want endpoint preserved across settings reload", got.ParentRuntime)
	}
}

func TestRouteToSessionRequiresOutboundManagerConnection(t *testing.T) {
	manager := &ensuringSessionManager{fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager},
		nil,
		controllers.WithSessionRouteRepository(&fakeACPRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		}}),
	)
	ctx, _ := routeContext(echo.New(), http.MethodGet, "/public-id/status", "public-id")

	err := controller.RouteToSession(ctx)
	if err == nil {
		t.Fatal("expected manager route without outbound connection to be rejected")
	}
	if len(manager.ensuredIDs) != 0 {
		t.Fatalf("external route unexpectedly ensured local IDs %v", manager.ensuredIDs)
	}
}

func TestRouteToSessionUsesDirectSessionRuntime(t *testing.T) {
	manager := &ensuringSessionManager{fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}
	tunnel := &directRuntimeTunnel{}
	routeRepo := &fakeACPRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a", Transport: "direct_session_runtime", UserID: "user-1", Scope: "user",
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager},
		nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/public-id/status", "public-id")

	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if tunnel.managerID != "public-id" || tunnel.path != "/status" {
		t.Fatalf("direct tunnel manager=%q path=%q", tunnel.managerID, tunnel.path)
	}
	if routeRepo.route.Status != "active" || routeRepo.route.StatusUpdatedAt.IsZero() {
		t.Fatalf("persisted route status=%q updated_at=%v, want active with timestamp", routeRepo.route.Status, routeRepo.route.StatusUpdatedAt)
	}
}

func TestSharedSessionUsesEncryptedDirectRuntimeRoute(t *testing.T) {
	ctx := context.Background()
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "shared-session.db"), "")
	require.NoError(t, err)
	key := make([]byte, 32)
	_, err = rand.Read(key)
	require.NoError(t, err)
	keyring, err := kvstore.NewLocalKeyring("current", map[string]string{"current": base64.StdEncoding.EncodeToString(key)})
	require.NoError(t, err)
	store, err := kvstore.NewEncryptedStore(backend, keyring)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	const namespace, sessionID, teamID = "test", "shared-id", "team-a"
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	routes := infrarepos.NewKubernetesSessionRouteRepository(client, namespace)
	shares := infrarepos.NewKubernetesShareRepository(client, namespace)
	configurations := runnerstore.NewStore(store, namespace)
	require.NoError(t, routes.Save(ctx, &repositories.SessionRoute{
		SessionID: sessionID, RemoteSessionID: "remote-id", UserID: "owner",
		Scope: string(entities.ScopeUser), Transport: repositories.SessionRouteTransportDirectRuntime, Status: "active",
	}))
	require.NoError(t, configurations.CreateConfiguration(ctx, &sessionrunnercore.Configuration{
		SessionID: sessionID, UserID: "owner", Scope: "user", Phase: "ready",
	}))
	share := entities.NewSessionShare(sessionID, "owner")
	share.TeamID, share.Mode = teamID, entities.ShareReadWrite
	authenticate := func(c echo.Context, u *entities.User) {
		c.Request().Header.Set("X-API-Key", "test-share")
		require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: u})(func(echo.Context) error { return nil })(c))
	}
	owner := entities.NewUser("owner", entities.UserTypeRegular, "owner")
	owner.AddPermission(entities.PermissionSessionUpdate)
	owner.SetResolvedTeamIDs([]string{teamID})
	ownerRequest := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), httptest.NewRecorder())
	authenticate(ownerRequest, owner)
	ownerCtx := ownerRequest.Request().Context()
	target := auth.ShareTarget{ID: sessionID, Owner: "owner", Scope: "user"}
	write, ok := auth.AuthorizeShareWrite(ownerCtx, target, nil, share)
	require.True(t, ok)
	require.NoError(t, shares.Save(ownerCtx, share, write))
	view, ok := auth.AuthorizeShareView(ownerCtx, sessionID)
	require.True(t, ok)
	_, err = shares.FindBySessionID(ownerCtx, sessionID, view)
	require.ErrorIs(t, err, repositories.ErrShareNotFound)
	_, err = shares.FindForChange(ownerCtx, sessionID, view)
	require.ErrorIs(t, err, repositories.ErrShareNotFound)
	require.ErrorIs(t, shares.Save(ownerCtx, share, write), repositories.ErrShareConflict)

	// Use a cold route cache, as when a recipient reaches a different API replica.
	routes = infrarepos.NewKubernetesSessionRouteRepository(client, namespace)
	provider := &routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}
	tunnel := &directRuntimeTunnel{}
	controller := controllers.NewSessionController(provider, nil, controllers.WithSessionRouteRepository(routes),
		controllers.WithSessionRunnerStore(configurations), controllers.WithESMControlTunnel(tunnel))
	shareController := controllers.NewShareController(provider, shares)
	shareController.SetSessionRuntimeRouting(routes, tunnel)
	controller.SetShareController(shareController)
	member := entities.NewServiceAccountUser("recipient", teamID, []entities.Permission{
		entities.PermissionSessionRead, entities.PermissionSessionUpdate,
	})
	memberCtx := authzscope.WithPrincipal(ctx, authzscope.Principal{
		ActorID: string(member.ID()), UserID: string(member.ID()), TeamIDs: []string{teamID},
	})
	route, err := routes.GetFresh(memberCtx, sessionID)
	require.NoError(t, err)
	require.Nil(t, route, "the recipient has no ordinary storage access to the route")

	request := func(method, path, body string) (echo.Context, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(memberCtx)
		reqCtx := echo.New().NewContext(req, rec)
		reqCtx.SetParamNames("sessionId")
		reqCtx.SetParamValues(sessionID)
		authenticate(reqCtx, member)
		reqCtx.Set("authz_context", &auth.AuthorizationContext{
			User: member, PersonalScope: auth.PersonalScopeAuth{UserID: string(member.ID())},
		})
		return reqCtx, rec
	}
	access, response := request(http.MethodGet, "/sessions/"+sessionID+"/access", "")
	require.NoError(t, shareController.Access(access))
	require.JSONEq(t, `{"mode":"read_write"}`, response.Body.String())

	read, response := request(http.MethodGet, "/"+sessionID+"/messages", "")
	require.NoError(t, controller.RouteToSession(read))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "/messages", tunnel.path)
	require.Equal(t, "private, no-store", response.Header().Get("Cache-Control"))

	prompt, response := request(http.MethodPost, "/"+sessionID+"/rpc",
		`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"agent","prompt":[{"type":"text","text":"hello"}]}}`)
	require.NoError(t, controller.RouteToSession(prompt))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "/rpc", tunnel.path)

	lookup, ok := auth.AuthorizeShareSettings(ownerCtx, target, entities.PermissionShareRevoke)
	require.True(t, ok)
	revoke, ok := auth.AuthorizeShareRevoke(ownerCtx, lookup, share)
	require.True(t, ok)
	replacement := entities.NewSessionShare(sessionID, "owner")
	replacement.Mode, replacement.TeamID = entities.ShareReadOnly, teamID
	rotate, ok := auth.AuthorizeShareWrite(ownerCtx, target, share, replacement)
	require.True(t, ok)
	require.NoError(t, shares.Save(ownerCtx, replacement, rotate))
	require.ErrorIs(t, shares.Delete(ownerCtx, sessionID, revoke), repositories.ErrShareConflict)
	require.ErrorIs(t, shares.Save(ownerCtx, replacement, rotate), repositories.ErrShareConflict)
	revoke, ok = auth.AuthorizeShareRevoke(ownerCtx, lookup, replacement)
	require.True(t, ok)
	require.NoError(t, shares.Delete(ownerCtx, sessionID, revoke))
	revoked, _ := request(http.MethodGet, "/"+sessionID+"/messages", "")
	httpError := new(echo.HTTPError)
	require.ErrorAs(t, controller.RouteToSession(revoked), &httpError)
	require.Equal(t, http.StatusForbidden, httpError.Code)
}

func TestRouteToBuiltInSessionUsesOutboundDirectRuntime(t *testing.T) {
	manager := &ensuringSessionManager{fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{
		"public-id": {id: "public-id", userID: "user-1", scope: entities.ScopeUser, status: "active"},
	}}}
	tunnel := &directRuntimeTunnel{}
	routeRepo := &fakeACPRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "public-id", Transport: repositories.SessionRouteTransportDirectRuntime,
		UserID: "user-1", Scope: string(entities.ScopeUser), Status: "active",
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/public-id/messages", "public-id")

	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if tunnel.managerID != "public-id" || tunnel.path != "/messages" {
		t.Fatalf("direct tunnel manager=%q path=%q", tunnel.managerID, tunnel.path)
	}
}

func TestRouteToLegacyManagerTransportFailsClosed(t *testing.T) {
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(&deletionRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
			UserID: "user-1", Scope: string(entities.ScopeUser), Status: "active",
		}}),
		controllers.WithESMControlTunnel(&lifecycleTunnel{}),
	)
	ctx, _ := routeContext(echo.New(), http.MethodGet, "/public-id/messages", "public-id")

	err := controller.RouteToSession(ctx)
	httpErr, ok := err.(*echo.HTTPError)
	if !ok || httpErr.Code != http.StatusGone {
		t.Fatalf("legacy manager transport error = %#v, want HTTP 410", err)
	}
}

func TestRouteToSuspendedRemoteSessionTransparentlyStartsResume(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	tunnel := &lifecycleTunnel{}
	routeRepo := &deletionRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		Transport: repositories.SessionRouteTransportDirectRuntime, Generation: 1,
		UserID: "user-1", Scope: string(entities.ScopeUser), Status: "suspended",
	}}
	var statusWhenResumeSent string
	tunnel.onDo = func() { statusWhenResumeSent = routeRepo.route.Status }
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/public-id/messages", "public-id")

	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("status=%d retry-after=%q body=%s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
	if tunnel.path != "/internal/runtime-lifecycle" || !strings.Contains(rec.Body.String(), `"code":"session_resuming"`) {
		t.Fatalf("resume path=%q body=%s", tunnel.path, rec.Body.String())
	}
	if routeRepo.route.Status != "resuming" {
		t.Fatalf("route status=%q, want resuming", routeRepo.route.Status)
	}
	if statusWhenResumeSent != "resuming" {
		t.Fatalf("route status when resume was sent=%q, want resuming", statusWhenResumeSent)
	}
}

func TestRuntimeAccessWithoutResumePermission(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		remote       bool
		want         int
	}{
		{"active local", "active", false, http.StatusOK},
		{"active remote", "active", true, http.StatusOK},
		{"suspended local", "suspended", false, http.StatusForbidden},
		{"suspended remote", "suspended", true, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/message" {
					t.Errorf("unexpected local runtime request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer upstream.Close()

			manager := &ensuringSessionManager{fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}
			tunnel := &directRuntimeTunnel{}
			provider := &routeSessionManagerProvider{manager: manager}
			controller := controllers.NewSessionController(provider, nil)
			if tc.remote {
				route := &repositories.SessionRoute{
					SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
					Transport: repositories.SessionRouteTransportDirectRuntime, Generation: 1,
					UserID: "user-1", Scope: "user", Status: tc.status,
				}
				controller = controllers.NewSessionController(provider, nil,
					controllers.WithSessionRouteRepository(&deletionRouteRepo{route: route}),
					controllers.WithESMControlTunnel(tunnel))
			} else {
				manager.sessions["public-id"] = &fakeSession{id: "public-id", userID: "user-1", scope: entities.ScopeUser, status: tc.status, addr: strings.TrimPrefix(upstream.URL, "http://")}
			}

			ctx, rec := routeContext(echo.New(), http.MethodPost, "/public-id/message", "public-id")
			user := entities.NewUser("user-1", entities.UserTypeRegular, "user-1")
			user.MarkNamedAPIToken()
			user.SetPermissions([]entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionSendMessage})
			auth.GetAuthorizationContext(ctx).User = user
			authenticateSessionFixture(ctx)

			if err := controller.RouteToSession(ctx); err != nil {
				ctx.Echo().HTTPErrorHandler(err, ctx)
			}
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			require.Empty(t, manager.ensuredIDs)
			if tc.remote && tc.status == "active" {
				require.Equal(t, "/message", tunnel.path)
			} else {
				require.Empty(t, tunnel.path)
			}
		})
	}
}

func TestRouteToSuspendedRemoteSessionStatusDoesNotResume(t *testing.T) {
	tunnel := &lifecycleTunnel{}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(&deletionRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
			Transport: repositories.SessionRouteTransportDirectRuntime,
			UserID:    "user-1", Scope: string(entities.ScopeUser), Status: "suspended",
		}}),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/public-id/status", "public-id")
	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"suspended"`) {
		t.Fatalf("status=%d body=%s, want suspended status", rec.Code, rec.Body.String())
	}
	if tunnel.path != "" {
		t.Fatalf("status polling unexpectedly called manager path %q", tunnel.path)
	}
}

func TestRouteToResumingRemoteSessionReturnsStructuredRecoveryResponse(t *testing.T) {
	tunnel := &lifecycleTunnel{}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
		controllers.WithSessionRouteRepository(&deletionRouteRepo{route: &repositories.SessionRoute{
			SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
			Transport: repositories.SessionRouteTransportDirectRuntime,
			UserID:    "user-1", Scope: string(entities.ScopeUser), Status: "resuming",
		}}),
		controllers.WithESMControlTunnel(tunnel),
	)
	ctx, rec := routeContext(echo.New(), http.MethodGet, "/public-id/messages", "public-id")
	if err := controller.RouteToSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" || !strings.Contains(rec.Body.String(), `"code":"session_resuming"`) {
		t.Fatalf("status=%d retry-after=%q body=%s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
	if tunnel.path != "" {
		t.Fatalf("resuming request unexpectedly called manager path %q", tunnel.path)
	}
}

func TestRemoteStatusChangeReachesStatusWait(t *testing.T) {
	manager := &statusWatchingSessionManager{
		fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{}},
		events:             make(chan repositories.SessionStatusEvent),
	}
	routeRepo := &fakeACPRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
		Transport: repositories.SessionRouteTransportDirectRuntime, UserID: "user-1", Scope: string(entities.ScopeUser),
	}}
	controller := controllers.NewSessionController(
		&routeSessionManagerProvider{manager: manager}, nil,
		controllers.WithSessionRouteRepository(routeRepo),
		controllers.WithESMControlTunnel(&directRuntimeTunnel{}),
	)

	waitCtx, waitRec := routeContext(echo.New(), http.MethodGet, "/sessions/status/wait?timeout=2", "")
	done := make(chan error, 1)
	go func() { done <- controller.WaitSessionsStatus(waitCtx) }()
	time.Sleep(20 * time.Millisecond)

	statusCtx, _ := routeContext(echo.New(), http.MethodGet, "/public-id/status", "public-id")
	if err := controller.RouteToSession(statusCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("remote status event was not delivered")
	}
	var evt repositories.SessionStatusEvent
	if err := json.Unmarshal(waitRec.Body.Bytes(), &evt); err != nil {
		t.Fatal(err)
	}
	if evt.SessionID != "public-id" || evt.Status != "active" {
		t.Fatalf("event = %+v, want public-id active", evt)
	}
}

func authenticateSessionFixture(c echo.Context) {
	az := auth.GetAuthorizationContext(c)
	u := az.User
	if u == nil {
		u = entities.NewUser(entities.UserID(az.PersonalScope.UserID), entities.UserTypeRegular, az.PersonalScope.UserID)
	}
	u.SetResolvedTeamIDs(az.TeamScope.Teams)
	c.Request().Header.Set("X-API-Key", "fixture")
	if err := auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: u})(func(echo.Context) error { return nil })(c); err != nil {
		panic(err)
	}
}

func TestMCPDirectMessageTarget(t *testing.T) {
	for _, tc := range []struct{ target, owner, method, path, want string }{
		{"public-id", "user-1", http.MethodPost, "/public-id/message", "/internal/session-prompt"},
		{"other", "user-1", http.MethodPost, "/public-id/message", ""},
		{"public-id", "other", http.MethodPost, "/public-id/message", ""},
		{"public-id", "user-1", http.MethodGet, "/public-id/status", ""},
		{"", "user-1", http.MethodPost, "/public-id/message", "/message"},
	} {
		manager := &ensuringSessionManager{fakeSessionManager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}
		tunnel := &directRuntimeTunnel{}
		repo := &fakeACPRouteRepo{route: &repositories.SessionRoute{SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a", Transport: "direct_session_runtime", UserID: tc.owner, Scope: "user"}}
		controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: manager}, nil, controllers.WithSessionRouteRepository(repo), controllers.WithESMControlTunnel(tunnel))
		ctx, _ := routeContext(echo.New(), tc.method, tc.path, "public-id")
		if tc.target != "" {
			ctx.SetRequest(ctx.Request().WithContext(controllers.WithMCPMessageTarget(ctx.Request().Context(), tc.target)))
		}
		err := controller.RouteToSession(ctx)
		if tc.want == "" {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, tc.want, tunnel.path)
	}
}

func TestDirectSessionLifecycleResponses(t *testing.T) {
	for _, tc := range []struct {
		op                     string
		runnerCode, publicCode int
		before, after, message string
	}{
		{"resume", 204, 202, "suspended", "resuming", ""},
		{"resume", 409, 409, "suspended", "suspended", ""},
		{"suspend", 204, 200, "active", "suspended", ""},
		{"suspend", 503, 503, "active", "active", "session is busy"},
		{"suspend", 425, 503, "active", "active", "session setup has not completed"},
		{"suspend", 502, 502, "active", "active", "failed to suspend session"},
		{"suspend", 403, 403, "active", "active", "failed to suspend session"},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.op, tc.runnerCode), func(t *testing.T) {
			tunnel := &lifecycleTunnel{status: tc.runnerCode}
			repo := &deletionRouteRepo{route: &repositories.SessionRoute{
				SessionID: "public-id", RemoteSessionID: "remote-id", ManagerID: "manager-a",
				Transport: repositories.SessionRouteTransportDirectRuntime, Generation: 1,
				UserID: "user-1", Scope: string(entities.ScopeUser), Status: tc.before,
			}}
			controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil, controllers.WithSessionRouteRepository(repo), controllers.WithESMControlTunnel(tunnel))
			ctx, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/"+tc.op, "public-id")
			handler := controller.ResumeSession
			if tc.op == "suspend" {
				handler = controller.SuspendSession
			}
			if err := handler(ctx); err != nil {
				ctx.Echo().HTTPErrorHandler(err, ctx)
			}
			require.Equal(t, tc.publicCode, rec.Code)
			require.Equal(t, tc.after, repo.route.Status)
			require.Equal(t, []string{"/internal/runtime-lifecycle"}, tunnel.paths)
			if tc.message != "" {
				require.Contains(t, rec.Body.String(), tc.message)
			}
			if tc.publicCode == 202 {
				require.JSONEq(t, `{"session_id":"public-id","status":"resuming"}`, rec.Body.String())
				require.Equal(t, "2", rec.Header().Get("Retry-After"))
			}
		})
	}
}

type concurrentSuspendRepo struct {
	*deletionRouteRepo
	winner repositories.SessionRoute
}

func (r *concurrentSuspendRepo) Save(context.Context, *repositories.SessionRoute) error {
	r.route = &r.winner
	return echo.ErrConflict
}

func TestConcurrentSuspendOnlyJoinsSameAssignment(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     string
		generation int64
		want       int
	}{
		{"joined", "suspended", 1, 200},
		{"replacement", "suspended", 2, 409},
		{"already resuming", "resuming", 1, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := repositories.SessionRoute{
				SessionID: "public-id", RemoteSessionID: "runner", ManagerID: "m", Transport: repositories.SessionRouteTransportDirectRuntime,
				UserID: "user-1", Scope: string(entities.ScopeUser), Generation: 1, Status: "active",
			}
			repo := &concurrentSuspendRepo{deletionRouteRepo: &deletionRouteRepo{route: &route}, winner: route}
			repo.winner.Status, repo.winner.Generation = tc.status, tc.generation
			controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil, controllers.WithSessionRouteRepository(repo), controllers.WithESMControlTunnel(&lifecycleTunnel{status: 204}))
			ctx, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/suspend", "public-id")
			if err := controller.SuspendSession(ctx); err != nil {
				ctx.Echo().HTTPErrorHandler(err, ctx)
			}
			require.Equal(t, tc.want, rec.Code)
		})
	}
}

func TestReuseRechecksRouteAfterResume(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*repositories.SessionRoute)
	}{
		{"status advanced", nil},
		{"generation changed", func(r *repositories.SessionRoute) { r.Generation++ }},
		{"tags changed", func(r *repositories.SessionRoute) { r.Tags = nil }},
		{"owner changed", func(r *repositories.SessionRoute) { r.UserID = "other" }},
		{"another suspend", func(r *repositories.SessionRoute) { r.Status = "suspended" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := &deletionRouteRepo{route: &repositories.SessionRoute{
				SessionID: "existing", RemoteSessionID: "runner", ManagerID: "manager", Generation: 1,
				Transport: repositories.SessionRouteTransportDirectRuntime, Status: "suspended",
				UserID: "user-1", Scope: string(entities.ScopeUser), Tags: map[string]string{"schedule_id": "one"},
			}}
			var posted *repositories.SessionRoute
			tunnel := &lifecycleTunnel{status: 204, onDo: func() {
				next := *routes.route
				next.Status = "starting"
				next.Revision = &repositories.SessionRouteRevision{ResourceVersion: "2"}
				if tc.change != nil {
					tc.change(&next)
				}
				posted = &next
				routes.route = posted
			}}
			controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil, controllers.WithSessionRouteRepository(routes), controllers.WithESMControlTunnel(tunnel))
			req := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{"reuse_match_tags":{"schedule_id":"one"},"reuse_message":"next"}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			ctx := echo.New().NewContext(req, rec)
			ctx.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser("user-1", entities.UserTypeRegular, "user-1"), PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanCreate: true, CanRead: true}})
			authenticateSessionFixture(ctx)
			err := controller.StartSession(ctx)
			require.NotNil(t, posted)
			if tc.change != nil {
				require.Error(t, err)
				require.False(t, tunnel.enqueued)
				return
			}
			require.NoError(t, err)
			require.True(t, tunnel.enqueued)
			require.Same(t, posted, routes.route)
			require.Equal(t, "running", routes.route.Status)
		})
	}
}

func TestDeleteDirectRuntimeAlreadyCompletedWhenRouteSaved(t *testing.T) {
	creator := &fakeSessionCreator{}
	routes := &deletionRouteRepo{route: &repositories.SessionRoute{SessionID: "public-id", RemoteSessionID: "runner", ManagerID: "manager-a", Transport: repositories.SessionRouteTransportDirectRuntime, UserID: "user-1", Scope: string(entities.ScopeUser)}}
	controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, creator, controllers.WithSessionRouteRepository(routes), controllers.WithESMControlTunnel(&lifecycleTunnel{done: true, status: http.StatusNoContent}))
	ctx, rec := routeContext(echo.New(), http.MethodDelete, "/sessions/public-id", "public-id")
	if err := controller.DeleteSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !routes.deleted || !reflect.DeepEqual(creator.deletedAllocations, []string{"public-id"}) {
		t.Fatalf("completed delete: HTTP %d, removed=%t, released=%v", rec.Code, routes.deleted, creator.deletedAllocations)
	}
}

// Both suspend requests have read "running" when the last turn completes.
// Deliver the runtime's stable report before either Runner acknowledgement.
func TestSuspendJoinsAfterRuntimeBecomesIdle(t *testing.T) {
	for _, tc := range []struct {
		report, final string
		code          int
	}{
		{"stable", "suspended", http.StatusOK},
		{"resuming", "resuming", http.StatusConflict},
	} {
		t.Run(tc.report, func(t *testing.T) {
			ctx := t.Context()
			store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "suspend.db"), "")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
			routes := infrarepos.NewKubernetesSessionRouteRepository(client, "test")
			require.NoError(t, routes.Save(ctx, &repositories.SessionRoute{
				SessionID: "public-id", RemoteSessionID: "runner", ManagerID: "manager", Generation: 1,
				Transport: repositories.SessionRouteTransportDirectRuntime, Status: "running",
				UserID: "user-1", Scope: string(entities.ScopeUser),
			}))
			tunnel := &lifecycleTunnel{status: http.StatusNoContent}
			controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil, controllers.WithSessionRouteRepository(routes), controllers.WithESMControlTunnel(tunnel))
			suspend := func() int {
				c, rec := routeContext(echo.New(), http.MethodPost, "/sessions/public-id/suspend", "public-id")
				if err := controller.SuspendSession(c); err != nil {
					c.Echo().HTTPErrorHandler(err, c)
				}
				return rec.Code
			}
			var second int
			tunnel.onDo = func() {
				tunnel.onDo = func() {
					current, err := routes.GetFresh(ctx, "public-id")
					require.NoError(t, err)
					require.Equal(t, "running", current.Status)
					require.NoError(t, controller.RecordRemoteSessionStatus(ctx, current, tc.report))
				}
				second = suspend()
			}
			first := suspend()
			got, err := routes.GetFresh(ctx, "public-id")
			require.NoError(t, err)
			require.Equal(t, []int{tc.code, tc.code}, []int{first, second})
			require.Equal(t, tc.final, got.Status)
		})
	}
}
