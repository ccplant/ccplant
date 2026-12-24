//go:build e2e

package api_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestTeamProfilePersonalCredentials verifies that personal opt-in is a
// server-owned credential decision: the selected profile remains team-owned,
// while the effective launch request uses the session user's credentials.
func TestTeamProfilePersonalCredentials(t *testing.T) {
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL is required")
	}
	c := client(t)
	var user struct {
		PrincipalID string   `json:"principal_id"`
		Teams       []string `json:"teams"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" || len(user.Teams) == 0 {
		t.Fatal("team profile personal credential E2E requires a personal principal with team membership")
	}
	teamID := user.Teams[0]

	var prior struct {
		Enabled []string          `json:"enabled_team_session_profile_ids"`
		Sources map[string]string `json:"team_profile_credential_sources"`
	}
	settingsPath := "/settings/" + url.PathEscape(user.PrincipalID)
	request(t, c, http.MethodGet, settingsPath, nil, &prior, http.StatusOK)

	keyBytes := make([]byte, 24)
	if _, err := rand.Read(keyBytes); err != nil {
		t.Fatal(err)
	}
	apiKey := "ccplant-e2e-" + hex.EncodeToString(keyBytes)
	const profileBaseURL = "https://team-profile-auth-mode.invalid/anthropic"
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": teamID, "is_default": false,
		"config": map[string]any{
			"params": map[string]any{"pool": pool, "agent_type": "claude-acp", "claude_auth_mode": "anthropic_compatible"},
			"claude_connection": map[string]any{
				"mode": "anthropic_compatible", "base_url": profileBaseURL, "model": "e2e-profile-model",
				"authentication": "api_key", "api_key": apiKey,
			},
		},
	}, &profile, http.StatusCreated)
	apiKey = ""
	if profile.ID == "" {
		t.Fatal("team profile response omitted id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = c.Do(ctx, http.MethodPut, settingsPath, map[string]any{
			"enabled_team_session_profile_ids": prior.Enabled,
			"team_profile_credential_sources":  prior.Sources,
		}, nil, http.StatusOK)
		_ = c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound)
	})

	enabled := append(append([]string(nil), prior.Enabled...), profile.ID)
	sources := make(map[string]string, len(prior.Sources)+1)
	for id, source := range prior.Sources {
		sources[id] = source
	}
	sources[profile.ID] = "session_user"
	request(t, c, http.MethodPut, settingsPath, map[string]any{
		"enabled_team_session_profile_ids": enabled,
		"team_profile_credential_sources":  sources,
	}, nil, http.StatusOK)

	var preview struct {
		EffectiveRequest struct {
			SessionProfileID string `json:"session_profile_id"`
			Params           struct {
				CredentialSource string `json:"credential_source"`
			} `json:"params"`
		} `json:"effective_request"`
		ResolvedProfileID string `json:"resolved_session_profile_id"`
		Settings          any    `json:"settings"`
	}
	request(t, c, http.MethodPost, "/start?dry_run=true", map[string]any{
		"scope": "user", "session_profile_id": profile.ID,
		"params": map[string]any{"pool": pool, "agent_type": "claude-acp"},
	}, &preview, http.StatusOK)
	if preview.ResolvedProfileID != profile.ID || preview.EffectiveRequest.SessionProfileID != profile.ID {
		t.Fatalf("resolved profile = (%q, %q), want %q", preview.ResolvedProfileID, preview.EffectiveRequest.SessionProfileID, profile.ID)
	}
	if preview.EffectiveRequest.Params.CredentialSource != "session_user" {
		t.Fatalf("effective credential_source = %q, want session_user", preview.EffectiveRequest.Params.CredentialSource)
	}
	settingsJSON, err := json.Marshal(preview.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(settingsJSON), profileBaseURL) {
		t.Fatal("personal session inherited the team profile Claude endpoint")
	}
}
