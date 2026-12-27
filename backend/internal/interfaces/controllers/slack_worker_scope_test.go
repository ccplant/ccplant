package controllers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	infras "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infrapos "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type workerManagedFixture struct{}

func (workerManagedFixture) ManagedSlackWorkspaceID(context.Context) (string, error) {
	return "T1", nil
}
func (workerManagedFixture) RegisterManagedSlackWorkspace(context.Context, string) error { return nil }

type slackMessageTunnel struct {
	managerID, sessionID, remoteID, method, path string
	body                                         []byte
	requests                                     int
}

func (t *slackMessageTunnel) IsConnected(_ context.Context, managerID string) bool {
	return managerID == "session-1"
}

func (t *slackMessageTunnel) Do(_ context.Context, managerID, sessionID, remoteID string, req *http.Request) (*http.Response, error) {
	t.requests++
	t.managerID, t.sessionID, t.remoteID, t.method, t.path = managerID, sessionID, remoteID, req.Method, req.URL.Path
	t.body, _ = io.ReadAll(req.Body)
	if req.Method == http.MethodGet && req.URL.Path == "/session" {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewBufferString(`{"sessionId":"bridge-1"}`)), Header: make(http.Header)}, nil
	}
	return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
}

func invokeSlackController(t *testing.T, controller *controllers.WorkerControlController, method, target, body string, handler echo.HandlerFunc, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req.Header.Set(echo.HeaderAuthorization, "Bearer slack-token")
	if body != "" {
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	if sessionID != "" {
		ctx.SetParamNames("sessionId", "deliveryId")
		ctx.SetParamValues(sessionID, sessionID)
	}
	err := controller.AuthenticateSlack(handler)(ctx)
	if httpErr, ok := err.(*echo.HTTPError); ok {
		rec.Code = httpErr.Code
	} else {
		require.NoError(t, err)
	}
	return rec
}

type scopedSlackBotRepo struct{ bot *entities.SlackBot }
type scopedSettingsRepo struct{ settings *entities.Settings }

func (r *scopedSettingsRepo) Save(_ context.Context, settings *entities.Settings) error {
	r.settings = settings
	return nil
}
func (r *scopedSettingsRepo) FindByName(_ context.Context, name string) (*entities.Settings, error) {
	if r.settings != nil && r.settings.Name() == name {
		return r.settings, nil
	}
	return nil, fmt.Errorf("not found")
}
func (*scopedSettingsRepo) Delete(context.Context, string) error { return nil }
func (r *scopedSettingsRepo) Exists(_ context.Context, name string) (bool, error) {
	return r.settings != nil && r.settings.Name() == name, nil
}
func (r *scopedSettingsRepo) List(context.Context) ([]*entities.Settings, error) {
	return []*entities.Settings{r.settings}, nil
}

func (r *scopedSlackBotRepo) Create(context.Context, *entities.SlackBot) error { return nil }
func (r *scopedSlackBotRepo) Update(context.Context, *entities.SlackBot) error { return nil }
func (r *scopedSlackBotRepo) Delete(context.Context, string) error             { return nil }
func (r *scopedSlackBotRepo) Get(_ context.Context, id string) (*entities.SlackBot, error) {
	if r.bot != nil && r.bot.ID() == id {
		return r.bot, nil
	}
	return nil, entities.ErrSlackBotNotFound{ID: id}
}
func (r *scopedSlackBotRepo) List(context.Context, portrepos.SlackBotFilter) ([]*entities.SlackBot, error) {
	return []*entities.SlackBot{r.bot}, nil
}

func TestSlackWorkerTokenCannotUseGenericWorkerSurface(t *testing.T) {
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic-token", "", nil, nil).WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{})
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/worker/sessions", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer slack-token")
	rec := httptest.NewRecorder()
	require.NoError(t, controller.Authenticate(controller.ListSessions)(e.NewContext(req, rec)))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestSlackRelayAuthorizesDurableRouteSession(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	tags := map[string]string{
		"slackbot_id":              "bot-1",
		"slack_channel":            "C1",
		"slack_thread_ts":          "1.2",
		"slack_workspace_id":       "T1",
		"slack_member_id":          "U1",
		"slack_delivery_transport": "worker-rpc-v1",
	}
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "session-1", UserID: "owner", Scope: string(entities.ScopeUser),
		Tags: tags, StartedAt: time.Now(), Status: entities.SessionStatusActive,
	}}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, routes).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/slack-worker/sessions/session-1/events?slackbot_id=bot-1&channel=C1&thread_ts=1.2&workspace_id=T1&member_id=U1", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-1")

	require.ErrorIs(t, controller.ValidateSlackRelay(ctx), echo.ErrUnauthorized)
	req.Header.Set(echo.HeaderAuthorization, "Bearer slack-token")
	require.NoError(t, controller.AuthenticateSlack(controller.ValidateSlackRelay)(ctx))
}

