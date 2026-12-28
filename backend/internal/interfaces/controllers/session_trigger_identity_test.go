package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

type triggerIdentityCreator struct {
	request  entities.StartRequest
	id, user string
	teams    []string
}

func TestWithTriggerCredentialPrincipalDelegatesOnlyExplicitCredentialSources(t *testing.T) {
	base := authzscope.WithPrincipal(context.Background(), authzscope.Principal{
		ActorID: "sa-org-team", UserID: "sa-org-team", TeamIDs: []string{"org/team"},
	})
	claims := executiontoken.ExecutionClaims{TriggeredUserID: "principal-123"}

	for _, source := range []string{"github_sender", "triggered_user"} {
		principal, ok := authzscope.FromContext(withTriggerCredentialPrincipal(base, claims, source))
		require.True(t, ok)
		require.Equal(t, "sa-org-team", principal.ActorID)
		require.Equal(t, "sa-org-team", principal.UserID)
		require.Equal(t, []string{"org/team"}, principal.TeamIDs)
		require.Equal(t, []string{"principal-123"}, principal.DelegatedUserIDs)
	}

	for _, source := range []string{"", "team", "session_user", "none"} {
		principal, ok := authzscope.FromContext(withTriggerCredentialPrincipal(base, claims, source))
		require.True(t, ok)
		require.Empty(t, principal.DelegatedUserIDs)
	}
}

type triggerIdentityManager struct{ repositories.SessionManager }

type triggerSlackBotRepo struct{ bot *entities.SlackBot }
type triggerSettingsRepo struct{ settings *entities.Settings }

func (r *triggerSettingsRepo) Save(_ context.Context, settings *entities.Settings) error {
	r.settings = settings
	return nil
}
func (r *triggerSettingsRepo) FindByName(context.Context, string) (*entities.Settings, error) {
	return r.settings, nil
}
func (*triggerSettingsRepo) Delete(context.Context, string) error         { return nil }
func (*triggerSettingsRepo) Exists(context.Context, string) (bool, error) { return true, nil }
func (r *triggerSettingsRepo) List(context.Context) ([]*entities.Settings, error) {
	return []*entities.Settings{r.settings}, nil
}

func (*triggerSlackBotRepo) Create(context.Context, *entities.SlackBot) error { return nil }
func (*triggerSlackBotRepo) Update(context.Context, *entities.SlackBot) error { return nil }
func (*triggerSlackBotRepo) Delete(context.Context, string) error             { return nil }
func (r *triggerSlackBotRepo) Get(_ context.Context, id string) (*entities.SlackBot, error) {
	if r.bot != nil && r.bot.ID() == id {
		return r.bot, nil
	}
	return nil, entities.ErrSlackBotNotFound{ID: id}
}
func (r *triggerSlackBotRepo) List(context.Context, repositories.SlackBotFilter) ([]*entities.SlackBot, error) {
	return []*entities.SlackBot{r.bot}, nil
}

func (triggerIdentityManager) GetSession(string) entities.Session { return nil }

func (m triggerIdentityManager) GetSessionManager() repositories.SessionManager { return m }

func (s *triggerIdentityCreator) CreateSession(_ context.Context, id string, req entities.StartRequest, user, role string, teams []string) (entities.Session, error) {
	s.request, s.id, s.user, s.teams = req, id, user, teams
	return entities.NewProxySessionWithStatus(id, user, req.Scope, req.TeamID, req.Tags, time.Now(), "creating"), nil
}
func (*triggerIdentityCreator) DeleteSessionByID(string) error { return nil }

