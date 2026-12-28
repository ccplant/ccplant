package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/webhook"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"k8s.io/client-go/kubernetes/fake"
)

type scheduleTriggerAuth struct{ services.AuthService }

func (scheduleTriggerAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	u := entities.NewUser("owner", entities.UserTypeAPIKey, "owner")
	u.MarkNamedAPIToken()
	u.SetPermissions([]entities.Permission{entities.PermissionScheduleTrigger, entities.PermissionWebhookCreate, entities.PermissionWebhookExecute})
	return u, nil
}

type triggerStartClock struct{ now time.Time }

func (c triggerStartClock) Now() time.Time { return c.now }

func TestSlackSimulationManagerUsesSlackWorkerSurface(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/internal/slack-worker/attachable-sessions", r.URL.Path)
		require.Equal(t, "Bearer slack-secret", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer api.Close()
	u, err := url.Parse(api.URL)
	require.NoError(t, err)
	previousPort := port
	port = u.Port()
	t.Cleanup(func() { port = previousPort })

	cfg := config.DefaultConfig()
	cfg.Worker.SlackAPIToken = "slack-secret"
	manager := newSlackTriggerSessionManager(cfg)
	_, err = manager.ListAttachableSlackSessions(t.Context(), slackbot.SlackSessionAssignment{
		BotID: "bot", WorkspaceID: "workspace", MemberID: "member",
	})
	require.NoError(t, err)
}

func TestAPITriggersUseStartEndpoint(t *testing.T) {
	var starts []entities.StartRequest
	var origins []executiontoken.ExecutionClaims
	clock := triggerStartClock{now: time.Now().Add(time.Minute)}
	schedules := schedule.NewKubernetesManager(fake.NewSimpleClientset(), "test").WithRuntime(clock, nil)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/internal/worker/sessions" {
			if len(origins) == 0 {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]string{{"id": origins[len(origins)-1].SessionID, "status": "active"}})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/start" {
			t.Errorf("trigger bypassed /start: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		claims, err := executiontoken.VerifyExecutionToken([]byte("secret"), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), time.Now())
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var start entities.StartRequest
		if err = json.NewDecoder(r.Body).Decode(&start); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		starts = append(starts, start)
		origins = append(origins, claims)
		if claims.ScheduleID != "" {
			if err = schedules.BeginClaim(r.Context(), claims.ScheduleID, claims.ExecutionID, claims.SessionID, claims.ExpiresAt); err != nil {
				t.Errorf("schedule claim rejected: %v", err)
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"session_id": claims.SessionID})
	}))
	defer api.Close()
	u, err := url.Parse(api.URL)
	require.NoError(t, err)
	previousPort := port
	port = u.Port()
	t.Cleanup(func() { port = previousPort })
	cfg := config.DefaultConfig()
	cfg.Worker.ControlAPIToken = "secret"
	cfg.Worker.ExecutionTokenSigningKey = "secret"
	manager := newTriggerSessionManager(cfg)

	due := time.Now().Add(time.Hour)
	require.NoError(t, schedules.Create(context.Background(), &schedule.Schedule{ID: "schedule", Name: "manual smoke", UserID: "owner", Scope: entities.ScopeUser, Status: schedule.ScheduleStatusActive, ScheduledAt: &due, Timezone: "UTC", SessionConfig: schedule.SessionConfig{Params: &entities.SessionParams{Oneshot: true, Message: "finish", SessionTTL: "2m"}}}))
	handler := schedule.NewHandlers(schedules, manager, nil).WithRuntime(clock, nil)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/schedules/schedule/trigger", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues("schedule")
	req.Header.Set("X-API-Key", "schedule-test")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, scheduleTriggerAuth{})(handler.TriggerSchedule)(c))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, starts, 1)
	require.Equal(t, "schedule", origins[0].ScheduleID)
	require.False(t, starts[0].Params.Oneshot)
	require.Equal(t, "2m", starts[0].Params.SessionTTL)
	var manual map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &manual))
	require.Equal(t, origins[0].SessionID, manual["session_id"])
	stored, err := schedules.Get(context.Background(), "schedule")
	require.NoError(t, err)
	require.Equal(t, origins[0].SessionID, stored.LastExecution.SessionID)
	require.Equal(t, stored.LastExecution.ExecutionID, origins[0].ExecutionID)
	require.NotEqual(t, origins[0].SessionID, origins[0].ExecutionID)

	// GitHub/custom receivers and webhook's manual trigger share this launcher.
	wh := entities.NewWebhook("webhook", "smoke", "owner", entities.WebhookTypeCustom)
	sc := entities.NewWebhookSessionConfig()
	sc.SetParams(&entities.SessionParams{Oneshot: true, SessionTTL: "2m"})
	sc.SetInitialMessageTemplate("finish {{.event}}")
	tr := entities.NewWebhookTrigger("trigger", "smoke")
	tr.SetSessionConfig(sc)
	repo := repositories.NewKubernetesWebhookRepository(fake.NewSimpleClientset(), "test")
	wh.SetTriggers([]entities.WebhookTrigger{tr})
	ctx := c.Request().Context()
	create, ok := auth.IssueWebhook[auth.WebhookCreate](ctx, wh.ID(), wh)
	require.True(t, ok)
	require.NoError(t, repo.Create(create.Bind(ctx), wh))
	execute, ok := auth.IssueWebhook[auth.WebhookExecute](ctx, wh.ID(), wh)
	require.True(t, ok)
	service := webhook.NewWebhookSessionService(repo, manager, nil)
	payload := []byte(`{"event":"test"}`)
	id, reused, err := service.CreateSessionFromWebhook(execute.Bind(ctx), webhook.SessionCreationParams{Webhook: wh, Trigger: &tr, Tags: map[string]string{"webhook_id": "webhook", "trigger_id": "trigger"}, Payload: map[string]interface{}{"event": "test"}, RawPayload: payload, MountPayload: true})
	require.NoError(t, err)
	require.False(t, reused)
	require.Len(t, starts, 2)
	require.Equal(t, origins[1].SessionID, id)
	require.Equal(t, "webhook", origins[1].WebhookID)
	require.Equal(t, "owner", origins[1].UserID)
	require.False(t, starts[1].Params.Oneshot)
	require.Equal(t, "2m", starts[1].Params.SessionTTL)
	require.Equal(t, "finish test", starts[1].Params.Message)
	require.Equal(t, payload, starts[1].WebhookPayload)
}
