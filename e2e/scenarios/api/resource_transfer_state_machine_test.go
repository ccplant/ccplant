//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type transferUserInfo struct {
	PrincipalID string   `json:"principal_id"`
	Teams       []string `json:"teams"`
}

type transferResult struct {
	Status           string           `json:"status"`
	TargetResourceID string           `json:"target_resource_id"`
	DryRun           bool             `json:"dry_run"`
	From             transferEndpoint `json:"from"`
	To               transferEndpoint `json:"to"`
	Warnings         []string         `json:"warnings"`
}

type transferEndpoint struct {
	Scope  string `json:"scope"`
	UserID string `json:"user_id"`
	TeamID string `json:"team_id"`
}

func TestResourceTransferStateMachine(t *testing.T) {
	c := client(t)
	var user transferUserInfo
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" || len(user.Teams) == 0 {
		t.Fatal("resource transfer E2E requires an authenticated user with a dedicated team binding")
	}
	name, writeOnlySecret := apitest.UniqueName(), apitest.UniqueName()
	var created struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/webhooks", map[string]any{
		"name": name, "scope": "user", "status": "paused", "type": "custom",
		"secret": writeOnlySecret, "signature_type": "static",
		"triggers": []any{map[string]any{"name": "never", "enabled": false, "conditions": map[string]any{"go_template": "{{ false }}"}}},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("create response omitted webhook id")
	}
	webhookPath := "/webhooks/" + url.PathEscape(created.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, webhookPath, nil, nil, http.StatusOK, http.StatusNotFound); err != nil {
			t.Errorf("delete transferred webhook: %v", err)
		}
	})

	transfer := map[string]any{"resource_type": "webhook", "resource_id": created.ID, "target_scope": "team", "target_team_id": user.Teams[0]}
	transfer["dry_run"] = true
	var dry transferResult
	request(t, c, http.MethodPost, "/resources/transfer", transfer, &dry, http.StatusOK)
	if dry.Status != "dry_run" || !dry.DryRun || dry.From.Scope != "user" || dry.To.Scope != "team" {
		t.Fatalf("unexpected dry-run transition: %+v", dry)
	}
	assertWebhookOwnershipAndSecretHidden(t, c, webhookPath, "user", "", writeOnlySecret)

	transfer["dry_run"] = false
	var committed transferResult
	request(t, c, http.MethodPost, "/resources/transfer", transfer, &committed, http.StatusOK)
	if committed.Status != "transferred" || committed.DryRun || committed.From.Scope != "user" || committed.To.Scope != "team" || committed.To.TeamID != user.Teams[0] {
		t.Fatalf("unexpected committed transition: %+v", committed)
	}
	assertWebhookOwnershipAndSecretHidden(t, c, webhookPath, "team", user.Teams[0], writeOnlySecret)

	settingsName := url.PathEscape(user.PrincipalID)
	var settingsSecret struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/settings/"+settingsName+"/secrets", map[string]any{
		"name": apitest.UniqueName(), "values": map[string]string{"TOKEN": apitest.UniqueName()},
	}, &settingsSecret, http.StatusCreated)
	if settingsSecret.ID == "" {
		t.Fatal("create settings secret response omitted id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/settings/"+settingsName+"/secrets/"+url.PathEscape(settingsSecret.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete settings secret: %v", err)
		}
	})

	profileName := apitest.UniqueName()
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": profileName, "scope": "user", "is_default": false,
		"config": map[string]any{
			"secret_ids":  []string{settingsSecret.ID},
			"environment": map[string]string{"TRANSFER_PRESERVED": "value"},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("create profile response omitted id")
	}
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete transferred profile: %v", err)
		}
	})

	unauthorized := map[string]any{
		"resource_type": "session_profile", "resource_id": profile.ID,
		"target_scope": "team", "target_team_id": "e2e/unauthorized-" + apitest.UniqueName(),
		"dry_run": true,
	}
	var unauthorizedResult transferResult
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	err := c.Do(ctx, http.MethodPost, "/resources/transfer", unauthorized, &unauthorizedResult, http.StatusForbidden, http.StatusOK)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if unauthorizedResult.Status == "dry_run" {
		// Preview QA may run as an administrator, which is intentionally allowed
		// to transfer resources to teams it does not belong to. Keep this probe a
		// dry-run so both the administrator and ordinary-member paths leave the
		// profile user-owned for the transition below.
		if !unauthorizedResult.DryRun {
			t.Fatalf("unexpected administrator probe result: %+v", unauthorizedResult)
		}
	}
	assertProfileState(t, c, profilePath, "user", "", []string{settingsSecret.ID})

	profileTransfer := map[string]any{
		"resource_type": "session_profile", "resource_id": profile.ID,
		"target_scope": "team", "target_team_id": user.Teams[0], "dry_run": true,
	}
	request(t, c, http.MethodPost, "/resources/transfer", profileTransfer, &dry, http.StatusOK)
	if len(dry.Warnings) == 0 {
		t.Fatal("profile copy dry-run omitted secret reference removal warning")
	}
	assertProfileState(t, c, profilePath, "user", "", []string{settingsSecret.ID})
	profileTransfer["dry_run"] = false
	request(t, c, http.MethodPost, "/resources/transfer", profileTransfer, &committed, http.StatusOK)
	if len(committed.Warnings) == 0 {
		t.Fatal("profile copy response omitted secret reference removal warning")
	}
	if committed.Status != "copied" || committed.TargetResourceID == "" || committed.TargetResourceID == profile.ID {
		t.Fatalf("unexpected profile copy result: %+v", committed)
	}
	copiedProfilePath := "/session-profiles/" + url.PathEscape(committed.TargetResourceID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, copiedProfilePath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete copied profile: %v", err)
		}
	})
	assertProfileState(t, c, profilePath, "user", "", []string{settingsSecret.ID})
	assertProfileState(t, c, copiedProfilePath, "team", user.Teams[0], nil)
}

