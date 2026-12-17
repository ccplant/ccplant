//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestGitHubConnectionTestMode(t *testing.T) {
	c := client(t)
	pool := os.Getenv("E2E_PARAM_POOL")
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL is required")
	}
	live := strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true")
	for _, host := range []struct{ name, baseURL, apiURL string }{
		{"github.com", "https://github.com", "https://api.github.com"},
		{"GHES", "https://ghes.example.com", "https://ghes.example.com/api/v3"},
	} {
		t.Run(host.name, func(t *testing.T) {
			var connection struct {
				ID            string   `json:"id"`
				TestMode      bool     `json:"test_mode"`
				Organizations []string `json:"organizations"`
			}
			organization := "e2e-" + apitest.UniqueName()
			request(t, c, http.MethodPost, "/admin/github-connections", map[string]any{
				"name": organization, "auth_type": "github_app_user", "base_url": host.baseURL,
				"api_url": host.apiURL, "test_mode": true, "organizations": []string{organization},
			}, &connection, http.StatusCreated)
			path := "/admin/github-connections/" + url.PathEscape(connection.ID)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent); err != nil {
					t.Errorf("delete test connection: %v", err)
				}
			})
			connection.TestMode, connection.Organizations = false, nil
			request(t, c, http.MethodGet, path, nil, &connection, http.StatusOK)
			if !connection.TestMode || len(connection.Organizations) != 1 || connection.Organizations[0] != organization {
				t.Fatalf("connection test mode or organization was not saved: %+v", connection)
			}

			var link struct {
				TestMode         bool   `json:"test_mode"`
				AuthorizationURL string `json:"authorization_url"`
			}
			var login struct {
				TestMode bool   `json:"test_mode"`
				AuthURL  string `json:"auth_url"`
				State    string `json:"state"`
			}
			request(t, c, http.MethodPost, "/github-connections/login", map[string]string{
				"connection_id": connection.ID,
			}, &login, http.StatusOK)
			if !login.TestMode || login.AuthURL != "" || login.State != "" {
				t.Fatalf("test login initiated an OAuth flow: %+v", login)
			}
			request(t, c, http.MethodPost, "/users/me/github-identities/link", map[string]string{
				"connection_id": connection.ID,
			}, &link, http.StatusOK)
			if !link.TestMode || link.AuthorizationURL != "" {
				t.Fatalf("connection did not simulate GitHub authentication: %+v", link)
			}

			var preview struct {
				EffectiveRequest struct {
					Environment map[string]string `json:"environment"`
					Params      struct {
						ConnectionID string `json:"connection_id"`
						GitHubToken  string `json:"github_token"`
					} `json:"params"`
				} `json:"effective_request"`
			}
			request(t, c, http.MethodPost, "/start?dry_run=true", map[string]any{
				"scope": "user", "params": map[string]string{"pool": pool, "connection_id": connection.ID, "agent_type": "claude-acp"},
			}, &preview, http.StatusOK)
			if params := preview.EffectiveRequest.Params; params.ConnectionID != connection.ID || params.GitHubToken != "<redacted>" {
				t.Fatal("session dry-run did not select and redact the test connection credential")
			}
			hostURL, err := url.Parse(host.baseURL)
			if err != nil {
				t.Fatal(err)
			}
			env := preview.EffectiveRequest.Environment
			if env["GITHUB_URL"] != host.baseURL || env["GITHUB_API"] != host.apiURL || env["GH_HOST"] != hostURL.Host {
				t.Fatal("session dry-run did not route to the selected GitHub host and API")
			}
			t.Logf("simulated GitHub authentication and selected a session credential: host=%s connection_id=%s", host.baseURL, connection.ID)
			if live {
				startGitHubTestSession(t, c, pool, connection.ID)
			}
		})
	}
}

func startGitHubTestSession(t *testing.T, c *apitest.Client, pool, connectionID string) {
	t.Helper()
	tag := apitest.UniqueName()
	var started struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "connection_id": connectionID, "agent_type": "claude-acp",
			"docker": map[string]any{"enabled": false},
		},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("session start response omitted session_id")
	}
	path := "/sessions/" + url.PathEscape(started.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete test session %s: %v", started.SessionID, err)
			return
		}
		waitForSessionDeletion(t, c, tag, started.SessionID, 30*time.Second)
	})
	t.Logf("waiting for agent session: session_id=%s connection_id=%s", started.SessionID, connectionID)
	waitForSessionStatus(t, c, tag, started.SessionID, 3*time.Minute, "active", "running")
}
