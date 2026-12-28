//go:build e2e

package api_test

import (
	"github.com/ccplant/ccplant/e2e/pkg/apitest"
	"net/http"
	"net/url"
	"os"
	"testing"
)

func TestGitHubConnectionGrant(t *testing.T) {
	owner := client(t)
	pool := os.Getenv("E2E_PARAM_POOL")
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL is required")
	}
	var conn struct {
		ID string `json:"id"`
	}
	org := "e2e-" + apitest.UniqueName()
	request(t, owner, http.MethodPost, "/admin/github-connections", map[string]any{"name": org, "auth_type": "github_app_user", "base_url": "https://github.com", "api_url": "https://api.github.com", "test_mode": true, "organizations": []string{org}}, &conn, http.StatusCreated)
	if conn.ID == "" {
		t.Fatal("missing test connection")
	}
	path := "/admin/github-connections/" + url.PathEscape(conn.ID)
	cleanupAuthorizationResource(t, owner, path)
	generic, _ := userFileToken(t, owner, "", "admin", "session:start", "session:read", "session_pool:use")
	reader, revoke := userFileToken(t, owner, "", "admin", "github_connection:read")
	noPool, _ := userFileToken(t, owner, "", "session:start", "session:read", "github_connection:use")
	use, _ := userFileToken(t, owner, "", "session:start", "session:read", "github_connection:use", "session_pool:use")
	check := func(actor *apitest.Client, method, target string, body any, status int) {
		t.Helper()
		if err := actor.Do(t.Context(), method, target, body, nil, status); err != nil {
			t.Fatalf("%s %s expected %d", method, target, status)
		}
	}
	check(generic, http.MethodGet, path, nil, 403)
	check(reader, http.MethodGet, path, nil, 200)
	check(reader, http.MethodPatch, path, map[string]any{"enabled": false}, 403)
	check(use, http.MethodGet, path, nil, 403)
	start := map[string]any{"scope": "user", "params": map[string]string{"connection_id": conn.ID, "pool": pool, "agent_type": "claude-acp"}}
	check(generic, http.MethodPost, "/start?dry_run=true", start, 403)
	check(noPool, http.MethodPost, "/start?dry_run=true", start, 403)
	check(use, http.MethodPost, "/start?dry_run=true", start, 200)
	check(owner, http.MethodDelete, revoke, nil, 204)
	check(reader, http.MethodGet, path, nil, 401)
}
