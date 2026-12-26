//go:build e2e

package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestPersonalAPIKeyPermissions(t *testing.T) {
	c := client(t)
	const path = "/users/me/api-key"
	for _, tc := range []struct {
		permission string
		readStatus int
	}{
		{"session:read", http.StatusForbidden},
		{"personal_api_key:read", http.StatusOK},
	} {
		t.Run(tc.permission, func(t *testing.T) {
			var token tokenStateCreateResponse
			request(t, c, http.MethodPost, "/api-tokens", map[string]any{
				"name": apitest.UniqueName(), "scope": "personal",
				"permissions": []string{tc.permission},
				"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
			}, &token, http.StatusCreated)
			if token.Token.ID == "" || token.PlaintextToken == "" {
				t.Fatal("personal token is missing")
			}
			tokenPath := "/api-tokens/" + url.PathEscape(token.Token.ID)
			cleanupAuthorizationResource(t, c, tokenPath)

			restricted := c.WithBearer(token.PlaintextToken)
			var metadata map[string]json.RawMessage
			request(t, restricted, http.MethodGet, path, nil, &metadata, tc.readStatus)
			if tc.readStatus == http.StatusOK {
				if metadata["api_key"] != nil || metadata["exists"] == nil {
					t.Fatal("metadata response must report existence while withholding the key")
				}
			}
			request(t, restricted, http.MethodPost, path, nil, nil, http.StatusForbidden)
			request(t, c, http.MethodDelete, tokenPath, nil, nil, http.StatusOK, http.StatusNoContent)
			request(t, restricted, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
		})
	}
}