func TestSlackAttachPersistsExactThreadAndMakesItReusable(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	route := &portrepos.SessionRoute{
		SessionID: "session-1", UserID: "owner", Scope: string(entities.ScopeUser),
		Tags: map[string]string{"existing": "kept"}, StartedAt: time.Now(), Status: entities.SessionStatusActive,
	}
	routes := &cleanupRouteRepository{route: route}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, routes).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)

	attach := invokeSlackController(t, controller, http.MethodPost, "/internal/slack-worker/sessions/session-1/attach",
		`{"slackbot_id":"bot-1","channel":"C1","thread_ts":"100.1","workspace_id":"T1","member_id":"U1"}`,
		controller.SlackAttachSession, "session-1")
	require.Equal(t, http.StatusOK, attach.Code)
	require.Equal(t, "kept", route.Tags["existing"])
	require.Equal(t, "C1", route.Tags["slack_channel"])
	require.Equal(t, "100.1", route.Tags["slack_thread_ts"])
	require.Equal(t, "worker-rpc-v1", route.Tags["slack_delivery_transport"])

	listed := invokeSlackController(t, controller, http.MethodGet,
		"/internal/slack-worker/sessions?tag.slackbot_id=bot-1&tag.slack_channel=C1&tag.slack_thread_ts=100.1&tag.slack_workspace_id=T1&tag.slack_member_id=U1",
		"", controller.SlackListSessions, "")
	require.Equal(t, http.StatusOK, listed.Code)
	var sessions []map[string]any
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "session-1", sessions[0]["id"])
}

func TestSlackAttachedThreadLookupResolvesStoredSlackHomeBot(t *testing.T) {
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now(),
	})
	settings.SetSlackHomeChannelEnabled(true)
	settingsRepo := &scopedSettingsRepo{}
	require.NoError(t, settingsRepo.Save(context.Background(), settings))
	route := &portrepos.SessionRoute{
		SessionID: "session-1", UserID: "owner", Scope: string(entities.ScopeUser),
		Tags: map[string]string{
			"slackbot_id": "slack-home:owner", "slack_channel": "C1", "slack_thread_ts": "100.1",
			"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
		}, StartedAt: time.Now(), Status: entities.SessionStatusActive,
	}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, &cleanupRouteRepository{route: route}).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSettingsRepository(settingsRepo)

	listed := invokeSlackController(t, controller, http.MethodGet,
		"/internal/slack-worker/sessions?tag.slack_channel=C1&tag.slack_thread_ts=100.1&tag.slack_workspace_id=T1&tag.slack_member_id=U1",
		"", controller.SlackListSessions, "")
	require.Equal(t, http.StatusOK, listed.Code)
	var sessions []map[string]any
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "session-1", sessions[0]["id"])
	tags := sessions[0]["tags"].(map[string]any)
	require.Equal(t, "slack-home:owner", tags["slackbot_id"])

	settings.SetSlackIdentity(nil)
	rejected := invokeSlackController(t, controller, http.MethodGet,
		"/internal/slack-worker/sessions?tag.slack_channel=C1&tag.slack_thread_ts=100.1&tag.slack_workspace_id=T1&tag.slack_member_id=U1",
		"", controller.SlackListSessions, "")
	require.Equal(t, http.StatusOK, rejected.Code)
	require.JSONEq(t, `[]`, rejected.Body.String())
}