func TestTriggerStartBindsSignedIdentity(t *testing.T) {
	for _, origin := range []string{"schedule_id", "webhook_id", "slackbot_id"} {
		t.Run(origin, func(t *testing.T) {
			claims := executiontoken.ExecutionClaims{SessionID: "session", UserID: "owner", TriggeredUserID: "actor", Scope: entities.ScopeTeam, TeamID: "org/team", Teams: []string{"org/team"}}
			switch origin {
			case "schedule_id":
				claims.ScheduleID = "schedule"
			case "webhook_id":
				claims.WebhookID = "webhook"
			case "slackbot_id":
				claims.SlackBotID = "bot"
			}
			e := echo.New()
			body := `{"scope":"user","team_id":"other/team","tags":{"schedule_id":"forged","webhook_id":"forged","slackbot_id":"forged"},"params":{"oneshot":true}}`
			options := []SessionControllerOption{WithScheduleExecutionManager(allowScheduleStart{})}
			if origin == "slackbot_id" {
				body = `{"scope":"user","team_id":"other/team","tags":{"schedule_id":"forged","webhook_id":"forged","slackbot_id":"forged","slackbot_revision":"r1","slack_channel":"C1","slack_thread_ts":"1.2","slack_workspace_id":"T1","slack_member_id":"U1","slack_delivery_transport":"worker-rpc-v1"},"params":{"oneshot":true}}`
				bot := entities.NewSlackBot("bot", "bot", "owner")
				bot.SetRevision("r1")
				claims.SlackBotRevision = "r1"
				claims.SlackRequestHash = slackBodyDigest(t, body)
				bot.SetOwnership(entities.ScopeTeam, "owner", "org/team")
				bot.SetAllowedUserIDs([]string{"U1"})
				options = append(options, WithScheduleExecutionManager(&schedule.KubernetesManager{}), WithSlackBotRepository(&triggerSlackBotRepo{bot: bot}))
			}
			request := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(body))
			request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			recorder := httptest.NewRecorder()
			c := e.NewContext(request, recorder)
			c.Set("trigger_execution_claims", claims)
			c.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser("owner", entities.UserTypeRegular, "owner"), PersonalScope: auth.PersonalScopeAuth{UserID: "owner", CanCreate: true}, TeamScope: auth.TeamScopeAuth{Teams: claims.Teams, TeamPermissions: map[string]auth.TeamPermissions{"org/team": {TeamID: "org/team", CanCreate: true}}}})
			authenticateSessionFixture(c)
			creator := &triggerIdentityCreator{}
			controller := NewSessionController(triggerIdentityManager{}, creator, options...)
			if origin == "webhook_id" {
				require.Error(t, controller.StartSession(c), "unsigned body and absent revision")
				require.Empty(t, creator.id)
				return
			}
			require.NoError(t, controller.StartSession(c))
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, claims.SessionID, creator.id)
			require.Equal(t, claims.UserID, creator.user)
			require.Equal(t, claims.TriggeredUserID, creator.request.TriggeredUserID)
			require.Equal(t, claims.Scope, creator.request.Scope)
			require.Equal(t, claims.TeamID, creator.request.TeamID)
			require.Equal(t, claims.Teams, creator.teams)
			require.True(t, creator.request.Params.Oneshot)
			for key, id := range map[string]string{"schedule_id": claims.ScheduleID, "webhook_id": claims.WebhookID, "slackbot_id": claims.SlackBotID} {
				require.Equal(t, id, creator.request.Tags[key])
			}
			var response map[string]string
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
			require.Equal(t, "session", response["session_id"])
		})
	}
}

