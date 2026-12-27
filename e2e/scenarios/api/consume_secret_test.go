//go:build e2e

package api_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionSecretStateMachine(t *testing.T) {
	runSessionSecret(t, false, false)
}

func TestSessionSecretPermissions(t *testing.T) {
	runSessionSecret(t, true, false)
}

func TestOneTimeSecretAuthorization(t *testing.T) {
	runSessionSecret(t, true, true)
}

func runSessionSecret(t *testing.T, checkPermissions, checkRenewal bool) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the resource-consuming consume-secret scenario")
	}

	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		pool = "fly-dev"
	}
	agentType := strings.TrimSpace(os.Getenv("E2E_PARAM_AGENT_TYPE"))
	if agentType == "" {
		agentType = "codex-acp"
	}

	secretValue := consumeSecretValue(t)

	c := client(t)
	name := apitest.UniqueName()
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "description": "E2E consume-secret profile; automatically deleted",
		"scope": "user", "is_default": false,
		"config": map[string]any{
			"pool":                     pool,
			"command_wrapper_template": consumeSecretWrapperWithDelay(checkRenewal),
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

	writer, reader, renew := c, c, c
	var other *apitest.Client
	var writerPath string
	path := "/sessions/" + url.PathEscape(sessionID) + "/secrets"
	if checkPermissions {
		issue := func(team string, perms ...string) (*apitest.Client, string) {
			t.Helper()
			body := map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": perms, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}
			if team != "" {
				body["scope"] = "team"
				body["team_id"] = team
			}
			var token tokenStateCreateResponse
			request(t, c, http.MethodPost, "/api-tokens", body, &token, http.StatusCreated)
			if token.Token.ID == "" || token.PlaintextToken == "" {
				t.Fatal("missing temporary token")
			}
			tokenPath := "/api-tokens/" + url.PathEscape(token.Token.ID)
			cleanupAuthorizationResource(t, c, tokenPath)
			return c.WithBearer(token.PlaintextToken), tokenPath
		}
		var team struct {
			ID string `json:"team_id"`
		}
		request(t, c, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
		if team.ID == "" {
			t.Fatal("missing temporary team")
		}
		cleanupAuthorizationResource(t, c, "/teams/"+url.PathEscape(team.ID))
		other, _ = issue(team.ID, "one_time_secret:list", "one_time_secret:create", "one_time_secret:reauthorize")
		generic, revoke := issue("", "session:read", "session:create", "session_secret:list", "session_secret:create", "session_secret:reauthorize")
		request(t, generic, http.MethodGet, path, nil, nil, http.StatusForbidden)
		request(t, generic, http.MethodPost, path, map[string]string{"value": "denied"}, nil, http.StatusForbidden)
		request(t, generic, http.MethodPost, path+"/missing/reauthorize", map[string]any{}, nil, http.StatusForbidden)
		request(t, c, http.MethodDelete, revoke, nil, nil, http.StatusOK, http.StatusNoContent)
		request(t, generic, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
		writer, writerPath = issue("", "one_time_secret:create")
		reader, _ = issue("", "one_time_secret:list")
		renew, _ = issue("", "one_time_secret:reauthorize")
		request(t, writer, http.MethodGet, path, nil, nil, http.StatusForbidden)
		request(t, reader, http.MethodPost, path, map[string]string{"value": "denied"}, nil, http.StatusForbidden)
	}
	var registered struct {
		SecretID string `json:"secret_id"`
	}
	request(t, writer, http.MethodPost, path, map[string]any{
		"value": secretValue, "expires_in_seconds": 300,
	}, &registered, http.StatusCreated)
	secretValue = ""
	if registered.SecretID == "" {
		t.Fatal("register secret response must contain secret_id")
	}

	firstConsumedAt := waitForSecretConsumedAfter(t, reader, sessionID, registered.SecretID, "", 4*time.Minute)
	reauthorize := path + "/" + url.PathEscape(registered.SecretID) + "/reauthorize"
	if checkPermissions {
		// The owner just observed this consumed ID. Scoped storage hides the
		// session with 404, while a controller-level denial returns 403.
		denied := []int{http.StatusForbidden, http.StatusNotFound}
		request(t, other, http.MethodGet, path, nil, nil, denied...)
		request(t, other, http.MethodPost, path, map[string]string{"value": "denied"}, nil, denied...)
		request(t, other, http.MethodPost, reauthorize, map[string]any{}, nil, denied...)
		request(t, writer, http.MethodPost, reauthorize, map[string]any{}, nil, http.StatusForbidden)
	}
	if checkRenewal {
		request(t, renew, http.MethodPost, reauthorize, map[string]any{"expires_in_seconds": 3601}, nil, http.StatusBadRequest)
		request(t, c, http.MethodDelete, writerPath, nil, nil, http.StatusNoContent)
		request(t, writer, http.MethodPost, path, map[string]string{"value": "denied"}, nil, http.StatusUnauthorized)
	}
	request(t, renew, http.MethodPost, reauthorize, map[string]any{
		"expires_in_seconds": 300,
	}, nil, http.StatusOK)
	if checkRenewal {
		// The fixture pauses between reads. A second renewal of a pending
		// authorization must conflict and cannot extend its lifetime.
		request(t, renew, http.MethodPost, reauthorize, map[string]any{}, nil, http.StatusConflict)
	}
	waitForSecretConsumedAfter(t, reader, sessionID, registered.SecretID, firstConsumedAt, 2*time.Minute)
}

func consumeSecretValue(t *testing.T) string {
	t.Helper()
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		t.Fatal("generate one-time secret")
	}
	return hex.EncodeToString(value[:])
}

func consumeSecretWrapperWithDelay(delay bool) string {
	pause := ""
	if delay {
		pause = "sleep 30; "
	}
	return "for attempt in $(seq 1 90); do " +
		"if secret_value=$(ccplant client consume-secret 2>/dev/null); then " +
		"unset secret_value; break; fi; sleep 2; done; " +
		"test \"$attempt\" -lt 90 || exit 30; " +
		"if ccplant client consume-secret >/dev/null 2>&1; then exit 31; fi; " + pause +
		"for attempt in $(seq 1 60); do " +
		"if secret_value=$(ccplant client consume-secret 2>/dev/null); then " +
		"unset secret_value; break; fi; sleep 2; done; " +
		"test \"$attempt\" -lt 60 || exit 32; " +
		"if ccplant client consume-secret >/dev/null 2>&1; then exit 33; fi; " +
		"exec {{ .Command }}"
}

func waitForSecretConsumedAfter(t *testing.T, c *apitest.Client, sessionID, secretID, previousConsumedAt string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var result struct {
			Secrets []struct {
				SecretID   string `json:"secret_id"`
				Status     string `json:"status"`
				ConsumedAt string `json:"consumed_at"`
			} `json:"secrets"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := c.Do(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/secrets", nil, &result, http.StatusOK)
		cancel()
		if err == nil {
			for _, secret := range result.Secrets {
				if secret.SecretID == secretID && secret.Status == "consumed" && secret.ConsumedAt != "" && secret.ConsumedAt != previousConsumedAt {
					return secret.ConsumedAt
				}
			}
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("session %s did not consume one-time secret %s", sessionID, secretID)
		}
		time.Sleep(2 * time.Second)
	}
}

func waitForSecretConsumed(t *testing.T, c *apitest.Client, sessionID, secretID string, timeout time.Duration) {
	t.Helper()
	waitForSecretConsumedAfter(t, c, sessionID, secretID, "", timeout)
}
