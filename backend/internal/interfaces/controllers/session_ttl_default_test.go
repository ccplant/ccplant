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
	schedulemodule "github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/sessionttl"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"k8s.io/client-go/kubernetes/fake"
)

type sessionTTLDefaultManager struct{ triggerIdentityManager }

func (sessionTTLDefaultManager) ListSessions(entities.SessionFilter) []entities.Session { return nil }

func (m sessionTTLDefaultManager) GetSessionManager() repositories.SessionManager { return m }

type allowScheduleStart struct{ schedulemodule.Manager }

func (allowScheduleStart) AdmitStart(context.Context, executiontoken.ExecutionClaims, *entities.StartRequest) error {
	return nil
}

func (allowScheduleStart) BeginClaim(context.Context, string, string, string, int64) error {
	return nil
}

type recordingTTLDeletions struct {
	items []sessionttl.Deletion
}

func (r *recordingTTLDeletions) Schedule(_ context.Context, sessionID string, checkAt time.Time, ttl time.Duration) error {
	r.items = append(r.items, sessionttl.Deletion{SessionID: sessionID, DeleteAt: checkAt, TTL: ttl})
	return nil
}
func (*recordingTTLDeletions) Reschedule(context.Context, sessionttl.Deletion, time.Time, string) error {
	return nil
}
func (*recordingTTLDeletions) ListDue(context.Context, time.Time) ([]sessionttl.Deletion, error) {
	return nil, nil
}
func (*recordingTTLDeletions) Delete(context.Context, sessionttl.Deletion) error { return nil }