func TestSlackTriggerStartRejectsUnverifiedAssignment(t *testing.T) {
	claims := executiontoken.ExecutionClaims{SessionID: "session", SlackBotID: "bot", UserID: "owner", Scope: entities.ScopeTeam, TeamID: "org/team", Teams: []string{"org/team"}}
	body := `{"tags":{"slackbot_revision":"r1","slack_channel":"C1","slack_thread_ts":"1.2","slack_workspace_id":"T1","slack_member_id":"U1","slack_delivery_transport":"worker-rpc-v1"}}`
	bot := entities.NewSlackBot("bot", "bot", "owner")
	bot.SetRevision("r1")
	claims.SlackBotRevision = "r1"
	claims.SlackRequestHash = slackBodyDigest(t, body)
	bot.SetOwnership(entities.ScopeTeam, "owner", "org/team")
	bot.SetAllowedUserIDs([]string{"U2"})

	for _, tc := range []struct {
		name    string
		options []SessionControllerOption
		status  int
	}{
		{name: "repository unavailable", status: http.StatusServiceUnavailable},
		{name: "member not allowed", options: []SessionControllerOption{WithScheduleExecutionManager(&schedule.KubernetesManager{}), WithSlackBotRepository(&triggerSlackBotRepo{bot: bot})}, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			request := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(body))
			request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			recorder := httptest.NewRecorder()
			ctx := e.NewContext(request, recorder)
			ctx.Set("trigger_execution_claims", claims)
			ctx.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser("owner", entities.UserTypeRegular, "owner"), TeamScope: auth.TeamScopeAuth{Teams: claims.Teams, TeamPermissions: map[string]auth.TeamPermissions{"org/team": {TeamID: "org/team", CanCreate: true}}}})
			authenticateSessionFixture(ctx)
			controller := NewSessionController(triggerIdentityManager{}, &triggerIdentityCreator{}, tc.options...)
			err := controller.StartSession(ctx)
			var httpErr *echo.HTTPError
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, tc.status, httpErr.Code)
		})
	}
}

func TestSlackHomeTriggerStartAcceptsVerifiedIdentityWithoutPersistedBot(t *testing.T) {
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now(),
	})
	settings.SetSlackHomeChannelEnabled(true)

	claims := executiontoken.ExecutionClaims{
		SessionID: "session", SlackBotID: "slack-home:owner", UserID: "owner", Scope: entities.ScopeUser,
	}
	body := `{"tags":{"slack_channel":"D1","slack_thread_ts":"1.2","slack_workspace_id":"T1","slack_member_id":"U1","slack_delivery_transport":"worker-rpc-v1"},"params":{"oneshot":true}}`
	claims.SlackRequestHash = slackBodyDigest(t, body)
	e := echo.New()
	request := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(body))
	request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(request, recorder)
	ctx.Set("trigger_execution_claims", claims)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("owner", entities.UserTypeRegular, "owner"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "owner", CanCreate: true},
	})
	authenticateSessionFixture(ctx)
	creator := &triggerIdentityCreator{}
	controller := NewSessionController(triggerIdentityManager{}, creator,
		WithSettingsRepository(&triggerSettingsRepo{settings: settings}))

	require.NoError(t, controller.StartSession(ctx))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, claims.SessionID, creator.id)
	require.Equal(t, claims.UserID, creator.user)
	require.Equal(t, claims.SlackBotID, creator.request.Tags["slackbot_id"])
}

func TestSlackHomeTriggerStartRejectsMismatchedSyntheticBot(t *testing.T) {
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now(),
	})
	settings.SetSlackHomeChannelEnabled(true)
	claims := executiontoken.ExecutionClaims{
		SessionID: "session", SlackBotID: "slack-home:other", UserID: "owner", Scope: entities.ScopeUser,
	}
	body := `{"tags":{"slack_channel":"D1","slack_thread_ts":"1.2","slack_workspace_id":"T1","slack_member_id":"U1","slack_delivery_transport":"worker-rpc-v1"}}`
	claims.SlackRequestHash = slackBodyDigest(t, body)
	e := echo.New()
	request := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(body))
	request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx := e.NewContext(request, httptest.NewRecorder())
	ctx.Set("trigger_execution_claims", claims)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("owner", entities.UserTypeRegular, "owner"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "owner", CanCreate: true},
	})
	authenticateSessionFixture(ctx)
	controller := NewSessionController(triggerIdentityManager{}, &triggerIdentityCreator{},
		WithSettingsRepository(&triggerSettingsRepo{settings: settings}))

	err := controller.StartSession(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.Code)
}