func assertProfileState(t *testing.T, c *apitest.Client, path, scope, teamID string, secretIDs []string) {
	t.Helper()
	var profile struct {
		Scope  string `json:"scope"`
		TeamID string `json:"team_id"`
		Config struct {
			SecretIDs       []string `json:"secret_ids"`
			EnvironmentKeys []string `json:"environment_keys"`
		} `json:"config"`
	}
	request(t, c, http.MethodGet, path, nil, &profile, http.StatusOK)
	if profile.Scope != scope || profile.TeamID != teamID {
		t.Fatalf("profile ownership=(%s,%s), want=(%s,%s)", profile.Scope, profile.TeamID, scope, teamID)
	}
	if len(profile.Config.SecretIDs) != len(secretIDs) {
		t.Fatalf("profile secret_ids=%v, want=%v", profile.Config.SecretIDs, secretIDs)
	}
	for i := range secretIDs {
		if profile.Config.SecretIDs[i] != secretIDs[i] {
			t.Fatalf("profile secret_ids=%v, want=%v", profile.Config.SecretIDs, secretIDs)
		}
	}
	foundEnvironmentKey := false
	for _, key := range profile.Config.EnvironmentKeys {
		if key == "TRANSFER_PRESERVED" {
			foundEnvironmentKey = true
			break
		}
	}
	if !foundEnvironmentKey {
		t.Fatalf("profile environment key was not preserved: %v", profile.Config.EnvironmentKeys)
	}
}

func assertWebhookOwnershipAndSecretHidden(t *testing.T, c *apitest.Client, path, scope, teamID, secret string) {
	t.Helper()
	var response map[string]json.RawMessage
	request(t, c, http.MethodGet, path, nil, &response, http.StatusOK)
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(encoded) {
		t.Fatal("invalid webhook response")
	}
	if containsJSONSecret(encoded, secret) {
		t.Fatal("webhook read disclosed write-only secret")
	}
	var gotScope, gotTeam string
	_ = json.Unmarshal(response["scope"], &gotScope)
	_ = json.Unmarshal(response["team_id"], &gotTeam)
	if gotScope != scope || gotTeam != teamID {
		t.Fatalf("ownership=(%s,%s), want=(%s,%s)", gotScope, gotTeam, scope, teamID)
	}
}

func containsJSONSecret(encoded []byte, secret string) bool {
	var value any
	if json.Unmarshal(encoded, &value) != nil {
		return false
	}
	var visit func(any) bool
	visit = func(v any) bool {
		switch x := v.(type) {
		case string:
			return x == secret
		case []any:
			for _, item := range x {
				if visit(item) {
					return true
				}
			}
		case map[string]any:
			for _, item := range x {
				if visit(item) {
					return true
				}
			}
		}
		return false
	}
	return visit(value)
}
