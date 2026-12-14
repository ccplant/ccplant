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

func TestProfileTeamParentSecretAccess(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the resource-consuming team-parent profile Secret scenario")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		pool = "fly-dev"
	}
	agentType := strings.TrimSpace(os.Getenv("E2E_PARAM_AGENT_TYPE"))
	if agentType == "" {
		agentType = "codex-acp"
	}

	c := client(t)
	name := apitest.UniqueName()
	secretValue := consumeSecretValue(t)
	var user struct {
		PrincipalID string   `json:"principal_id"`
		Teams       []string `json:"teams"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" || len(user.Teams) == 0 {
		t.Skip("authenticated principal must belong to a team")
	}
	teamID := user.Teams[0]

	createSecret := func(settingsName, suffix, envName, path string) string {
		t.Helper()
		var secret struct {
			ID string `json:"id"`
		}
		request(t, c, http.MethodPost, "/settings/"+url.PathEscape(settingsName)+"/secrets", map[string]any{
			"name":   name + "-" + suffix,
			"values": map[string]string{"token": secretValue, "file-token": secretValue},
			"projections": []map[string]any{
				{"key": "token", "type": "env", "env_name": envName},
				{"key": "file-token", "type": "file", "path": path, "permissions": "0600"},
			},
		}, &secret, http.StatusCreated)
		if secret.ID == "" {
			t.Fatalf("create %s Secret returned no id", suffix)
		}
		return secret.ID
	}
	teamSecretID := createSecret(teamID, "team-parent-secret", "E2E_TEAM_PARENT_SECRET", ".e2e-team-parent-secret")
	personalSecretID := createSecret(user.PrincipalID, "personal-child-secret", "E2E_PERSONAL_CHILD_SECRET", ".e2e-personal-child-secret")

	createProfile := func(body map[string]any) string {
		t.Helper()
		var profile struct {
			ID string `json:"id"`
		}
		request(t, c, http.MethodPost, "/session-profiles", body, &profile, http.StatusCreated)
		if profile.ID == "" {
			t.Fatal("create profile returned no id")
		}
		return profile.ID
	}
	parentID := createProfile(map[string]any{
		"name": name + "-team-parent", "scope": "team", "team_id": teamID, "is_default": false,
		"config": map[string]any{"secret_ids": []string{teamSecretID}},
	})
	childID := createProfile(map[string]any{
		"name": name + "-personal-child", "scope": "user", "is_default": false,
		"config": map[string]any{
			"pool": pool, "source_session_profile_id": parentID, "secret_ids": []string{personalSecretID},
			"command_wrapper_template": teamParentSecretWrapper(teamSecretID, personalSecretID, name+"-team-parent-secret", name+"-personal-child-secret"),
			"params":                   map[string]any{"agent_type": agentType, "session_ttl": "10m"},
		},
	})

	var sessionID string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if sessionID != "" {
			_ = c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
		}
		for _, profileID := range []string{childID, parentID} {
			if err := c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profileID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("cleanup profile %s: %v", profileID, err)
			}
		}
		for settingsName, secretID := range map[string]string{user.PrincipalID: personalSecretID, teamID: teamSecretID} {
			if err := c.Do(ctx, http.MethodDelete, "/settings/"+url.PathEscape(settingsName)+"/secrets/"+url.PathEscape(secretID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("cleanup Secret %s: %v", secretID, err)
			}
		}
	})

	var started struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": childID, "tags": map[string]string{"e2e_run": name},
		"params": map[string]any{"pool": pool, "agent_type": agentType, "session_ttl": "10m"},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("start response returned no session_id")
	}
	sessionID = started.SessionID

	var verification struct {
		SecretID string `json:"secret_id"`
	}
	request(t, c, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/secrets", map[string]any{
		"value": secretValue, "expires_in_seconds": 300,
	}, &verification, http.StatusCreated)
	secretValue = ""
	if verification.SecretID == "" {
		t.Fatal("register verification secret returned no id")
	}
	waitForSecretConsumed(t, c, sessionID, verification.SecretID, 4*time.Minute)
}

func teamParentSecretWrapper(teamSecretID, personalSecretID, teamName, personalName string) string {
	teamID, personalID := strconv.Quote(teamSecretID), strconv.Quote(personalSecretID)
	teamLabel, personalLabel := strconv.Quote(teamName), strconv.Quote(personalName)
	return "test -n \"${E2E_TEAM_PARENT_SECRET+x}\" || exit 31; " +
		"test -n \"${E2E_PERSONAL_CHILD_SECRET+x}\" || exit 32; " +
		"test -f /home/agentapi/.e2e-team-parent-secret || exit 33; " +
		"test -f /home/agentapi/.e2e-personal-child-secret || exit 34; " +
		"for attempt in $(seq 1 90); do secret_list=$(ccplant client list-secrets 2>/dev/null) && " +
		"printf '%s' \"$secret_list\" | jq -e --arg tid " + teamID + " --arg tname " + teamLabel + " --arg pid " + personalID + " --arg pname " + personalLabel +
		" '.secrets | length == 2 and any(.[]; .id == $tid and .name == $tname) and any(.[]; .id == $pid and .name == $pname)' >/dev/null && break; unset secret_list; sleep 2; done; " +
		"test \"$attempt\" -lt 90 || exit 35; unset secret_list; " +
		"team_value=$(ccplant client get-secret " + teamID + " token 2>/dev/null) || exit 36; " +
		"personal_value=$(ccplant client get-secret " + personalID + " token 2>/dev/null) || exit 37; " +
		"team_file=$(cat /home/agentapi/.e2e-team-parent-secret) || exit 38; personal_file=$(cat /home/agentapi/.e2e-personal-child-secret) || exit 39; " +
		"test -n \"$team_value\" && test \"$team_value\" = \"$personal_value\" && " +
		"test \"$team_value\" = \"$E2E_TEAM_PARENT_SECRET\" && test \"$team_value\" = \"$E2E_PERSONAL_CHILD_SECRET\" && " +
		"test \"$team_value\" = \"$team_file\" && test \"$team_value\" = \"$personal_file\" || exit 44; " +
		"for attempt in $(seq 1 90); do if verification_value=$(ccplant client consume-secret 2>/dev/null); then break; fi; sleep 2; done; " +
		"test \"$attempt\" -lt 90 || exit 40; " +
		"test \"$team_value\" = \"$verification_value\" && test \"$personal_value\" = \"$verification_value\" || exit 41; " +
		"test \"$E2E_TEAM_PARENT_SECRET\" = \"$verification_value\" && test \"$E2E_PERSONAL_CHILD_SECRET\" = \"$verification_value\" || exit 42; " +
		"test \"$team_file\" = \"$verification_value\" && test \"$personal_file\" = \"$verification_value\" || exit 43; " +
		"unset E2E_TEAM_PARENT_SECRET E2E_PERSONAL_CHILD_SECRET team_value personal_value team_file personal_file verification_value; exec {{ .Command }}"
}