func TestSlackTopLevelDMLookupResolvesUniqueStoredAttachment(t *testing.T) {
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now(),
	})
	settings.SetSlackHomeChannelEnabled(true)
	settingsRepo := &scopedSettingsRepo{}
	require.NoError(t, settingsRepo.Save(context.Background(), settings))
	route := &portrepos.SessionRoute{
		SessionID: "session-1", UserID: "owner", Scope: string(entities.ScopeUser),
		Tags: map[string]string{
			"slackbot_id": "slack-home:owner", "slack_channel": "D1", "slack_thread_ts": "100.1",
			"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
		}, StartedAt: time.Now(), Status: entities.SessionStatusActive,
	}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, &cleanupRouteRepository{route: route}).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSettingsRepository(settingsRepo)

	listed := invokeSlackController(t, controller, http.MethodGet,
		"/internal/slack-worker/sessions?tag.slack_channel=D1&tag.slack_workspace_id=T1&tag.slack_member_id=U1",
		"", controller.SlackListSessions, "")
	require.Equal(t, http.StatusOK, listed.Code)
	var sessions []map[string]any
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "session-1", sessions[0]["id"])

	channelLookup := invokeSlackController(t, controller, http.MethodGet,
		"/internal/slack-worker/sessions?tag.slack_channel=C1&tag.slack_workspace_id=T1&tag.slack_member_id=U1",
		"", controller.SlackListSessions, "")
	require.Equal(t, http.StatusBadRequest, channelLookup.Code)
}

func TestSlackAttachRejectsSessionOwnedByAnotherPrincipal(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	route := &portrepos.SessionRoute{
		SessionID: "session-1", UserID: "someone-else", Scope: string(entities.ScopeUser),
		Tags: map[string]string{}, StartedAt: time.Now(), Status: entities.SessionStatusActive,
	}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, &cleanupRouteRepository{route: route}).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)

	rec := invokeSlackController(t, controller, http.MethodPost, "/internal/slack-worker/sessions/session-1/attach",
		`{"slackbot_id":"bot-1","channel":"C1","thread_ts":"100.1","workspace_id":"T1","member_id":"U1"}`,
		controller.SlackAttachSession, "session-1")
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Empty(t, route.Tags)
}

func TestSlackAttachableSessionsOnlyListsOwnedLiveSessions(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"live":    {id: "live", userID: "owner", scope: entities.ScopeUser, status: "active", tags: map[string]string{}},
		"stopped": {id: "stopped", userID: "owner", scope: entities.ScopeUser, status: "stopped", tags: map[string]string{}},
		"foreign": {id: "foreign", userID: "other", scope: entities.ScopeUser, status: "active", tags: map[string]string{}},
	}}
	controller := controllers.NewWorkerControlController(manager, "generic", "", nil, nil).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)
	rec := invokeSlackController(t, controller, http.MethodGet,
		"/internal/slack-worker/attachable-sessions?slackbot_id=bot-1&workspace_id=T1&member_id=U1", "",
		controller.SlackListAttachableSessions, "")
	require.Equal(t, http.StatusOK, rec.Code)
	var sessions []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "live", sessions[0]["id"])
}

func TestSlackRelayDurableRouteKeepsExactAssignmentFence(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "session-1", UserID: "owner", Scope: string(entities.ScopeUser),
		Tags: map[string]string{
			"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "1.2",
			"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
		}, StartedAt: time.Now(), Status: entities.SessionStatusActive,
	}}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, routes).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/slack-worker/sessions/session-1/events?slackbot_id=bot-1&channel=C2&thread_ts=1.2&workspace_id=T1&member_id=U1", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-1")

	req.Header.Set("Authorization", "Bearer slack-token")
	err := controller.AuthenticateSlack(controller.ValidateSlackRelay)(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.Code)
}

