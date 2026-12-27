package controllers

import (
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	esm "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	queue "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSessionGrantBinding(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/session-1/status", nil)
	c := echo.New().NewContext(req, httptest.NewRecorder())
	c.SetParamNames("sessionId")
	c.SetParamValues("session-1")
	op := entities.PermissionSessionStatus
	target := sessionTarget{"session-1", "owner", "team", "a"}
	_, ok := grantSession(c, op, target)
	require.False(t, ok)
	authenticateShareTest(t, c, entities.NewServiceAccountUser("reader", "a", []entities.Permission{op}))
	g, ok := grantSession(c, op, target)
	require.True(t, ok)
	require.False(t, g.matches(c, entities.PermissionSessionTerminate, target))
	other := target
	other.team = "b"
	require.False(t, g.matches(c, op, other))
	_, ok = grantSession(c, op, other)
	require.False(t, ok)
	c.SetParamValues("z")
	require.False(t, g.matches(c, op, target))
	c.SetParamValues("session-1")
	req = c.Request()
	c.SetRequest(req.Clone(req.Context()))
	require.False(t, g.matches(c, op, target))
	c.SetRequest(req.WithContext(authzscope.WithoutPrincipal(req.Context())))
	_, ok = grantSession(c, op, target)
	require.False(t, ok)
	require.ErrorIs(t, (&ACPController{}).HandleTrustedSessionSSE(c), echo.ErrForbidden)
}

func TestSessionGrantLifecycleDelivery(t *testing.T) {
	r := &repositories.SessionRoute{SessionID: "public", RemoteSessionID: "runner", Status: "resuming", Generation: 2}
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := queue.NewRedisStore(client)
	c := &SessionRuntimeController{routes: &runtimeRouteRepo{route: r}, store: store}
	clear, err := queue.NewTunnel(store).StageResume(t.Context(), "public", "ref", "fixture", []byte(`{"session":{"id":"public"}}`))
	require.NoError(t, err)
	defer clear()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer fixture")
	grant := runtimeGrant{request: req, generation: 2, allocation: "a"}
	cmd := esm.Command{Method: "POST", SessionID: "public", ManagerID: "public", RemoteSessionID: "runner", Deadline: time.Now().Add(time.Minute), Path: esm.RuntimeLifecyclePath, Body: []byte(`{"operation":"resume","generation":2,"allocation_id":"a","request_id":"ref"}`)}
	original := cmd
	require.True(t, c.prepareLifecycle(t.Context(), grant, r, &cmd))
	require.Contains(t, string(cmd.Body), "settings")
	cmd = original
	stale := grant
	stale.allocation = "old"
	require.False(t, c.prepareLifecycle(t.Context(), stale, r, &cmd))
	stale = grant
	stale.generation++
	require.False(t, c.prepareLifecycle(t.Context(), stale, r, &cmd))
	cmd.Body = []byte(`{"operation":"restart","generation":2,"allocation_id":"a","request_id":"ref","settings":{}}`)
	require.False(t, c.prepareLifecycle(t.Context(), grant, r, &cmd))
}
