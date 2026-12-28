//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestProfileSecretDetach(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}

	cleanup := func(path string) {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("cleanup %s: %v", path, err)
			}
		})
	}
	secretsPath := "/settings/" + url.PathEscape(user.PrincipalID) + "/secrets"
	createSecret := func(suffix string, values map[string]string, tags ...string) string {
		t.Helper()
		var secret settingsSecretMetadata
		request(t, c, http.MethodPost, secretsPath, map[string]any{
			"name": name + suffix, "values": values, "tags": tags,
		}, &secret, http.StatusCreated)
		if secret.ID == "" {
			t.Fatal("secret creation did not return an ID")
		}
		cleanup(secretsPath + "/" + url.PathEscape(secret.ID))
		return secret.ID
	}
	deletedID := createSecret("-delete", map[string]string{
		"bot_token": "xoxb-e2e-fixture", "base_url": "https://example.invalid/v1", "api_key": "e2e-fixture",
	}, "slack-bot-token", "compatible-api-settings")
	retainedID := createSecret("-retain", map[string]string{"value": "e2e-fixture"})

	type profileConfig struct {
		SecretIDs              []string          `json:"secret_ids,omitempty"`
		CompatibleAPISecretIDs map[string]string `json:"compatible_api_secret_ids,omitempty"`
		SlackPosting           map[string]any    `json:"slack_posting,omitempty"`
	}
	type profile struct {
		ID          string        `json:"id"`
		Description string        `json:"description"`
		Config      profileConfig `json:"config"`
	}
	var created profile
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "user", "config": profileConfig{
			SecretIDs:              []string{deletedID, retainedID},
			CompatibleAPISecretIDs: map[string]string{"codex": deletedID},
			SlackPosting:           map[string]any{"secret_id": deletedID, "allowed_channel_ids": []string{"C123"}},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("profile creation did not return an ID")
	}
	profilePath := "/session-profiles/" + url.PathEscape(created.ID)
	cleanup(profilePath)

	secretPath := secretsPath + "/" + url.PathEscape(deletedID)
	for _, allow := range []bool{false, true} {
		permissions := []string{"settings_secret:delete"}
		want := http.StatusForbidden
		if allow {
			permissions = append(permissions, "session_profile:secret_detach")
			want = http.StatusNoContent
		}
		var token tokenStateCreateResponse
		request(t, c, http.MethodPost, "/api-tokens", map[string]any{
			"name": apitest.UniqueName(), "scope": "personal", "permissions": permissions,
			"expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		}, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing personal token")
		}
		cleanup("/api-tokens/" + url.PathEscape(token.Token.ID))
		request(t, c.WithBearer(token.PlaintextToken), http.MethodDelete, secretPath, nil, nil, want)
	}
	var updated profile
	request(t, c, http.MethodGet, profilePath, nil, &updated, http.StatusOK)
	if !slices.Equal(updated.Config.SecretIDs, []string{retainedID}) ||
		len(updated.Config.CompatibleAPISecretIDs) != 0 || updated.Config.SlackPosting != nil {
		t.Fatalf("unexpected secret assignments after deletion: %+v", updated.Config)
	}

	var saved profile
	request(t, c, http.MethodPut, profilePath, map[string]any{
		"description": "edited after deleting the settings secret", "config": updated.Config,
	}, &saved, http.StatusOK)
	if saved.Description != "edited after deleting the settings secret" || !slices.Equal(saved.Config.SecretIDs, []string{retainedID}) {
		t.Fatalf("profile edit did not persist: %+v", saved)
	}
}