func TestSlackWorkerListRequiresBoundMemberIdentity(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetPersonalFeaturesEnabled(true)
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now()})
	settingsRepo := &scopedSettingsRepo{}
	require.NoError(t, settingsRepo.Save(context.Background(), settings))
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{"session-1": {id: "session-1", userID: "owner", scope: entities.ScopeUser, tags: map[string]string{"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "1.2", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1"}}}}
	controller := controllers.NewWorkerControlController(manager, "generic", "", nil, nil).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil).
		WithSettingsRepository(settingsRepo)

	invoke := func(workspace string) int {
		e := echo.New()
		path := "/internal/slack-worker/sessions?tag.slackbot_id=bot-1&tag.slack_channel=C1&tag.slack_thread_ts=1.2&tag.slack_workspace_id=" + workspace + "&tag.slack_member_id=U1"
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(echo.HeaderAuthorization, "Bearer slack-token")
		rec := httptest.NewRecorder()
		err := controller.AuthenticateSlack(controller.SlackListSessions)(e.NewContext(req, rec))
		if he, ok := err.(*echo.HTTPError); ok {
			return he.Code
		}
		require.NoError(t, err)
		return rec.Code
	}
	require.Equal(t, http.StatusOK, invoke("T1"))
	require.Equal(t, http.StatusForbidden, invoke("T2"))
}

func TestSlackWorkerListAllowsLegacyBotWithoutMemberIdentity(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{"session-1": {id: "session-1", userID: "owner", scope: entities.ScopeUser, tags: map[string]string{"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "1.2", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1"}}}}
	controller := controllers.NewWorkerControlController(manager, "generic", "", nil, nil).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/slack-worker/sessions?tag.slackbot_id=bot-1&tag.slack_channel=C1&tag.slack_thread_ts=1.2&tag.slack_workspace_id=T1&tag.slack_member_id=U1", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer slack-token")
	rec := httptest.NewRecorder()
	require.NoError(t, controller.AuthenticateSlack(controller.SlackListSessions)(e.NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestSlackWorkerSendIsFencedToExactAssignment(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetPersonalFeaturesEnabled(true)
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now()})
	settingsRepo := &scopedSettingsRepo{}
	require.NoError(t, settingsRepo.Save(context.Background(), settings))
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{"session-1": {id: "session-1", userID: "owner", scope: entities.ScopeUser, tags: map[string]string{"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "1.2", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1"}}}}
	controller := controllers.NewWorkerControlController(manager, "generic", "", nil, nil).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil).
		WithSettingsRepository(settingsRepo)
	invoke := func(body string) int {
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/internal/slack-worker/sessions/session-1/messages", bytes.NewBufferString(body))
		req.Header.Set(echo.HeaderAuthorization, "Bearer slack-token")
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("sessionId")
		ctx.SetParamValues("session-1")
		err := controller.AuthenticateSlack(controller.SlackSendMessage)(ctx)
		if he, ok := err.(*echo.HTTPError); ok {
			return he.Code
		}
		require.NoError(t, err)
		return rec.Code
	}
	require.Equal(t, http.StatusForbidden, invoke(`{"message":"hello"}`))
	require.Equal(t, http.StatusForbidden, invoke(`{"message":"hello","slackbot_id":"bot-1","channel":"C2","thread_ts":"1.2","workspace_id":"T1","member_id":"U1"}`))
	require.Equal(t, http.StatusNoContent, invoke(`{"message":"hello","slackbot_id":"bot-1","channel":"C1","thread_ts":"1.2","workspace_id":"T1","member_id":"U1"}`))
	settings.SetSlackIdentity(nil)
	require.Equal(t, http.StatusForbidden, invoke(`{"message":"hello","slackbot_id":"bot-1","channel":"C1","thread_ts":"1.2","workspace_id":"T1","member_id":"U1"}`))
}

