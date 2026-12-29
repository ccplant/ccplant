package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	store "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"k8s.io/client-go/kubernetes/fake"
)

type completionRoutes struct {
	repositories.SessionRouteRepository
	items map[string]*repositories.SessionRoute
}

func (r *completionRoutes) Get(_ context.Context, id string) (*repositories.SessionRoute, error) {
	return r.items[id], nil
}

func (r *completionRoutes) Save(_ context.Context, item *repositories.SessionRoute) error {
	r.items[item.SessionID] = item
	return nil
}

type completionTunnel struct {
	code     int
	requests []string
}

func (*completionTunnel) IsConnected(context.Context, string) bool { return true }

func (t *completionTunnel) Do(_ context.Context, manager, session, remote string, req *http.Request) (*http.Response, error) {
	if manager != "target" || session != "target" || remote != "remote-target" || req.Method != "POST" || req.URL.Path != "/internal/session-completion" {
		return nil, errors.New("unexpected completion route")
	}
	data, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	t.requests = append(t.requests, string(data))
	if t.code == 0 {
		return nil, errors.New("lost response")
	}
	return &http.Response{StatusCode: t.code, Body: http.NoBody}, nil
}

func completionRoute(id string) *repositories.SessionRoute {
	return &repositories.SessionRoute{SessionID: id, RemoteSessionID: "remote-" + id, Scope: "user", UserID: "alice",
		Generation: 3, RuntimeTokenHash: runtimeTokenHash("fixture"), Status: "active", StatusUpdatedAt: time.Now(),
		Transport: repositories.SessionRouteTransportDirectRuntime}
}

func completionFixture() (*SessionController, *completionRoutes, *completionTunnel) {
	r := &completionRoutes{items: map[string]*repositories.SessionRoute{"target": completionRoute("target")}}
	tunnel := &completionTunnel{code: http.StatusAccepted}
	repo := store.NewSessionCompletionRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "ns")
	c := NewSessionController(nil, &previewSessionCreator{allowCreate: true}, WithSessionRouteRepository(r), WithESMControlTunnel(tunnel),
		WithSessionCompletions(repo, func(_ context.Context, owner, token string) (bool, error) {
			return owner == "alice" && token != "revoked", nil
		}))
	return c, r, tunnel
}

func completionContext(method, url, body, user string) (echo.Context, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser(entities.UserID(user), entities.UserTypeRegular, user),
		PersonalScope: auth.PersonalScopeAuth{UserID: user, CanRead: true, CanCreate: true}})
	authenticateSessionFixture(ctx)
	return ctx, rec
}

func completionReport(t *testing.T, runtime *SessionRuntimeController, id, token, outcome string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/internal/session-runtime/"+id+"/status?generation=3",
		strings.NewReader(`{"status":"stable","initial_outcome":"`+outcome+`","target_session_id":"injected"}`))
	req.Header.Set("Content-Type", echo.MIMEApplicationJSON)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues(id)
	if err := runtime.UpdateStatus(ctx); err != nil {
		ctx.Error(err)
	}
	return rec
}

const completionStart = `{"params":{"message":"sensitive source prompt"},"on_completion":{"target_session_id":"target"}}`

