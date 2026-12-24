//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestProfileCompatibleAPIMigration(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	apiKey := name + "-fixture-key"
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("user info did not include a principal")
	}
	secretsPath := "/settings/" + url.PathEscape(user.PrincipalID) + "/secrets"
	type profileResponse struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
		Config  struct {
			CodexConnection map[string]any    `json:"codex_connection"`
			SecretIDs       map[string]string `json:"compatible_api_secret_ids"`
		} `json:"config"`
	}
	params := map[string]any{"codex_auth_mode": "openai_compatible"}
	var profile profileResponse
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "user",
		"config": map[string]any{
			"params": params,
			"codex_connection": map[string]any{
				"mode": "openai_compatible", "authentication": "api_key", "api_key": apiKey,
				"base_url": "https://gateway.example/v1", "endpoint_path": "/custom-responses", "model": "fixture-model",
			},
		},
	}, &profile, http.StatusCreated)
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	var migratedID string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup profile: %v", err)
		}
		if migratedID != "" {
			if err := c.Do(ctx, http.MethodDelete, secretsPath+"/"+url.PathEscape(migratedID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("cleanup secret: %v", err)
			}
		}
	})
	var kept profileResponse
	request(t, c, http.MethodPut, profilePath, map[string]any{
		"description": "Keep the legacy connection", "config": map[string]any{"params": params},
	}, &kept, http.StatusOK)
	if kept.Config.CodexConnection["has_api_key"] != true || len(kept.Config.SecretIDs) != 0 {
		t.Fatal("an ordinary profile edit changed the legacy credentials")
	}

	payload := map[string]any{
		"config": map[string]any{"params": params}, "migrate_compatible_api": []string{"codex"},
		"migration_base_version": profile.Version,
		"migration_secret_names": map[string]string{"codex": "  " + name + "-migrated  "},
	}
	request(t, c, http.MethodPut, profilePath, payload, nil, http.StatusConflict)
	payload["migration_base_version"] = kept.Version
	var raw json.RawMessage
	request(t, c, http.MethodPut, profilePath, payload, &raw, http.StatusOK)
	var migrated profileResponse
	if err := json.Unmarshal(raw, &migrated); err != nil {
		t.Fatal("migration response is invalid")
	}
	migratedID = migrated.Config.SecretIDs["codex"]
	if migratedID == "" || len(migrated.Config.SecretIDs) != 1 ||
		migrated.Config.CodexConnection["has_api_key"] != false ||
		migrated.Config.CodexConnection["model"] != "fixture-model" || strings.Contains(string(raw), apiKey) {
		t.Fatal("migration failed to preserve model options or remove inline credentials")
	}
	var stored struct {
		ID   string   `json:"id"`
		Name string   `json:"name"`
		Keys []string `json:"keys"`
	}
	request(t, c, http.MethodGet, secretsPath+"?tag=compatible-api-settings", nil, &raw, http.StatusOK)
	if strings.Contains(string(raw), apiKey) {
		t.Fatal("secret list exposed a migrated API key")
	}
	var listed struct {
		Secrets []json.RawMessage `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal("secret list response is invalid")
	}
	for _, item := range listed.Secrets {
		if err := json.Unmarshal(item, &stored); err == nil && stored.ID == migratedID {
			if stored.Name != name+"-migrated" {
				t.Fatal("migrated secret did not use the requested name")
			}
			if !slices.Equal(stored.Keys, []string{"api_key", "base_url", "codex_endpoint_path"}) {
				t.Fatal("migrated secret is missing connection keys")
			}
			return
		}
	}
	t.Fatal("migrated secret is missing")
}