func TestSlackWorkerSendUsesDirectRuntimeTunnel(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "session-1", RemoteSessionID: "remote-1", ManagerID: "manager-a", HMACSecret: "route-secret",
		Transport: portrepos.SessionRouteTransportDirectRuntime,
		UserID:    "owner", Scope: string(entities.ScopeUser), Status: entities.SessionStatusActive,
		Tags: map[string]string{
			"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "1.2",
			"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
		},
	}}
	tunnel := &slackMessageTunnel{}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, routes).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil).
		WithESMControlTunnel(tunnel)

	rec := invokeSlackController(t, controller, http.MethodPost, "/internal/slack-worker/sessions/session-1/messages",
		`{"message":"hello","slackbot_id":"bot-1","channel":"C1","thread_ts":"1.2","workspace_id":"T1","member_id":"U1"}`,
		controller.SlackSendMessage, "session-1")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.Equal(t, 2, tunnel.requests)
	require.Equal(t, "session-1", tunnel.managerID)
	require.Equal(t, "session-1", tunnel.sessionID)
	require.Equal(t, "remote-1", tunnel.remoteID)
	require.Equal(t, "/rpc", tunnel.path)
	var rpc map[string]any
	require.NoError(t, json.Unmarshal(tunnel.body, &rpc))
	require.Equal(t, "session/prompt", rpc["method"])
	params := rpc["params"].(map[string]any)
	require.Equal(t, "bridge-1", params["sessionId"])
	require.Equal(t, "hello", params["prompt"].([]any)[0].(map[string]any)["text"])
}

func TestSlackWorkerStopUsesDirectRuntimeTunnel(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "session-1", RemoteSessionID: "remote-1", ManagerID: "manager-a", HMACSecret: "route-secret",
		Transport: portrepos.SessionRouteTransportDirectRuntime,
		UserID:    "owner", Scope: string(entities.ScopeUser), Status: entities.SessionStatusActive,
		Tags: map[string]string{
			"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "1.2",
			"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
		},
	}}
	tunnel := &slackMessageTunnel{}
	manager := &fakeSessionManager{}
	controller := controllers.NewWorkerControlController(manager, "generic", "", nil, routes).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil).
		WithESMControlTunnel(tunnel)

	rec := invokeSlackController(t, controller, http.MethodPost, "/internal/slack-worker/sessions/session-1/stop",
		`{"slackbot_id":"bot-1","channel":"C1","thread_ts":"1.2","workspace_id":"T1","member_id":"U1"}`,
		controller.SlackStopAgent, "session-1")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.Equal(t, 2, tunnel.requests)
	require.Equal(t, http.MethodPost, tunnel.method)
	require.Equal(t, "session-1", tunnel.managerID)
	require.Equal(t, "session-1", tunnel.sessionID)
	require.Equal(t, "remote-1", tunnel.remoteID)
	require.Equal(t, "/rpc", tunnel.path)
	var rpc map[string]any
	require.NoError(t, json.Unmarshal(tunnel.body, &rpc))
	require.Equal(t, "session/cancel", rpc["method"])
	require.Equal(t, "bridge-1", rpc["params"].(map[string]any)["sessionId"])
}