func TestSessionCompletionProvisionerToIdleTarget(t *testing.T) {
	c, r, tunnel := completionFixture()
	ctx, rec := completionContext("POST", "/start", completionStart, "alice")
	require.NoError(t, c.StartSession(ctx))
	require.Equal(t, 200, rec.Code)
	require.Nil(t, c.sessionCreator.(*previewSessionCreator).request.OnCompletion)
	var result map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	id := result["session_id"]
	require.NotEmpty(t, id)
	r.items[id] = completionRoute(id)
	runtime := NewSessionRuntimeController(&runtimeControllerStore{}, r, c)
	require.Equal(t, 401, completionReport(t, runtime, id, "bad", "completed").Code)
	require.Equal(t, 400, completionReport(t, runtime, id, "fixture", "running").Code)
	require.Equal(t, 204, completionReport(t, runtime, id, "fixture", "").Code)
	c.processCompletions(t.Context())
	require.Empty(t, tunnel.requests, "stable at boot is not completion")
	entry, err := c.completions.repo.Get(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, "pending", entry.State)
	for _, outcome := range []string{"completed", "completed", "cancelled"} {
		resp := completionReport(t, runtime, id, "fixture", outcome)
		require.Equal(t, 204, resp.Code)
		require.Equal(t, outcome, resp.Header().Get("X-CCPlant-Completion-Ack"))
	}
	for _, status := range []string{"running", "suspending", "suspended", "resuming"} {
		r.items["target"].Status = status
		c.processCompletions(t.Context())
		require.Empty(t, tunnel.requests)
	}
	r.items["target"].Status = "active"
	for _, code := range []int{409, 0, 200} {
		tunnel.code = code
		c.processCompletions(t.Context())
	}
	c.processCompletions(t.Context())
	require.Len(t, tunnel.requests, 3)
	require.Equal(t, tunnel.requests[0], tunnel.requests[1])
	require.Equal(t, tunnel.requests[0], tunnel.requests[2])
	require.Contains(t, tunnel.requests[0], "/sessions/"+id)
	require.Contains(t, tunnel.requests[0], "completed")
	require.NotContains(t, tunnel.requests[0], "sensitive")
	require.NotContains(t, tunnel.requests[0], "on_completion")
	for _, user := range []string{"alice", "bob"} {
		status, rr := completionContext("GET", "/sessions/"+id+"/completion", "", user)
		status.SetParamNames("sessionId")
		status.SetParamValues(id)
		err := c.CompletionStatus(status)
		if user == "bob" {
			require.ErrorIs(t, err, echo.ErrNotFound)
			continue
		}
		require.NoError(t, err)
		require.Contains(t, rr.Body.String(), `"state":"delivered"`)
		require.NotContains(t, rr.Body.String(), "owner_id")
		require.NotContains(t, rr.Body.String(), "token_id")
	}
}

func TestSessionCompletionStartGuards(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		target     func(*repositories.SessionRoute)
	}{
		{"blank", strings.Replace(completionStart, "sensitive source prompt", "", 1), nil},
		{"reuse", strings.Replace(completionStart, "{", `{"reuse_session":true,`, 1), nil},
		{"restored", strings.Replace(completionStart, "{", `{"workspace_id":"old",`, 1), nil},
		{"team", completionStart, func(r *repositories.SessionRoute) { r.Scope = "team"; r.TeamID = "org/team" }},
		{"other", completionStart, func(r *repositories.SessionRoute) { r.UserID = "bob" }},
		{"deleted", completionStart, func(r *repositories.SessionRoute) { r.DeletionRequestID = "deleting" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, r, _ := completionFixture()
			if tc.target != nil {
				tc.target(r.items["target"])
			}
			ctx, _ := completionContext("POST", "/start", tc.body, "alice")
			require.Error(t, c.StartSession(ctx))
			require.False(t, c.sessionCreator.(*previewSessionCreator).createCalled)
		})
	}
	c, _, _ := completionFixture()
	ctx, _ := completionContext("POST", "/start?dry_run=true", completionStart, "alice")
	require.NoError(t, c.StartSession(ctx))
	require.Error(t, c.validateCompletion(ctx, "target", "alice", "target", c.sessionCreator.(*previewSessionCreator).request))
	entries, err := c.completions.repo.Pending(t.Context())
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestSessionCompletionRechecksAndRecovers(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"revoked", "permission_revoked"}, {"transferred", "permission_revoked"}, {"source_transfer", "permission_revoked"},
		{"deleted", "target_deleted"}, {"crashed", ""}, {"restarted", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, r, tunnel := completionFixture()
			r.items["source"] = completionRoute("source")
			entry := store.SessionCompletion{SourceID: "source", TargetID: "target", OwnerID: "alice", State: "ready", Outcome: "cancelled"}
			switch tc.name {
			case "revoked":
				entry.TokenID = "revoked"
			case "transferred":
				r.items["target"].UserID = "bob"
			case "source_transfer":
				r.items["source"].UserID = "bob"
			case "deleted":
				delete(r.items, "target")
			case "crashed":
				entry.State = "pending"
				entry.Outcome = ""
				r.items["source"].Status = "terminated"
			case "restarted":
				entry.State = "sending"
				entry.UpdatedAt = time.Now().Add(-2 * time.Minute)
			}
			require.NoError(t, c.completions.repo.Create(t.Context(), entry))
			c.processCompletions(t.Context())
			c.processCompletions(t.Context())
			got, err := c.completions.repo.Get(t.Context(), "source")
			require.NoError(t, err)
			require.Equal(t, tc.reason, got.Reason)
			if tc.reason != "" {
				require.Equal(t, "undeliverable", got.State)
				require.Empty(t, tunnel.requests)
			} else {
				require.Equal(t, "delivered", got.State)
				require.Len(t, tunnel.requests, 1)
				if tc.name == "crashed" {
					require.Equal(t, "interrupted", got.Outcome)
				}
			}
		})
	}
}

