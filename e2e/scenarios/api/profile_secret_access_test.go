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

func TestProfileSecretAccess(t *testing.T) {
	runProfileSecretAccess(t, false)
}

func TestSecretAuthorizedSessionRouting(t *testing.T) {
	runProfileSecretAccess(t, true)
}

func runProfileSecretAccess(t *testing.T, routeLifecycle bool) {
	runProfileSecretAccessWithProof(t, routeLifecycle, nil)
}

func runProfileSecretAccessWithProof(t *testing.T, routeLifecycle bool, proveSecret func(settingsName, secretID, plaintext string)) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the resource-consuming profile-secret scenario")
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
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}
	settingsName := url.PathEscape(user.PrincipalID)

	var secret struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/settings/"+settingsName+"/secrets", map[string]any{
		"name": name + "-secret",
		"values": map[string]string{
			"file-token": secretValue,
			"token":      secretValue,
		},
		"projections": []map[string]any{
			{"key": "token", "type": "env", "env_name": "E2E_PROFILE_SECRET"},
			{"key": "file-token", "type": "file", "path": ".e2e-profile-secret", "permissions": "0600"},
		},
	}, &secret, http.StatusCreated)
	if secret.ID == "" {
		t.Fatal("create settings secret response must contain id")
	}
	if proveSecret != nil {
		proveSecret(user.PrincipalID, secret.ID, secretValue)
	}

	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "description": "E2E profile secret API access; automatically deleted",
		"scope": "user", "is_default": false,
		"config": map[string]any{
			"pool":                     pool,
			"secret_ids":               []string{secret.ID},
			"command_wrapper_template": profileSecretWrapper(secret.ID, name+"-secret"),
			"params": map[string]any{
				"agent_type":  agentType,
				"session_ttl": "10m",
			},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("create profile response must contain id")
	}

	var sessionID string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if sessionID != "" {
			if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID), nil, nil,
				http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
				t.Errorf("cleanup session %s failed: %v", sessionID, err)
			}
		}
		if err := c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup profile %s failed: %v", profile.ID, err)
		}
		if err := c.Do(ctx, http.MethodDelete, "/settings/"+settingsName+"/secrets/"+url.PathEscape(secret.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup settings secret %s failed: %v", secret.ID, err)
		}
	})

	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope":              "user",
		"session_profile_id": profile.ID,
		"tags":               map[string]string{"e2e_run": name},
		"params": map[string]any{
			"pool":        pool,
			"agent_type":  agentType,
			"session_ttl": "10m",
		},
	}, &created, http.StatusOK)
	if created.SessionID == "" {
		t.Fatal("start response must contain session_id")
	}
	sessionID = created.SessionID

	var registered struct {
		SecretID string `json:"secret_id"`
	}
	request(t, c, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/secrets", map[string]any{
		"value": secretValue, "expires_in_seconds": 300,
	}, &registered, http.StatusCreated)
	secretValue = ""
	if registered.SecretID == "" {
		t.Fatal("register verification secret response must contain secret_id")
	}

	waitForSecretConsumed(t, c, sessionID, registered.SecretID, 4*time.Minute)
	if !routeLifecycle {
		return
	}

	// The consumed one-time value proves that the workload received its
	// profile-selected settings Secret through the route capability and projections. The wrapper
	// intentionally runs before the selected agent, so keep route lifecycle
	// independent from agent credentials by using a second plain session.
	request(t, c, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID), nil, nil,
		http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
	sessionID = ""
	runSecretAuthorizedRouteLifecycle(t, c, pool)
}

func runSecretAuthorizedRouteLifecycle(t *testing.T, c *apitest.Client, pool string) {
	t.Helper()
	tag := apitest.UniqueName()
	var started searchSession
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": "pi", "docker": map[string]any{"enabled": false},
		},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("route lifecycle start returned no public session ID")
	}
	proxyPath := "/" + url.PathEscape(started.SessionID)
	sessionPath := "/sessions/" + url.PathEscape(started.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = c.Do(ctx, http.MethodDelete, sessionPath, nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
	})

	waitForSessionStatus(t, c, tag, started.SessionID, 4*time.Minute, "active", "running")
	requireReadyRouteRuntime(t, c, proxyPath)
	requirePublicRoute(t, c, tag, started.SessionID)

	suspendSession(t, c, started.SessionID, time.Minute)
	var status struct{ Status string }
	request(t, c, http.MethodGet, proxyPath+"/status", nil, &status, http.StatusOK)
	if status.Status != "suspended" {
		t.Fatalf("secret-authorized route served status %q after suspend", status.Status)
	}
	request(t, c, http.MethodGet, proxyPath+"/messages", nil, nil, http.StatusServiceUnavailable)
	waitForSessionStatus(t, c, tag, started.SessionID, 3*time.Minute, "active", "running")
	requireReadyRouteRuntime(t, c, proxyPath)
	requirePublicRoute(t, c, tag, started.SessionID)

	request(t, c, http.MethodDelete, sessionPath, nil, nil,
		http.StatusOK, http.StatusAccepted, http.StatusNoContent)
	deadline := time.Now().Add(time.Minute)
	for len(readRouteSessions(t, c, tag)) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("deleted secret-authorized route remained visible")
		}
		time.Sleep(2 * time.Second)
	}
	request(t, c, http.MethodGet, proxyPath+"/status", nil, nil, http.StatusNotFound)
}

func profileSecretWrapper(secretID, secretName string) string {
	id := strconv.Quote(secretID)
	name := strconv.Quote(secretName)
	return "test -n \"${E2E_PROFILE_SECRET+x}\" || exit 21; " +
		"test -f /home/agentapi/.e2e-profile-secret || exit 22; " +
		"for attempt in $(seq 1 90); do " +
		"secret_list=$(ccplant client list-secrets 2>/dev/null) && " +
		"printf '%s' \"$secret_list\" | jq -e --arg id " + id + " --arg name " + name +
		" '.secrets == [{id: $id, name: $name, keys: [\"file-token\", \"token\"]}]' >/dev/null && break; " +
		"unset secret_list; sleep 2; done; " +
		"test \"$attempt\" -lt 90 || exit 23; unset secret_list; " +
		"profile_value=$(ccplant client get-secret " + id + " token 2>/dev/null) || exit 24; " +
		"profile_file_value=$(cat /home/agentapi/.e2e-profile-secret) || exit 27; " +
		"for attempt in $(seq 1 90); do " +
		"if verification_value=$(ccplant client consume-secret 2>/dev/null); then break; fi; sleep 2; done; " +
		"test \"$attempt\" -lt 90 || exit 25; " +
		"test \"$profile_value\" = \"$verification_value\" || exit 26; " +
		"test \"$E2E_PROFILE_SECRET\" = \"$verification_value\" || exit 28; " +
		"test \"$profile_file_value\" = \"$verification_value\" || exit 29; " +
		"unset E2E_PROFILE_SECRET profile_value profile_file_value verification_value; exec {{ .Command }}"
}
