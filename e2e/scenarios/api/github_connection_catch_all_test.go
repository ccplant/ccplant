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

func TestGitHubConnectionCatchAll(t *testing.T) {
	c := client(t)
	pool := os.Getenv("E2E_PARAM_POOL")
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL is required")
	}

	createConnection := func(organization string, enabled bool) string {
		var connection struct {
			ID string `json:"id"`
		}
		request(t, c, http.MethodPost, "/admin/github-connections", map[string]any{
			"name": "e2e-catch-all-" + apitest.UniqueName(), "auth_type": "github_app_user",
			"base_url": "https://github.com", "api_url": "https://api.github.com",
			"enabled": enabled, "test_mode": true, "show_on_login": false, "organizations": []string{organization},
		}, &connection, http.StatusCreated)
		if connection.ID == "" {
			t.Fatal("connection creation omitted id")
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := c.Do(ctx, http.MethodDelete, "/admin/github-connections/"+url.PathEscape(connection.ID), nil, nil, http.StatusNoContent); err != nil {
				t.Errorf("delete test connection: %v", err)
			}
		})
		return connection.ID
	}

	createConnection("*", true)
	exactOwner := apitest.UniqueName()
	exactID := createConnection(exactOwner, false)
	startRequest := func(owner string) map[string]any {
		return map[string]any{
			"scope":  "user",
			"tags":   map[string]string{"repository": owner + "/example"},
			"params": map[string]string{"pool": pool, "agent_type": "claude-acp"},
		}
	}

	const startPath = "/start?dry_run=true"
	var rejected struct {
		Message string `json:"message"`
	}
	request(t, c, http.MethodPost, startPath, startRequest(exactOwner), &rejected, http.StatusBadRequest)
	if !strings.Contains(rejected.Message, "is disabled") {
		t.Fatalf("expected the disabled exact assignment to take precedence, got %q", rejected.Message)
	}

	request(t, c, http.MethodPatch, "/admin/github-connections/"+url.PathEscape(exactID),
		map[string]bool{"enabled": true}, nil, http.StatusOK)
	for _, tc := range []struct {
		name, owner string
	}{
		{"exact", exactOwner},
		{"catch-all", apitest.UniqueName()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var preview struct {
				EffectiveRequest struct {
					Environment map[string]string `json:"environment"`
				} `json:"effective_request"`
			}
			request(t, c, http.MethodPost, startPath, startRequest(tc.owner), &preview, http.StatusOK)
			if got := preview.EffectiveRequest.Environment["AGENTAPI_GITHUB_CONNECTION_ID"]; got != "<redacted>" {
				t.Fatal("dry-run did not configure and redact the broker connection")
			}
		})
	}
}