func TestSessionCompletionResultOnlyRetryAndNoPublicInjection(t *testing.T) {
	c, routes, _ := completionFixture()
	src := completionRoute("source")
	src.Status = "suspended"
	routes.items[src.SessionID] = src
	require.NoError(t, c.completions.repo.Create(t.Context(), store.SessionCompletion{SourceID: "source", TargetID: "target", OwnerID: "alice", State: "pending"}))
	runtime := NewSessionRuntimeController(&runtimeControllerStore{}, routes, c)
	req := httptest.NewRequest(http.MethodPost, "/internal/session-runtime/source/status?generation=3", strings.NewReader(`{"initial_outcome":"failed"}`))
	req.Header.Set("Content-Type", echo.MIMEApplicationJSON)
	req.Header.Set("Authorization", "Bearer fixture")
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("source")
	require.NoError(t, runtime.UpdateStatus(ctx))
	require.Equal(t, "failed", rec.Header().Get("X-CCPlant-Completion-Ack"))
	require.Equal(t, "suspended", src.Status)
	got, err := c.completions.repo.Get(t.Context(), src.SessionID)
	require.NoError(t, err)
	require.Equal(t, "failed", got.Outcome)
	require.Equal(t, "ready", got.State)

	public, _ := completionContext("POST", "/target/internal/session-completion", "{}", "alice")
	public.SetParamNames("sessionId", "*")
	public.SetParamValues("target", "internal/session-completion")
	var failure *echo.HTTPError
	require.ErrorAs(t, c.RouteToSession(public), &failure)
	require.Equal(t, http.StatusNotFound, failure.Code)
}

// Simulate a storage outage after the runtime observed the terminal response.
type completionWriteOutage struct {
	kvstore.Store
	unavailable bool
}

func (s *completionWriteOutage) Update(ctx context.Context, record kvstore.Record) (kvstore.Record, error) {
	if s.unavailable {
		return kvstore.Record{}, errors.New("storage unavailable")
	}
	return s.Store.Update(ctx, record)
}

func TestSessionCompletionAckRequiresDurableResult(t *testing.T) {
	c, routes, tunnel := completionFixture()
	storage := &completionWriteOutage{Store: kvstore.NewKubernetesStore(fake.NewSimpleClientset()), unavailable: true}
	c.completions.repo = store.NewSessionCompletionRepository(storage, "ns")
	routes.items["source"] = completionRoute("source")
	require.NoError(t, c.completions.repo.Create(t.Context(), store.SessionCompletion{
		SourceID: "source", TargetID: "target", OwnerID: "alice", State: "pending",
	}))
	runtime := NewSessionRuntimeController(&runtimeControllerStore{}, routes, c)
	first := completionReport(t, runtime, "source", "fixture", "completed")
	require.Equal(t, http.StatusServiceUnavailable, first.Code)
	require.Empty(t, first.Header().Get("X-CCPlant-Completion-Ack"))
	c.processCompletions(t.Context())
	require.Empty(t, tunnel.requests)
	storage.unavailable = false
	retry := completionReport(t, runtime, "source", "fixture", "completed")
	require.Equal(t, http.StatusNoContent, retry.Code)
	require.Equal(t, "completed", retry.Header().Get("X-CCPlant-Completion-Ack"))

	// Dispatch from a different API instance, with no in-memory wakeup.
	other, _, otherTunnel := completionFixture()
	other.sessionRouteRepo = routes
	other.completions.repo = store.NewSessionCompletionRepository(storage, "ns")
	other.processCompletions(t.Context())
	c.processCompletions(t.Context())
	require.Len(t, otherTunnel.requests, 1)
	require.Empty(t, tunnel.requests)
}
