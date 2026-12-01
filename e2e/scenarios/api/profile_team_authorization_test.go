//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestProfileTeamAuthorization exercises the complete personal-session broker
// boundary. A launch-time profile grant may add a team to that session only;
// removing the grant affects a later session but not the already launched one.
func TestProfileTeamAuthorization(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the profile team authorization scenario")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL is required")
	}

	c := client(t)
	name := apitest.UniqueName()
	var user struct {
		PrincipalID string   `json:"principal_id"`
		Teams       []string `json:"teams"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" || len(user.Teams) == 0 {
		t.Fatal("profile team authorization E2E requires an authenticated user with a dedicated team binding")
	}
	teamID := user.Teams[0]

	// Run the boundary checks as a deliberately non-admin personal token. The
	// preview's GitHub QA identity is an administrator and is allowed to cross
	// team boundaries by design, which would make the negative assertion moot.
	admin := c
	var issued tokenStateCreateResponse
	request(t, admin, http.MethodPost, "/api-tokens", map[string]any{
		"name": name + "-principal", "scope": "personal",
		"permissions": []string{"session:create", "session:read", "session:update", "session:delete"},
		"expires_at":  time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339),
	}, &issued, http.StatusCreated)
	if issued.Token.ID == "" || issued.PlaintextToken == "" {
		t.Fatal("personal QA token response omitted id or one-time credential")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = admin.Do(ctx, http.MethodDelete, "/api-tokens/"+url.PathEscape(issued.Token.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound)
	})
	t.Setenv("E2E_AUTH_TYPE", "api-key")
	t.Setenv("E2E_AUTH_VALUE", issued.PlaintextToken)
	c = client(t)
	issued.PlaintextToken = ""

	// A profile may never mint access to a team its owner cannot currently read.
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-invalid", "scope": "user", "is_default": false,
		"config": map[string]any{"authorized_team_ids": []string{"e2e/not-a-member"}},
	}, nil, http.StatusForbidden)

	var policy struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/sandbox-policies", map[string]any{
		"name": name + "-team-policy", "scope": "team", "team_id": teamID, "count_mode": true,
	}, &policy, http.StatusCreated)
	if policy.ID == "" {
		t.Fatal("team sandbox policy response omitted id")
	}

	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "scope": "user", "is_default": false,
		"config": profileTeamAuthorizationConfig(pool, teamID, policy.ID, true),
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("personal profile response omitted id")
	}

	sessionIDs := make([]string, 0, 2)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, sessionID := range sessionIDs {
			_ = c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID), nil, nil,
				http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
		}
		_ = c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound)
		_ = c.Do(ctx, http.MethodDelete, "/sandbox-policies/"+url.PathEscape(policy.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound)
	})

	first := startProfileTeamSession(t, c, name+"-granted", profile.ID, pool)
	sessionIDs = append(sessionIDs, first)

	// Remove the grant and change the wrapper before releasing the first
	// workload. Its immutable launch snapshot must still authorize the team.
	request(t, c, http.MethodPut, "/session-profiles/"+url.PathEscape(profile.ID), map[string]any{
		"config": profileTeamAuthorizationConfig(pool, teamID, policy.ID, false),
	}, nil, http.StatusOK)
	proveProfileTeamWrapper(t, c, first)

	// A session launched after the edit must not inherit the old capability.
	second := startProfileTeamSession(t, c, name+"-denied", profile.ID, pool)
	sessionIDs = append(sessionIDs, second)
	proveProfileTeamWrapper(t, c, second)
}

func profileTeamAuthorizationConfig(pool, teamID, policyID string, allow bool) map[string]any {
	config := map[string]any{
		"pool":                     pool,
		"policy_yaml":              "version: v1\nresources:\n  sandbox-policies:\n    read: true\n",
		"command_wrapper_template": profileTeamAuthorizationWrapper(teamID, policyID, allow),
		"params":                   map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
	}
	if allow {
		config["authorized_team_ids"] = []string{teamID}
	}
	return config
}

func profileTeamAuthorizationWrapper(teamID, policyID string, allow bool) string {
	requestURL := strconv.Quote("http://localhost/sandbox-policies?scope=team&team_id=" + url.QueryEscape(teamID))
	id := strconv.Quote(policyID)
	assertion := "test \"$status\" = 403 || exit 43"
	if allow {
		assertion = "test \"$status\" = 200 || exit 41; jq -e --arg id " + id +
			" '.sandbox_policies | any(.id == $id)' /tmp/e2e-team-policies.json >/dev/null || exit 42"
	}
	return "for attempt in $(seq 1 90); do " +
		"if ccplant client consume-secret >/dev/null 2>&1; then break; fi; sleep 2; done; " +
		"test \"$attempt\" -lt 90 || exit 40; " +
		"status=$(curl -sS --unix-socket /tmp/ccplant/provisioner.sock -o /tmp/e2e-team-policies.json -w '%{http_code}' " + requestURL + "); " +
		assertion + "; unset status; " +
		"for attempt in $(seq 1 90); do if ccplant client consume-secret >/dev/null 2>&1; then break; fi; sleep 2; done; " +
		"test \"$attempt\" -lt 90 || exit 44; exec {{ .Command }}"
}

func startProfileTeamSession(t *testing.T, c *apitest.Client, tag, profileID, pool string) string {
	t.Helper()
	var started struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profileID, "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("start response omitted session_id")
	}
	return started.SessionID
}

func proveProfileTeamWrapper(t *testing.T, c *apitest.Client, sessionID string) {
	t.Helper()
	for phase := 0; phase < 2; phase++ {
		value := consumeSecretValue(t)
		var registered struct {
			SecretID string `json:"secret_id"`
		}
		request(t, c, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/secrets", map[string]any{
			"value": value, "expires_in_seconds": 300,
		}, &registered, http.StatusCreated)
		value = ""
		if registered.SecretID == "" {
			t.Fatal("verification secret response omitted secret_id")
		}
		waitForSecretConsumed(t, c, sessionID, registered.SecretID, 4*time.Minute)
	}
}