func TestSlackWorkerAgentDeliveryIsPersistedBeforeDispatch(t *testing.T) {
	store, err := infras.NewLibSQLStore(context.Background(), "file://"+filepath.Join(t.TempDir(), "deliveries.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	deliveries := infrapos.NewDeliveryRepository(store, "test")
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedUserIDs([]string{"U1", "U2"})
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "session-1", UserID: "owner", Scope: string(entities.ScopeUser), Status: entities.SessionStatusActive,
		Tags: map[string]string{
			"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "1.2",
			"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
		},
	}}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, routes).
		WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil).
		WithDeliveryRepository(deliveries)
	query := "/internal/slack-worker/sessions?tag.slack_channel=C1&tag.slack_thread_ts=1.2&tag.slack_workspace_id=T1&reply_member_id="
	listed := invokeSlackController(t, controller, http.MethodGet, query+"U2", "", controller.SlackListSessions, "")
	require.Equal(t, http.StatusOK, listed.Code)
	require.Contains(t, listed.Body.String(), "session-1")
	denied := invokeSlackController(t, controller, http.MethodGet, query+"U3", "", controller.SlackListSessions, "")
	require.Equal(t, http.StatusOK, denied.Code)
	require.JSONEq(t, "[]", denied.Body.String())
	denied = invokeSlackController(t, controller, http.MethodPost, "/internal/slack-worker/sessions/session-1/deliveries/agent",
		`{"idempotency_key":"denied","message":"follow up","slackbot_id":"bot-1","channel":"C1","thread_ts":"1.2","workspace_id":"T1","member_id":"U1","reply_member_id":"U3"}`,
		controller.SlackEnqueueAgentDelivery, "session-1")
	require.Equal(t, http.StatusForbidden, denied.Code)
	rec := invokeSlackController(t, controller, http.MethodPost, "/internal/slack-worker/sessions/session-1/deliveries/agent",
		`{"idempotency_key":"event-1","trace_id":"trace-controller-1","message":"follow up","stop_first":true,"slackbot_id":"bot-1","channel":"C1","thread_ts":"1.2","workspace_id":"T1","member_id":"U1","reply_member_id":"U2"}`,
		controller.SlackEnqueueAgentDelivery, "session-1")
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var response entities.Delivery
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	_, err = deliveries.Get(context.Background(), response.ID)
	require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
	require.Equal(t, entities.OutboxDeliveryPending, response.Status)
	require.Equal(t, entities.DeliveryDestinationAgent, response.Destination)
	require.Empty(t, response.Payload)
	trace := invokeSlackController(t, controller, http.MethodGet, "/internal/slack-worker/deliveries?trace_id=trace-controller-1", "",
		controller.SlackGetDeliveryTrace, "")
	require.Equal(t, http.StatusOK, trace.Code, trace.Body.String())
	require.NotContains(t, trace.Body.String(), "follow up")
	require.NotContains(t, trace.Body.String(), "idempotency_key")
	var observation struct {
		TraceID                 string                   `json:"trace_id"`
		Deliveries              []map[string]any         `json:"deliveries"`
		Events                  []entities.DeliveryEvent `json:"events"`
		JournalEventCount       int                      `json:"journal_event_count"`
		ProjectedEventCount     int                      `json:"projected_event_count"`
		EventProjectionComplete bool                     `json:"event_projection_complete"`
	}
	require.NoError(t, json.Unmarshal(trace.Body.Bytes(), &observation))
	require.Equal(t, "trace-controller-1", observation.TraceID)
	require.Len(t, observation.Deliveries, 1)
	require.Equal(t, "pending", observation.Deliveries[0]["status"])
	require.Equal(t, "session-1", observation.Deliveries[0]["session_id"])
	require.Len(t, observation.Events, 1)
	require.Equal(t, entities.DeliveryEventQueued, observation.Events[0].Type)
	require.Equal(t, 1, observation.JournalEventCount)
	require.Equal(t, 1, observation.ProjectedEventCount)
	require.True(t, observation.EventProjectionComplete)
	// An authenticated claim releases a one-generation proof, never the body.
	base := "/internal/slack-worker/deliveries/"
	claim := invokeSlackController(t, controller, http.MethodPost, base+"claim", `{"owner":"worker-a","destinations":["agent"]}`, controller.SlackClaimDelivery, "")
	require.Equal(t, 200, claim.Code)
	var leased entities.Delivery
	require.NoError(t, json.Unmarshal(claim.Body.Bytes(), &leased))
	require.NotEmpty(t, leased.LeaseProof)
	require.Empty(t, leased.Payload)
	req, err := json.Marshal(map[string]any{"owner": "worker-a", "generation": leased.LeaseGeneration, "lease_proof": leased.LeaseProof})
	require.NoError(t, err)
	check := func(action string, h echo.HandlerFunc, input string, want int) *httptest.ResponseRecorder {
		r := invokeSlackController(t, controller, http.MethodPost, base+leased.ID+"/"+action, input, h, leased.ID)
		require.Equal(t, want, r.Code)
		return r
	}
	check("dispatch", controller.SlackDispatchDelivery, `{"owner":"worker-a","generation":1}`, 409)
	bot.SetRevision("rotated")
	check("dispatch", controller.SlackDispatchDelivery, string(req), 409)
	bot.SetRevision("")
	routes.route.Status = entities.SessionStatusTerminated
	check("dispatch", controller.SlackDispatchDelivery, string(req), 409)
	routes.route.Status = entities.SessionStatusActive
	routes.route.Generation++
	check("dispatch", controller.SlackDispatchDelivery, string(req), 409)
	routes.route.Generation--
	routes.route.Tags["slack_channel"] = "C2"
	check("dispatch", controller.SlackDispatchDelivery, string(req), 409)
	routes.route.Tags["slack_channel"] = "C1"
	sent := check("dispatch", controller.SlackDispatchDelivery, string(req), 200)
	require.Contains(t, sent.Body.String(), "follow up")
	check("dispatch", controller.SlackDispatchDelivery, string(req), 409)
	bot.SetStatus(entities.SlackBotStatusPaused)
	check("retry", controller.SlackRetryDelivery, string(req), 409)
	bot.SetStatus(entities.SlackBotStatusActive)
	check("complete", controller.SlackCompleteDelivery, string(req), 409)
	check("fail", controller.SlackFailDelivery, string(req), 409)
	denied = invokeSlackController(t, controller, http.MethodGet, base+leased.ID, "", controller.SlackGetDelivery, leased.ID)
	require.Equal(t, 404, denied.Code)

}

