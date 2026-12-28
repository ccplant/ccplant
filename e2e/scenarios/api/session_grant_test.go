//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionGrant(t *testing.T) {
	pool := os.Getenv("E2E_PARAM_POOL")
	if pool == "" || os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Fatal("live_session and dedicated pool required")
	}
	owner := client(t)
	checkForwardingBoundary(t, owner)
	tag := apitest.UniqueName()
	input := map[string]any{"scope": "user", "tags": map[string]string{"e2e_run": tag}, "params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m", "docker": map[string]any{"enabled": false}}}
	generic, _ := userFileToken(t, owner, "", "session:create", "session:read", "session:update", "session:delete", "admin")
	check := func(actor *apitest.Client, method, path string, body any, codes ...int) {
		t.Helper()
		if err := actor.Do(t.Context(), method, path, body, nil, codes...); err != nil {
			t.Fatal(err)
		}
	}
	check(generic, http.MethodPost, "/start?dry_run=true", input, 403)
	check(generic, http.MethodGet, "/search", nil, 403)
	check(generic, http.MethodGet, "/admin/session-usage/dashboard", nil, 403)
	// The extended list and its subscription must enforce the same permission as session/list.
	listMeta := map[string]any{"jetbrains": map[string]any{"air": map[string]any{"list": map[string]any{}}}}
	for _, method := range []string{
		"initialize", "session/list", "_session/batch_get", "_session/list/subscribe",
		"_session/list/unsubscribe", "_session/rename", "_session/archive", "_session/unarchive",
	} {
		check(generic, http.MethodPost, "/acp", map[string]any{
			"id": 1, "jsonrpc": "2.0", "method": method, "params": map[string]any{"_meta": listMeta},
		}, 403)
	}
	check(generic, http.MethodGet, "/acp?subscriptionId=unknown", nil, 403)
	starter, _ := userFileToken(t, owner, "", "session:start", "session_pool:use", "session_profile:read", "credentials:use")
	var started searchSession
	request(t, starter, http.MethodPost, "/start", input, &started, 200, 201, 202)
	if started.SessionID == "" {
		t.Fatal("missing public id")
	}
	path := "/sessions/" + url.PathEscape(started.SessionID)
	t.Cleanup(func() { deleteAndWaitForNoRunnerOwner(t, owner, path, started.SessionID, 2*time.Minute) })
	waitForSessionStatus(t, owner, tag, started.SessionID, 4*time.Minute, "active", "running", "stable")
	status := "/" + url.PathEscape(started.SessionID) + "/status"
	check(generic, http.MethodGet, status, nil, 403)
	check(generic, http.MethodDelete, path, nil, 403)
	check(starter, http.MethodGet, status, nil, 403)
	reader, revoke := userFileToken(t, owner, "", "session:status", "session:search", "session:acp_initialize")
	check(reader, http.MethodGet, status, nil, 200)
	check(reader, http.MethodPost, "/acp", map[string]any{"id": 1, "jsonrpc": "2.0", "method": "initialize"}, 200)
	requirePublicRoute(t, reader, tag, started.SessionID)
	check(reader, http.MethodGet, path+"/restart", nil, 403)
	check(reader, http.MethodPost, path+"/pause", map[string]any{}, 403)
	check(reader, http.MethodGet, "/"+url.PathEscape(started.SessionID)+"/messages", nil, 403)
	check(reader, http.MethodDelete, path, nil, 403)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, 201)
	if team.ID == "" {
		t.Fatal("missing team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	outsider, _ := userFileToken(t, owner, team.ID, "session:status", "session:terminate", "session:search")
	check(outsider, http.MethodGet, status, nil, 403, 404)
	check(outsider, http.MethodDelete, path, nil, 403, 404)
	var visible struct {
		Sessions []searchSession `json:"sessions"`
	}
	request(t, outsider, http.MethodGet, "/search?scope=team&team_id="+url.QueryEscape(team.ID)+"&tag.e2e_run="+url.QueryEscape(tag), nil, &visible, 200)
	if len(visible.Sessions) > 0 {
		t.Fatal("personal session visible to team")
	}
	check(owner, http.MethodDelete, revoke, nil, 204)
	check(reader, http.MethodGet, status, nil, 401)
	check(owner, http.MethodGet, status, nil, 200)
}

// Forwarded metadata alone never authenticates a service on the public API.
func checkForwardingBoundary(t *testing.T, c *apitest.Client) {
	t.Helper()
	for _, path := range []string{"/settings/" + apitest.UniqueName(), "/schedules", "/webhooks"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.BaseURL+path, nil)
		if err != nil {
			t.Fatal("invalid forwarding test request")
		}
		req.Header.Set("X-Forwarded-User", "preview-fixture")
		req.Header.Set("X-Forwarded-Team", "preview-fixture")
		resp, err := c.HTTP.Do(req)
		if err != nil {
			t.Fatal("forwarding test failed")
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			t.Fatalf("forwarded headers on %s returned %d", path, resp.StatusCode)
		}
	}
}
