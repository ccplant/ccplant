//go:build e2e

package api_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestWebhookProfileRoles(t *testing.T) {
	runWebhookProfile(t, false)
}

func TestWebhookGitHubBrokerSelector(t *testing.T) {
	runWebhookProfile(t, true)
}

func runWebhookProfile(t *testing.T, broker bool) {
	t.Helper()
	api, path := githubFixtureServer(t)
	c := api.WithBearer("gho_fixture_admin")
	const pool = "webhook-qa"
	request(t, c, http.MethodPost, "/session-pools", map[string]string{"name": pool}, nil, http.StatusCreated)
	// Enroll a disposable manager and send its heartbeat. The allocation
	// stays queued because this fixture does not start any runner.
	var registration struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		Token string `json:"registration_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]string{"name": pool, "scope": "user"}, &registration, http.StatusCreated)
	var enrolled struct {
		Token string `json:"connection_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/enroll", map[string]string{"instance_id": pool, "registration_token": registration.Token}, &enrolled, http.StatusOK)
	manager := registration.Manager.ID
	request(t, c, http.MethodPost, "/session-pools/"+pool+"/suppliers/"+manager, map[string]any{"min_idle": 0, "max_runners": 1, "enabled": true}, nil, http.StatusCreated)
	managerRunnerRequest(t, c, enrolled.Token, manager, "", http.MethodPost, "/internal/session-managers/"+manager+"/heartbeat", map[string]any{}, nil, http.StatusOK)
	var profile, hook struct {
		ID     string `json:"id"`
		UserID string `json:"user_id"`
	}
	profileConfig := map[string]any{"api_token_roles": []string{"session-viewer"}}
	profileRequest := map[string]any{
		"name": "webhook-qa", "scope": "user", "config": profileConfig,
	}
	if broker {
		profileRequest["selector_repositories"] = []string{"example/repo"}
		profileConfig["github_repositories"] = []string{"^example/deploy$", "^example/addons$"}
		request(t, c, http.MethodPost, "/admin/github-connections", map[string]any{"name": "example", "auth_type": "github_app_user", "base_url": "https://github.com", "api_url": "https://api.github.com", "test_mode": true, "organizations": []string{"example"}}, nil, http.StatusCreated)
	}
	request(t, c, http.MethodPost, "/session-profiles", profileRequest, &profile, http.StatusCreated)
	if profile.ID == "" || profile.UserID == "" {
		t.Fatal("missing profile")
	}
	const secret = "fixture-webhook-secret"
	request(t, c, http.MethodPost, "/webhooks", map[string]any{
		"name": "webhook-qa", "scope": "user", "status": "active", "type": "github", "secret": secret,
		"github":         map[string]any{"allowed_events": []string{"pull_request"}},
		"triggers":       []any{map[string]any{"name": "closed", "enabled": true, "conditions": map[string]any{"github": map[string]any{"events": []string{"pull_request"}, "actions": []string{"closed"}}}}},
		"session_config": map[string]any{"session_profile_id": profile.ID, "params": map[string]any{"pool": pool, "agent_type": "pi", "credential_source": "none"}},
	}, &hook, http.StatusCreated)
	target := api.BaseURL + "/hooks/github/" + hook.ID
	body := []byte(`{"action":"closed","repository":{"full_name":"example/repo","default_branch":"main"},"pull_request":{"number":5,"head":{"ref":"fix"},"base":{"ref":"main"}},"sender":{"id":42,"login":"sender"}}`)
	if postGitHubDelivery(t, target, secret, "push-1", []byte(`{"ref":"refs/heads/main","repository":{"full_name":"example/repo"}}`)).SessionID != "" {
		t.Fatal("unexpected push session")
	}
	result := postGitHubEvent(t, target, secret, "pr-1", "pull_request", body)
	if result.SessionID == "" {
		t.Fatal("missing PR session")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw []byte
	var count int
	if broker {
		if err = db.QueryRow("SELECT count(*) FROM agentapi_github_broker_leases").Scan(&count); err != nil || count != 1 {
			t.Fatalf("expected one broker lease, got %d: %v", count, err)
		}
	}
	if err = db.QueryRow("SELECT count(*), value FROM agentapi_session_allocation_settings").Scan(&count, &raw); err != nil || count != 1 {
		t.Fatalf("expected one allocation, got %d: %v", count, err)
	}
	var record struct {
		Data map[string][]byte `json:"data"`
	}
	var settings struct {
		Token string `json:"authorized_team_capability_token"`
	}
	if json.Unmarshal(raw, &record) != nil || json.Unmarshal(record.Data["resource.json"], &settings) != nil {
		t.Fatal("invalid allocation settings")
	}
	encoded, ok := strings.CutPrefix(settings.Token, "session-roles:v1.")
	payload, signature, signed := strings.Cut(encoded, ".")
	mac := hmac.New(sha256.New, []byte("fixture-provisioner-key"))
	mac.Write([]byte("session-roles:v1." + payload))
	if !ok || !signed || !hmac.Equal([]byte(signature), []byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))) {
		t.Fatal("invalid session role signature")
	}
	var claims struct {
		Session     string   `json:"session_id"`
		User        string   `json:"user_id"`
		Permissions []string `json:"permissions"`
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(data, &claims) != nil || claims.Session != result.SessionID || claims.User != profile.UserID || !slices.Contains(claims.Permissions, "session:read") || slices.Contains(claims.Permissions, "session:create") {
		t.Fatal("unexpected session role grant")
	}
}