func TestSlackWorkerHomeDeliveryRequiresCurrentVerification(t *testing.T) {
	store, err := infras.NewLibSQLStore(context.Background(), "file://"+filepath.Join(t.TempDir(), "home.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	settings := entities.NewSettings("owner")
	identity := &entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now()}
	settings.SetSlackIdentity(identity)
	repo := &scopedSettingsRepo{}
	require.NoError(t, repo.Save(context.Background(), settings))
	route := &portrepos.SessionRoute{SessionID: "session-1", UserID: "owner", Scope: "user", StartedAt: time.Now(), Status: entities.SessionStatusActive, Tags: map[string]string{
		"slackbot_id": "slack-home:owner", "slack_channel": "D1", "slack_thread_ts": "100.1", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
	}}
	wc := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic", "", nil, &cleanupRouteRepository{route: route}).WithSlackWorkerToken("slack-token").WithManagedSlackWorkspaceRegistrar(workerManagedFixture{}).WithSettingsRepository(repo).WithDeliveryRepository(infrapos.NewDeliveryRepository(store, "test"))
	enqueue := func() int {
		return invokeSlackController(t, wc, http.MethodPost, "/internal/slack-worker/sessions/session-1/deliveries/slack", `{"slackbot_id":"slack-home:owner","workspace_id":"T1","member_id":"U1","channel":"D1","thread_ts":"100.1","idempotency_key":"home","message":"reply","cursor":"1"}`, wc.SlackEnqueueSlackDelivery, "session-1").Code
	}
	require.Equal(t, http.StatusAccepted, enqueue())
	require.Equal(t, http.StatusAccepted, enqueue())
	settings.SetSlackIdentity(nil)
	require.Equal(t, http.StatusForbidden, enqueue())
	settings.SetSlackIdentity(identity)
	require.Equal(t, http.StatusConflict, enqueue())
}
