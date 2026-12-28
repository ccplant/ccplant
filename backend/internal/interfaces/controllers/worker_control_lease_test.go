package controllers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
)

func TestWorkerLeaseAcquireRenewRelease(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	redisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, nil).WithLeases(schedule.NewRedisLeaseClient(redisClient))
	call := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/internal/worker/leases/test", strings.NewReader(body))
		req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := echo.New().NewContext(req, rec)
		ctx.SetParamNames("leaseName")
		ctx.SetParamValues("agentapi:leader:default:agentapi-schedule-worker")
		require.NoError(t, controller.Authenticate(controller.Lease)(ctx))
		return rec
	}

	require.JSONEq(t, `{"acquired":true}`, call(`{"action":"acquire","identity":"one","duration_ms":10000}`).Body.String())
	require.JSONEq(t, `{"acquired":false}`, call(`{"action":"acquire","identity":"two","duration_ms":10000}`).Body.String())
	require.JSONEq(t, `{"acquired":true}`, call(`{"action":"renew","identity":"one","duration_ms":10000}`).Body.String())
	require.JSONEq(t, `{"acquired":false}`, call(`{"action":"release","identity":"two"}`).Body.String())
	require.JSONEq(t, `{"acquired":true}`, call(`{"action":"release","identity":"one"}`).Body.String())
	require.JSONEq(t, `{"acquired":true}`, call(`{"action":"acquire","identity":"two","duration_ms":10000}`).Body.String())
}

type stockManager struct {
	*fakeSessionManager
	calls []string
}

func (s *stockManager) CountStockSessions(_ context.Context, dind bool) (int, error) {
	if dind {
		s.calls = append(s.calls, "count")
	}
	return 2, nil
}
func (s *stockManager) CreateStockSession(_ context.Context, dind bool) error {
	if dind {
		s.calls = append(s.calls, "create")
	}
	return nil
}
func (s *stockManager) PurgeStaleStockSessions(context.Context) error {
	s.calls = append(s.calls, "purge")
	return nil
}

func TestWorkerRoleAndNamespace(t *testing.T) {
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	manager := &stockManager{fakeSessionManager: &fakeSessionManager{}}
	wc := controllers.NewWorkerControlController(manager, "control", "", nil, nil).WithSlackWorkerToken("slack").WithLeases(schedule.NewRedisLeaseClient(client)).WithLeaseNamespace("ns")
	e := echo.New()
	e.POST("/internal/worker/leases/:leaseName", wc.Lease, wc.Authenticate)
	e.POST("/internal/slack-worker/leases/:leaseName", wc.SlackLease, wc.AuthenticateSlack)
	e.Any("/internal/worker/stock", wc.Stock, wc.Authenticate)
	call := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Service", "worker")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		require.Equal(t, want, rec.Code, path)
		return rec
	}
	for _, op := range []struct {
		method string
		status int
	}{{"GET", 200}, {"POST", 201}, {"DELETE", 204}} {
		for _, token := range []string{"slack", "admin", ""} {
			call(op.method, "/internal/worker/stock?dind=true", token, "", 401)
		}
		call(op.method, "/internal/worker/stock?dind=true", "control", "", op.status)
	}
	require.Equal(t, []string{"count", "create", "purge"}, manager.calls)
	const worker = "/internal/worker/leases/"
	const slack = "/internal/slack-worker/leases/"
	const prefix = "agentapi:leader:ns:"
	const socket = prefix + "agentapi-slackbot-socket-default"
	const scheduleKey = prefix + schedule.ScheduleWorkerLeaseName
	const acquire = `{"action":"acquire","identity":"one","duration_ms":1000}`
	call("POST", worker+scheduleKey, "slack", acquire, 401)
	call("POST", slack+socket, "control", acquire, 401)
	call("POST", worker+socket, "control", acquire, 403)
	call("POST", slack+scheduleKey, "slack", acquire, 403)
	for _, key := range []string{"unrelated", prefix + schedule.SessionAllocatorLeaseName, prefix + "agentapi-slackbot-socket-x:y", "agentapi:leader:other:agentapi-schedule-worker", "agentapi:leader:other:agentapi-slackbot-socket-default"} {
		call("POST", worker+key, "control", acquire, 403)
		call("POST", slack+key, "slack", acquire, 403)
	}
	call("POST", worker+scheduleKey, "control", `{"action":"acquire","identity":"one","duration_ms":9223372036854775807}`, 400)
	require.Empty(t, redisServer.Keys())
	for _, name := range []string{schedule.ScheduleWorkerLeaseName, schedule.SessionTTLWorkerLeaseName, schedule.StockInventoryWorkerLeaseName} {
		call("POST", worker+prefix+name, "control", acquire, 200)
	}
	call("POST", slack+socket, "slack", acquire, 200)
	redisServer.FastForward(2 * time.Second)
	require.JSONEq(t, `{"acquired":false}`, call("POST", slack+socket, "slack", `{"action":"renew","identity":"one","duration_ms":1000}`, 200).Body.String())
}

type workerCredentialResolver struct {
	owner  string
	reads  int
	onRead func()
}

func (r *workerCredentialResolver) GetSettingsSecretValue(_ context.Context, owner, _, _ string) (string, error) {
	r.owner = owner
	r.reads++
	if r.onRead != nil {
		r.onRead()
	}
	return "fixture", nil
}
func (r *workerCredentialResolver) GetBotToken(context.Context, string, string) (string, error) {
	r.reads++
	return "fixture", nil
}

func TestWorkerCredentialDisclosure(t *testing.T) {
	bot := entities.NewSlackBot("id", "name", "user")
	bot.SetOwnership(entities.ScopeTeam, "creator", "team")
	bot.SetSettingsSecret("ref", "bot", "app")
	resolver := &workerCredentialResolver{}
	repo := &scopedSlackBotRepo{bot: bot}
	wc := controllers.NewWorkerControlController(&fakeSessionManager{}, "control", "", nil, nil).WithSlackWorkerToken("slack").WithSlackBots(repo, resolver)
	e := echo.New()
	e.GET("/control/:id", wc.GetSlackBotCredentials, wc.Authenticate)
	e.GET("/slack/:id", wc.GetSlackBotCredentials, wc.AuthenticateSlack)
	call := func(role, id string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/"+role+"/"+id+"?owner=other", nil)
		r.Header.Set("Authorization", "Bearer "+role)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		require.Equal(t, want, rec.Code)
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		if want != 200 {
			require.Empty(t, rec.Body.String())
		}
	}
	call("control", "id", 403)
	call("slack", "other", 404)
	bot.SetTeamID("")
	call("slack", "id", 403)
	require.Zero(t, resolver.reads)
	bot.SetTeamID("team")
	call("slack", "id", 200)
	require.Equal(t, "team", resolver.owner)
	resolver.onRead = func() { bot.SetStatus(entities.SlackBotStatusPaused) }
	call("slack", "id", 403)
	resolver.onRead = nil
	call("slack", "id", 403)
	bot.SetStatus(entities.SlackBotStatusActive)
	resolver.onRead = func() { bot.SetTeamID("other") }
	call("slack", "id", 403)
	resolver.onRead = nil
	bot.SetBotTokenSecretName("agentapi-worker-control")
	call("slack", "id", 403)
	bot.SetSettingsSecret("", "", "")
	bot.SetBotTokenSecretName("agentapi-slackbot-other")
	call("slack", "id", 403)
	require.Equal(t, 6, resolver.reads)
}
