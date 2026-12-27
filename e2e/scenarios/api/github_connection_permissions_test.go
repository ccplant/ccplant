//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestGitHubConnectionPermissions(t *testing.T) {
	admin := client(t)
	request(t, admin, http.MethodGet, "/admin/github-connections", nil, nil, http.StatusOK)

	for _, tc := range []struct {
		name        string
		permissions []string
		list        int
		identities  int
	}{
		{"old session permissions", []string{"session:read", "session:create"}, http.StatusForbidden, http.StatusForbidden},
		{"connection list only", []string{"github_connection:list_available"}, http.StatusOK, http.StatusForbidden},
		{"identity list and admin operation", []string{"github_identity:list", "github_connection:list", "github_connection:create"}, http.StatusForbidden, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var token tokenStateCreateResponse
			request(t, admin, http.MethodPost, "/api-tokens", map[string]any{
				"name": apitest.UniqueName(), "scope": "personal",
				"permissions": tc.permissions,
				"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
			}, &token, http.StatusCreated)
			if token.Token.ID == "" || token.PlaintextToken == "" {
				t.Fatal("personal token is missing")
			}
			tokenPath := "/api-tokens/" + url.PathEscape(token.Token.ID)
			cleanupAuthorizationResource(t, admin, tokenPath)
			restricted := admin.WithBearer(token.PlaintextToken)
			request(t, restricted, http.MethodGet, "/github-connections", nil, nil, tc.list)
			request(t, restricted, http.MethodGet, "/users/me/github-identities", nil, nil, tc.identities)
			request(t, restricted, http.MethodGet, "/admin/github-connections", nil, nil, http.StatusForbidden)
			request(t, restricted, http.MethodPost, "/admin/github-connections", map[string]string{}, nil, http.StatusForbidden)
			request(t, restricted, http.MethodPost, "/users/me/github-identities/link", map[string]string{}, nil, http.StatusForbidden)
			request(t, restricted, http.MethodDelete, "/users/me/github-identities/unused", nil, nil, http.StatusForbidden)
			request(t, admin, http.MethodDelete, tokenPath, nil, nil, http.StatusOK, http.StatusNoContent)
			request(t, restricted, http.MethodGet, "/github-connections", nil, nil, http.StatusUnauthorized)
		})
	}
}
