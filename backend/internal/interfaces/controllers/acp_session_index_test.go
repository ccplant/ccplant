package controllers_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"

	"github.com/labstack/echo/v4"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

func TestACPIndexScopeAndStableCursor(t *testing.T) {
	now := time.Now()
	cwd := "/workspace/test"
	sessions := make(map[string]*fakeSession)
	for _, id := range []string{"a", "b", "c", "foreign", "pi"} {
		sessions[id] = &fakeSession{id: id, userID: "alice", scope: entities.ScopeUser, updatedAt: now, tags: map[string]string{"cwd": cwd}}
	}
	sessions["foreign"].userID = "bob"
	sessions["pi"].request = &entities.RunServerRequest{AgentType: "pi"}
	e, ctrl, _ := newEchoWithACP(sessions)
	call := func(method string, params any) map[string]any {
		t.Helper()
		ctx, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody(method, params), "alice")
		require.NoError(t, ctrl.HandleRPC(ctx))
		return parseRPCResponse(t, rec)
	}
	list := func(dir, cursor string, limit int) map[string]any {
		return call("session/list", map[string]any{"cwd": dir, "cursor": cursor, "_meta": map[string]any{
			"jetbrains": map[string]any{"air": map[string]any{"list": map[string]any{"limit": limit}}},
		}})
	}
	first := list(cwd, "", 1)["result"].(map[string]any)
	require.Equal(t, "a", first["sessions"].([]any)[0].(map[string]any)["sessionId"])
	cursor := first["nextCursor"].(string)
	delete(sessions, "a")
	next := list(cwd, cursor, 1)["result"].(map[string]any)
	require.Equal(t, "b", next["sessions"].([]any)[0].(map[string]any)["sessionId"])
	require.Contains(t, list("/other", cursor, 1), "error")
	require.Contains(t, list(cwd, "", 0), "error")
	require.Contains(t, call("_session/batch_get", map[string]any{"sessionIds": []string{"b", "b"}}), "error")
	batch := call("_session/batch_get", map[string]any{"sessionIds": []string{"foreign", "pi", "absent", "c", "b"}})
	rows := batch["result"].(map[string]any)["sessions"].([]any)
	require.Len(t, rows, 2)
	require.Equal(t, "c", rows[0].(map[string]any)["sessionId"])
	require.Equal(t, "b", rows[1].(map[string]any)["sessionId"])
}

func TestACPIndexRoutedMutations(t *testing.T) {
	e, _, creator := newEchoWithACP(nil)
	repo := &fakeACPRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public", RemoteSessionID: "private", UserID: "alice", Scope: "user", Transport: repositories.SessionRouteTransportDirectRuntime,
		AgentType: "claude-acp", StartedAt: time.Now(), Annotations: entities.SessionAnnotations{RunningTask: "keep"},
	}}
	ctrl := controllers.NewACPController(&testSessionManagerProvider{mgr: &fakeSessionManager{}}, creator, repo)
	call := func(user string, update bool, method string, params map[string]string) map[string]any {
		t.Helper()
		ctx, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody(method, params), user)
		auth.GetAuthorizationContext(ctx).PersonalScope.CanUpdate = update
		require.NoError(t, ctrl.HandleRPC(ctx))
		return parseRPCResponse(t, rec)
	}
	params := map[string]string{"sessionId": "public", "title": "  New  title  "}
	require.Equal(t, float64(-32002), call("bob", true, "_session/rename", params)["error"].(map[string]any)["code"])
	require.Equal(t, float64(-32603), call("alice", false, "_session/rename", params)["error"].(map[string]any)["code"])
	require.Contains(t, call("alice", true, "_session/rename", params), "result")
	require.Equal(t, "New title", repo.route.Annotations.Description)
	require.Equal(t, "keep", repo.route.Annotations.RunningTask)
	for range 2 {
		require.Contains(t, call("alice", true, "_session/archive", params), "result")
	}
	require.True(t, repo.route.Annotations.ACPArchived)
	require.Contains(t, call("alice", true, "_session/unarchive", params), "result")
	require.False(t, repo.route.Annotations.ACPArchived)
	require.Empty(t, creator.deleted)
}

func TestACPIndexSubscriptionStream(t *testing.T) {
	e, _, creator := newEchoWithACP(nil)
	repo := &fakeACPRouteRepo{route: &repositories.SessionRoute{
		SessionID: "public", UserID: "alice", Scope: "user", Tags: map[string]string{"cwd": "/work"},
		AgentType: "codex-acp", StartedAt: time.Now(),
	}}
	ctrl := controllers.NewACPController(&testSessionManagerProvider{mgr: &fakeSessionManager{}}, creator, repo)
	subscribe, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody("_session/list/subscribe", map[string]string{"cwd": "/work"}), "alice")
	require.NoError(t, ctrl.HandleRPC(subscribe))
	id := parseRPCResponse(t, rec)["result"].(map[string]any)["subscriptionId"].(string)
	rename, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody("_session/rename", map[string]string{"sessionId": "public", "title": "Changed before connection"}), "alice")
	auth.GetAuthorizationContext(rename).PersonalScope.CanUpdate = true
	require.NoError(t, ctrl.HandleRPC(rename))
	require.Contains(t, parseRPCResponse(t, rec), "result")

	e.GET("/acp", func(ctx echo.Context) error {
		ctx.Set("authz_context", &auth.AuthorizationContext{PersonalScope: auth.PersonalScopeAuth{
			UserID: ctx.Request().Header.Get("X-Test-User"), CanRead: true,
		}})
		authenticateSessionFixture(ctx)
		return ctrl.HandleSessionSSE(ctx)
	})
	srv := httptest.NewServer(e)
	defer srv.Close()
	rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	get := func(user string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(rctx, http.MethodGet, srv.URL+"/acp?subscriptionId="+id, nil)
		require.NoError(t, err)
		req.Header.Set("X-Test-User", user)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	require.Equal(t, http.StatusNotFound, get("bob").StatusCode)
	resp := get("alice")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		var event struct {
			Method string `json:"method"`
			Params struct {
				ID       string `json:"subscriptionId"`
				Sessions []struct {
					ID    string `json:"sessionId"`
					Title string `json:"title"`
				} `json:"sessions"`
			} `json:"params"`
		}
		require.NoError(t, json.Unmarshal([]byte(data), &event))
		require.Equal(t, "_session/list/changes", event.Method)
		require.Equal(t, id, event.Params.ID)
		require.Len(t, event.Params.Sessions, 1)
		require.Equal(t, "public", event.Params.Sessions[0].ID)
		require.Equal(t, "Changed before connection", event.Params.Sessions[0].Title)
		unsubscribe, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody("_session/list/unsubscribe", map[string]string{"subscriptionId": id}), "alice")
		require.NoError(t, ctrl.HandleRPC(unsubscribe))
		require.Contains(t, parseRPCResponse(t, rec), "result")
		for scanner.Scan() {
		}
		require.NoError(t, scanner.Err())
		return
	}
	t.Fatal("subscription did not deliver the change")
}
