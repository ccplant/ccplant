//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"regexp"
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
			request(t, restricted, http.MethodDelete, path, nil, nil, http.StatusForbidden)
			request(t, c, http.MethodDelete, tokenPath, nil, nil, http.StatusOK, http.StatusNoContent)
			request(t, restricted, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
		})
	}
}

func TestPersonalAPIKeyLifecycle(t *testing.T) {
	ownerClient := client(t)
	const path = "/users/me/api-key"
	initial := object(t, ownerClient, path)
	seeded := string(initial["exists"]) == "true"
	if seeded {
		expected := os.Getenv("E2E_PARAM_DISPOSABLE_PREVIEW_VERSION")
		match := regexp.MustCompile(`^preview\.pr-([1-9][0-9]*)\.[0-9a-f]{40}$`).FindStringSubmatch(expected)
		if len(match) != 2 || ownerClient.BaseURL != "https://ccplant-api-pr-"+match[1]+".fly.dev" {
			t.Fatal("an existing personal key requires the exact release version of a disposable PR preview")
		}
		var health map[string]json.RawMessage
		request(t, ownerClient, http.MethodGet, "/health", nil, &health, http.StatusOK)
		var version string
		if err := json.Unmarshal(health["version"], &version); err != nil || version != expected {
			t.Fatal("refusing to revoke a key in a preview serving a different revision")
		}
	}
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, ownerClient, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("test team ID is missing")
	}
	cleanupAuthorizationResource(t, ownerClient, "/teams/"+url.PathEscape(team.ID))
	var teamToken tokenStateCreateResponse
	request(t, ownerClient, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": team.ID,
		"permissions": []string{"personal_api_key:read", "personal_api_key:issue", "personal_api_key:revoke"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &teamToken, http.StatusCreated)
	if teamToken.Token.ID == "" || teamToken.PlaintextToken == "" {
		t.Fatal("test team token is missing")
	}
	cleanupAuthorizationResource(t, ownerClient, "/api-tokens/"+url.PathEscape(teamToken.Token.ID))

	var scoped tokenStateCreateResponse
	request(t, ownerClient, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "personal",
		"permissions": []string{"personal_api_key:read", "personal_api_key:issue", "personal_api_key:revoke"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &scoped, http.StatusCreated)
	if scoped.Token.ID == "" || scoped.PlaintextToken == "" {
		t.Fatal("scoped token is missing")
	}
	cleanupAuthorizationResource(t, ownerClient, "/api-tokens/"+url.PathEscape(scoped.Token.ID))
	scopedClient := ownerClient.WithBearer(scoped.PlaintextToken)

	type issuedKey struct {
		UserID string `json:"user_id"`
		Key    string `json:"api_key"`
	}
	if seeded {
		var snapshot issuedKey
		request(t, scopedClient, http.MethodPost, path, nil, &snapshot, http.StatusOK)
		if snapshot.Key == "" {
			t.Fatal("seeded key response omitted its credential")
		}
		request(t, scopedClient, http.MethodDelete, path, nil, nil, http.StatusNoContent)
		requireUserTokenStatus(t, ownerClient, snapshot.Key, http.StatusUnauthorized)
	}
	cleanupAuthorizationResource(t, scopedClient, path)
	type issueResult struct {
		key issuedKey
		err error
	}
	results := make(chan issueResult, 2)
	for range 2 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var key issuedKey
			err := scopedClient.Do(ctx, http.MethodPost, path, nil, &key, http.StatusOK)
			results <- issueResult{key, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("concurrent issuance failed: %v / %v", first.err, second.err)
	}
	if first.key.UserID == "" || first.key.Key == "" || first.key != second.key {
		t.Fatal("concurrent issuance did not converge on the owner's key")
	}

	metadata := object(t, scopedClient, path)
	if string(metadata["exists"]) != "true" || metadata["api_key"] != nil {
		t.Fatal("personal key metadata was incorrect")
	}
	teamClient := ownerClient.WithBearer(teamToken.PlaintextToken)
	request(t, teamClient, http.MethodGet, path, nil, nil, http.StatusForbidden)
	request(t, teamClient, http.MethodPost, path, nil, nil, http.StatusForbidden)
	request(t, teamClient, http.MethodDelete, path, nil, nil, http.StatusForbidden)

	requireUserTokenStatus(t, ownerClient, first.key.Key, http.StatusOK)
	request(t, scopedClient, http.MethodDelete, path, nil, nil, http.StatusNoContent)
	request(t, scopedClient, http.MethodDelete, path, nil, nil, http.StatusNoContent)
	requireUserTokenStatus(t, ownerClient, first.key.Key, http.StatusUnauthorized)
	if string(object(t, scopedClient, path)["exists"]) != "false" {
		t.Fatal("revoked key appears active")
	}

	var replacement issuedKey
	request(t, scopedClient, http.MethodPost, path, nil, &replacement, http.StatusOK)
	if replacement.Key == "" || replacement.Key == first.key.Key {
		t.Fatal("reissuance did not produce a different credential")
	}
	requireUserTokenStatus(t, ownerClient, first.key.Key, http.StatusUnauthorized)
	requireUserTokenStatus(t, ownerClient, replacement.Key, http.StatusOK)
}
