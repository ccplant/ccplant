package controllers_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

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
	controller := controllers.NewWorkerControlController(&fakeSessionManager{}, "generic-token", "", nil, nil).WithSlackWorkerToken("slack-token")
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
		WithSlackWorkerToken("slack-token").
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/slack-worker/sessions/session-1/events?slackbot_id=bot-1&channel=C1&thread_ts=1.2&workspace_id=T1&member_id=U1", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-1")

	require.NoError(t, controller.ValidateSlackRelay(ctx))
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
		WithSlackWorkerToken("slack-token").
		WithSlackBots(&scopedSlackBotRepo{bot: bot}, nil)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/slack-worker/sessions/session-1/events?slackbot_id=bot-1&channel=C2&thread_ts=1.2&workspace_id=T1&member_id=U1", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-1")

	err := controller.ValidateSlackRelay(ctx)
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
		WithSlackWorkerToken("slack-token").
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
		WithSlackWorkerToken("slack-token").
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
		WithSlackWorkerToken("slack-token").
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