func TestStartSchedulesSessionTTLDeletionAfterActive(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{"params":{"session_ttl":"2h"}}`))
	request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	c := echo.New().NewContext(request, recorder)
	c.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser("owner", entities.UserTypeRegular, "owner"), PersonalScope: auth.PersonalScopeAuth{UserID: "owner", CanCreate: true}})
	authenticateSessionFixture(c)
	repo := &recordingTTLDeletions{}
	before := time.Now().UTC()
	controller := NewSessionController(sessionTTLDefaultManager{}, &triggerIdentityCreator{}, WithSessionTTLDeletionRepository(repo))

	require.NoError(t, controller.StartSession(c))
	require.Len(t, repo.items, 1)
	require.NotEmpty(t, repo.items[0].SessionID)
	require.WithinDuration(t, before, repo.items[0].DeleteAt, time.Second)
	require.Equal(t, 2*time.Hour, repo.items[0].TTL)
	require.Empty(t, repo.items[0].Phase)
}

func TestStartAppliesDefaultSessionTTL(t *testing.T) {
	schedule := &executiontoken.ExecutionClaims{ScheduleID: "schedule"}
	webhook := &executiontoken.ExecutionClaims{WebhookID: "webhook"}
	slackbot := &executiontoken.ExecutionClaims{SlackBotID: "bot"}
	all := []SessionControllerOption{WithScheduleSessionTTL("24h"), WithWebhookSessionTTL("48h"), WithInteractiveSessionTTL("168h"), WithSlackbotSessionTTL("72h")}
	slackBotEntity := entities.NewSlackBot("bot", "bot", "owner")
	slackBotEntity.SetRevision("r1")
	slackBotEntity.SetAllowedUserIDs([]string{"U1"})
	slackOptions := append(append([]SessionControllerOption{}, all...), WithSlackBotRepository(&triggerSlackBotRepo{bot: slackBotEntity}))
	cases := []struct {
		name    string
		claims  *executiontoken.ExecutionClaims
		options []SessionControllerOption
		body    string
		want    string
	}{
		{name: "schedule without ttl", claims: schedule, options: all, body: `{}`, want: "24h"},
		{name: "webhook without ttl", claims: webhook, options: all, body: `{}`, want: "48h"},
		{name: "schedule with longer ttl", claims: schedule, options: all, body: `{"params":{"session_ttl":"72h"}}`, want: "72h"},
		{name: "webhook with shorter ttl", claims: webhook, options: all, body: `{"params":{"session_ttl":"30m"}}`, want: "30m"},
		{name: "schedule oneshot", claims: schedule, options: all, body: `{"params":{"oneshot":true}}`, want: "1m"},
		{name: "schedule without schedule default", claims: schedule, options: []SessionControllerOption{WithWebhookSessionTTL("48h"), WithInteractiveSessionTTL("168h")}, body: `{}`, want: ""},
		{name: "webhook without webhook default", claims: webhook, options: []SessionControllerOption{WithScheduleSessionTTL("24h"), WithInteractiveSessionTTL("168h")}, body: `{}`, want: ""},
		{name: "slackbot", claims: slackbot, options: slackOptions, body: `{"tags":{"slackbot_revision":"r1","slack_channel":"C1","slack_thread_ts":"1.2","slack_workspace_id":"T1","slack_member_id":"U1","slack_delivery_transport":"worker-rpc-v1"}}`, want: "72h"},
		{name: "interactive without ttl", options: all, body: `{}`, want: "168h"},
		{name: "interactive with own ttl", options: all, body: `{"params":{"session_ttl":"2h"}}`, want: "2h"},
		{name: "interactive with trigger tag", options: all, body: `{"tags":{"schedule_id":"forged"}}`, want: "168h"},
		{name: "interactive without interactive default", options: []SessionControllerOption{WithScheduleSessionTTL("24h"), WithWebhookSessionTTL("48h")}, body: `{}`, want: ""},
		{name: "scheduled run with reuse lookup", claims: schedule, options: all, body: `{"tags":{"schedule_id":"schedule","schedule_execution_time":"t1"},"reuse_match_tags":{"schedule_id":"schedule","schedule_execution_time":"t1"},"reuse_message":"run"}`, want: "24h"},
		{name: "reuse schedule", claims: schedule, options: all, body: `{"tags":{"schedule_id":"schedule"},"reuse_match_tags":{"schedule_id":"schedule"},"reuse_message":"run","reuse_session":true}`, want: ""},
		{name: "reuse webhook", claims: webhook, options: all, body: `{"tags":{"webhook_id":"webhook"},"reuse_match_tags":{"webhook_id":"webhook"},"reuse_message":"run","reuse_session":true}`, want: ""},
		{name: "reuse schedule with own ttl", claims: schedule, options: all, body: `{"tags":{"schedule_id":"schedule"},"reuse_match_tags":{"schedule_id":"schedule"},"reuse_message":"run","reuse_session":true,"params":{"session_ttl":"72h"}}`, want: "72h"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.claims != nil && tc.claims.WebhookID != "" {
				w := entities.NewWebhook(tc.claims.WebhookID, "ttl", "owner", entities.WebhookTypeCustom)
				w.SetRevision("revision")
				w.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("trigger", "ttl")})
				tc.options = append(append([]SessionControllerOption{}, tc.options...), WithGitHubWebhookRepository(&webhookStartFixture{w: w}))
				var body entities.StartRequest
				require.NoError(t, json.Unmarshal([]byte(tc.body), &body))
				body.Scope = entities.ScopeUser
				body.Tags = map[string]string{"webhook_id": w.ID(), "webhook_revision": w.Revision(), "trigger_id": "trigger"}
				data, err := json.Marshal(body)
				require.NoError(t, err)
				tc.body = string(data)
				claims := *tc.claims
				claims.ExecutionID, claims.WebhookTriggerID, claims.WebhookRevision = "execution", "trigger", w.Revision()
				claims.WebhookRequestHash = executiontoken.WebhookRequestDigest(body)
				tc.claims = &claims
			}
			request := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(tc.body))
			request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			recorder := httptest.NewRecorder()
			c := echo.New().NewContext(request, recorder)
			if tc.claims != nil {
				claims := *tc.claims
				if claims.SlackBotID != "" {
					claims.SlackBotRevision = "r1"
					claims.SlackRequestHash = slackBodyDigest(t, tc.body)
				}
				claims.SessionID, claims.UserID, claims.Scope = "session", "owner", entities.ScopeUser
				c.Set("trigger_execution_claims", claims)
			}
			c.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser("owner", entities.UserTypeRegular, "owner"), PersonalScope: auth.PersonalScopeAuth{UserID: "owner", CanCreate: true}})
			authenticateSessionFixture(c)
			creator := &triggerIdentityCreator{}
			controller := NewSessionController(sessionTTLDefaultManager{}, creator, append(append([]SessionControllerOption{}, tc.options...), WithScheduleExecutionManager(allowScheduleStart{}))...)
			if tc.claims != nil && tc.claims.SlackBotID != "" {
				controller.scheduleManager = &schedulemodule.KubernetesManager{}
			}
			require.NoError(t, controller.StartSession(c))
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, tc.want, sessionuc.ResolveSessionTTL(creator.request.Params))
		})
	}
}

func TestApplySessionTTLDefault(t *testing.T) {
	reuse := entities.StartRequest{}
	applySessionTTLDefault(&reuse, "24h", true)
	require.Nil(t, reuse.Params)

	fresh := entities.StartRequest{}
	applySessionTTLDefault(&fresh, "24h", false)
	require.Equal(t, "24h", fresh.Params.SessionTTL)

	fromProfile := entities.StartRequest{Params: &entities.SessionParams{SessionTTL: "48h"}}
	applySessionTTLDefault(&fromProfile, "24h", false)
	require.Equal(t, "48h", fromProfile.Params.SessionTTL)
}

func TestScheduledStartRejectsReplayBeforeCreatingAnotherSession(t *testing.T) {
	ctx := context.Background()
	manager := schedulemodule.NewKubernetesManager(fake.NewSimpleClientset(), "default")
	now := time.Now()
	require.NoError(t, manager.Create(ctx, &schedulemodule.Schedule{
		ID: "one-shot", Name: "One shot", UserID: "owner", Status: schedulemodule.ScheduleStatusActive,
		ScheduledAt: &now, NextExecutionAt: &now,
	}))
	claimed, err := manager.ClaimDueSchedules(ctx, now, schedulemodule.ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	pending := claimed[0].PendingExecution
	claims := executiontoken.ExecutionClaims{
		ScheduleID: "one-shot", SessionID: pending.SessionID, UserID: "owner",
		Scope: entities.ScopeUser, ExecutionID: pending.ExecutionID, ExpiresAt: pending.ExpiresAt.Unix(),
	}

	start := func(creator *triggerIdentityCreator) error {
		req := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader("{}"))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		c.Set("trigger_execution_claims", claims)
		c.Set("authz_context", &auth.AuthorizationContext{
			User:          entities.NewUser("owner", entities.UserTypeRegular, "owner"),
			PersonalScope: auth.PersonalScopeAuth{UserID: "owner", CanCreate: true},
		})
		authenticateSessionFixture(c)
		controller := NewSessionController(sessionTTLDefaultManager{}, creator, WithScheduleExecutionManager(manager))
		return controller.StartSession(c)
	}
	first := &triggerIdentityCreator{}
	require.NoError(t, start(first))
	require.Equal(t, "owner", first.user)

	second := &triggerIdentityCreator{}
	var httpError *echo.HTTPError
	require.ErrorAs(t, start(second), &httpError)
	require.Equal(t, http.StatusConflict, httpError.Code)
	require.Empty(t, second.user)
}
func (*recordingTTLDeletions) Current(context.Context, sessionttl.Deletion, time.Time) bool {
	return false
}
