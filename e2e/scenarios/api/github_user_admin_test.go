//go:build e2e

package api_test

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func githubFixtureServer(t *testing.T) (apitest.Client, string) {
	t.Helper()
	binary := os.Getenv("E2E_PROXY_SERVER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_PROXY_SERVER_BINARY to an absolute ccplant-server executable path")
	}

	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var result map[string]any
		switch r.URL.Path {
		case "/user":
			switch r.Header.Get("Authorization") {
			case "token gho_fixture_admin":
				result = map[string]any{"id": 12345678, "login": "renamed-admin"}
			case "token gho_fixture_member":
				result = map[string]any{"id": 12345679, "login": "member"}
			case "token gho_fixture_outsider":
				result = map[string]any{"id": 12345680, "login": "outsider"}
			}
		case "/orgs/example/teams/members/memberships/member":
			if r.Header.Get("Authorization") == "token gho_fixture_member" {
				result = map[string]any{"state": "active", "role": "member"}
			}
		}
		if result == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}))
	t.Cleanup(github.Close)

	dir := t.TempDir()
	authConfig := filepath.Join(dir, "auth.yaml")
	if err := os.WriteFile(authConfig, []byte(`github:
  user_mapping:
    default_role: user
    admin_user_ids: [12345678]
    team_role_mapping:
      example/members:
        role: user
`), 0600); err != nil {
		t.Fatal(err)
	}

	redisAddr := brokerFixtureAddress(t)
	redisHost, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, "redis-server", nil, "--bind", redisHost, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)

	addr := brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + addr
	startBrokerFixture(t, dir, binary, []string{
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_AUTH_GITHUB_ENABLED=true",
		"AGENTAPI_AUTH_GITHUB_BASE_URL=" + github.URL,
		"AGENTAPI_AUTH_CONFIG_FILE=" + authConfig,
		"AGENTAPI_KV_STORE_BACKEND=libsql",
		"AGENTAPI_KV_STORE_DATABASE_URL=" + filepath.Join(dir, "proxy.sqlite"),
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
		"AGENTAPI_EXECUTION_TOKEN_SIGNING_KEY=fixture-execution-key",
		"AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN=fixture-provisioner-key",
	}, "--port", port)
	waitForBrokerFixture(t, baseURL+"/health")

	return apitest.Client{BaseURL: baseURL, HTTP: http.DefaultClient}, filepath.Join(dir, "proxy.sqlite")
}

func TestGitHubUserAdmin(t *testing.T) {
	c, _ := githubFixtureServer(t)
	for _, tc := range []struct {
		token, login string
		admin        bool
	}{
		{token: "gho_fixture_admin", login: "renamed-admin", admin: true},
		{token: "gho_fixture_member", login: "member"},
	} {
		t.Run(tc.login, func(t *testing.T) {
			authenticated := c.WithBearer(tc.token)
			var user struct {
				Username string `json:"username"`
				IsAdmin  bool   `json:"is_admin"`
			}
			request(t, authenticated, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
			if user.Username != tc.login || user.IsAdmin != tc.admin {
				t.Fatalf("user info = %+v, want login %q and is_admin=%t", user, tc.login, tc.admin)
			}
			status := http.StatusForbidden
			if tc.admin {
				status = http.StatusOK
			}
			request(t, authenticated, http.MethodGet, "/admin/system-settings", nil, nil, status)
		})
	}
	request(t, c.WithBearer("gho_fixture_outsider"), http.MethodGet, "/user/info", nil, nil, http.StatusUnauthorized)
}