type webhookStartFixture struct {
	repositories.WebhookRepository
	repositories.WebhookDeliveryRepository
	w            *entities.Webhook
	used, change bool
}

func (f *webhookStartFixture) Get(context.Context, string) (*entities.Webhook, error) {
	return f.w, nil
}
func (f *webhookStartFixture) ClaimDelivery(ctx context.Context, id, key string) (*entities.WebhookDeliveryRecord, bool, error) {
	_, ok := repositories.WebhookDispatchFor(ctx, f.w, key)
	if !ok || id != f.w.ID() || f.used {
		return nil, false, nil
	}
	f.used = true
	if f.change {
		f.w.SetRevision("new")
	}
	return nil, true, nil
}
func TestWebhookStartBoundToBodyAndRevision(t *testing.T) {
	w := entities.NewWebhook("hook", "test", "owner", entities.WebhookTypeCustom)
	w.SetRevision("r")
	w.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("t", "event")})
	f := &webhookStartFixture{w: w}
	c := SessionController{githubWebhookRepo: f}
	req := entities.StartRequest{Scope: entities.ScopeUser, Tags: map[string]string{"webhook_id": "hook", "trigger_id": "t", "webhook_revision": "r"}}
	x := executiontoken.ExecutionClaims{SessionID: "s", ExecutionID: "e", UserID: "owner", Scope: entities.ScopeUser, WebhookID: "hook", WebhookTriggerID: "t", WebhookRevision: "r", WebhookRequestHash: executiontoken.WebhookRequestDigest(req)}
	req.Tags["repository"] = "other/repo"
	require.False(t, c.admitWebhook(t.Context(), x, req))
	delete(req.Tags, "repository")
	w.SetStatus(entities.WebhookStatusPaused)
	require.False(t, c.admitWebhook(t.Context(), x, req))
	w.SetStatus(entities.WebhookStatusActive)
	require.True(t, c.admitWebhook(t.Context(), x, req))
	require.False(t, c.admitWebhook(t.Context(), x, req))
	f.used, f.change = false, true
	require.False(t, c.admitWebhook(t.Context(), x, req))
	require.False(t, c.admitWebhook(t.Context(), x, req))
}

func slackBodyDigest(t *testing.T, body string) string {
	t.Helper()
	var request entities.StartRequest
	require.NoError(t, json.Unmarshal([]byte(body), &request))
	return executiontoken.WebhookRequestDigest(request)
}

func TestSlackTriggerRevision(t *testing.T) {
	bot := entities.NewSlackBot("bot", "fixture", "owner")
	bot.SetRevision("v1")
	controller := NewSessionController(triggerIdentityManager{}, &triggerIdentityCreator{}, WithScheduleExecutionManager(&schedule.KubernetesManager{}), WithSlackBotRepository(&triggerSlackBotRepo{bot: bot}))
	req := entities.StartRequest{Tags: map[string]string{"slack_channel": "C1", "slack_thread_ts": "1.0", "slack_delivery_transport": "worker-rpc-v1", "slack_workspace_id": "T1", "slack_member_id": "U1", "slackbot_revision": "v1"}}
	claims := executiontoken.ExecutionClaims{SlackBotID: "bot", UserID: "owner", Scope: entities.ScopeUser, SlackBotRevision: "v1", SlackRequestHash: executiontoken.WebhookRequestDigest(req)}
	require.NoError(t, controller.authorizeSlackTrigger(t.Context(), claims, req))
	bot.SetStatus(entities.SlackBotStatusPaused)
	require.Error(t, controller.authorizeSlackTrigger(t.Context(), claims, req))
	bot.SetStatus(entities.SlackBotStatusActive)
	bot.SetRevision("v2")
	require.Error(t, controller.authorizeSlackTrigger(t.Context(), claims, req))
}
