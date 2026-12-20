//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestCompatibleAPISettingsSecret(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run three preview sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}

	c := client(t)
	name := apitest.UniqueName()
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("user info did not include principal_id")
	}
	secretsPath := "/settings/" + url.PathEscape(user.PrincipalID) + "/secrets"
	cleanup := func(path string) {
		t.Helper()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := c.Do(ctx, http.MethodDelete, path, nil, nil,
				http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("cleanup %s: %v", path, err)
			}
		})
	}
	createSecret := func(suffix string, values map[string]string, tags ...string) string {
		t.Helper()
		var secret struct {
			ID string `json:"id"`
		}
		request(t, c, http.MethodPost, secretsPath, map[string]any{
			"name": name + suffix, "values": values, "tags": tags,
		}, &secret, http.StatusCreated)
		if secret.ID == "" {
			t.Fatal("create secret did not return an ID")
		}
		cleanup(secretsPath + "/" + url.PathEscape(secret.ID))
		return secret.ID
	}

	const (
		gateway = "http://127.0.0.1:19677/gateway"
		key     = "ccplant-e2e-compatible-api-fixture"
		piKey   = "ccplant-e2e-pi-compatible-api-fixture"
	)
	ordinaryID := createSecret("-ordinary", map[string]string{"type": "compatible_api_settings"}, "unrelated")
	claudeID := createSecret("-claude", map[string]string{
		"claude_base_url": gateway, "claude_api_key": key, "claude_endpoint_path": "/claude-messages",
	}, "compatible-api-settings")
	codexID := createSecret("-codex", map[string]string{
		"codex_base_url": gateway, "codex_api_key": key, "codex_endpoint_path": "/codex-responses",
	}, "compatible-api-settings")
	piID := createSecret("-pi", map[string]string{
		"pi_base_url": "http://127.0.0.1:19677/pi-gateway", "pi_api_key": piKey,
		"pi_endpoint_path": "/pi-completions",
	}, "compatible-api-settings")
	var listed json.RawMessage
	request(t, c, http.MethodGet, secretsPath+"?tag=compatible-api-settings", nil, &listed, http.StatusOK)
	list := string(listed)
	if !strings.Contains(list, claudeID) || !strings.Contains(list, codexID) || !strings.Contains(list, piID) || strings.Contains(list, ordinaryID) {
		t.Fatal("compatible API secret filter did not select exactly the relevant fixtures")
	}
	for _, value := range []string{gateway, key, piKey, "/claude-messages"} {
		if strings.Contains(list, value) {
			t.Fatal("the filtered list exposed a secret value")
		}
	}

	profilePayload := func(secretIDs map[string]string) map[string]any {
		return map[string]any{
			"name": name, "scope": "user", "is_default": false,
			"config": map[string]any{
				"pool": pool, "compatible_api_secret_ids": secretIDs,
				"params":                   map[string]any{"model": "e2e-fixture-model", "session_ttl": "10m", "codex_auth_mode": "openai_compatible", "claude_auth_mode": "anthropic_compatible"},
				"command_wrapper_template": compatibleAPISecretProbeWrapper,
			},
		}
	}
	request(t, c, http.MethodPost, "/session-profiles", profilePayload(map[string]string{"claude": ordinaryID}), nil, http.StatusBadRequest)
	var profile struct {
		ID     string `json:"id"`
		Config struct {
			SecretIDs map[string]string `json:"compatible_api_secret_ids"`
		} `json:"config"`
	}
	request(t, c, http.MethodPost, "/session-profiles", profilePayload(map[string]string{"claude": claudeID, "codex": codexID, "pi": piID}), &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("create profile did not return an ID")
	}
	cleanup("/session-profiles/" + url.PathEscape(profile.ID))
	if profile.Config.SecretIDs["claude"] != claudeID || profile.Config.SecretIDs["codex"] != codexID || profile.Config.SecretIDs["pi"] != piID {
		t.Fatal("profile did not return its compatible API secret reference")
	}

	for _, agent := range []string{"claude-acp", "codex-acp", "pi"} {
		t.Run(agent, func(t *testing.T) {
			var session struct {
				ID string `json:"session_id"`
			}
			start := map[string]any{
				"scope": "user", "session_profile_id": profile.ID,
				"params": map[string]any{"agent_type": agent},
			}
			var preview struct {
				Settings map[string]json.RawMessage `json:"settings"`
			}
			request(t, c, http.MethodPost, "/start?dry_run=true", start, &preview, http.StatusOK)
			if len(preview.Settings) == 0 {
				t.Fatal("session preview did not include settings")
			}
			// The caller-supplied probe contains the test fixture values.
			delete(preview.Settings, "startup")
			materialized, err := json.Marshal(preview.Settings)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{gateway, key, piKey, "pi-gateway", "/claude-messages", "/codex-responses", "/pi-completions"} {
				if strings.Contains(string(materialized), value) {
					t.Fatal("session preview exposed mounted secret values")
				}
			}
			request(t, c, http.MethodPost, "/start", start, &session, http.StatusOK, http.StatusCreated, http.StatusAccepted)
			if session.ID == "" {
				t.Fatal("start did not return a session ID")
			}
			sessionPath := "/sessions/" + url.PathEscape(session.ID)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil,
					http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
					t.Errorf("cleanup session: %v", err)
				}
			})
			var proof struct {
				ID string `json:"secret_id"`
			}
			request(t, c, http.MethodPost, sessionPath+"/secrets", map[string]any{
				"value": consumeSecretValue(t), "expires_in_seconds": 300,
			}, &proof, http.StatusCreated)
			if proof.ID == "" {
				t.Fatal("create verification secret did not return an ID")
			}
			waitForSecretConsumed(t, c, session.ID, proof.ID, 4*time.Minute)
		})
	}
}

// Probe the real session relay using the URL and key supplied to each agent.
// The loopback fixture checks the exact upstream path and authentication header.
const compatibleAPISecretProbeWrapper = `node <<'PROBE' || exit 42
const fs = require('node:fs');
const http = require('node:http');
const env = process.env;
let base, apiKey, defaultPath, upstreamPath;
let expectedKey = 'ccplant-e2e-compatible-api-fixture';
switch (env.AGENTAPI_AGENT_TYPE) {
  case 'claude-acp':
    base = env.ANTHROPIC_BASE_URL;
    apiKey = env.ANTHROPIC_API_KEY;
    defaultPath = '/v1/messages';
    upstreamPath = '/gateway/claude-messages';
    break;
  case 'codex-acp': {
    const config = JSON.parse(env.CODEX_CONFIG);
    base = config.model_providers[config.model_provider].base_url;
    apiKey = env.CCPLANT_CODEX_API_KEY;
    defaultPath = '/responses';
    upstreamPath = '/gateway/codex-responses';
    break;
  }
  case 'pi': {
    const provider = JSON.parse(fs.readFileSync(env.HOME + '/.pi/agent/models.json')).providers.ccplant;
    if (provider.apiKey !== '$OPENAI_API_KEY') process.exit(43);
    base = provider.baseUrl;
    apiKey = env.OPENAI_API_KEY;
    expectedKey = 'ccplant-e2e-pi-compatible-api-fixture';
    defaultPath = '/chat/completions';
    upstreamPath = '/pi-gateway/pi-completions';
    break;
  }
  default: process.exit(44);
}
if (apiKey !== expectedKey || !/^http:\/\/127\.0\.0\.1:\d+$/.test(base)) process.exit(45);
const server = http.createServer((req, res) => {
  const matched = req.url === upstreamPath && req.headers.authorization === 'Bearer ' + expectedKey;
  res.writeHead(matched ? 204 : 400).end();
});
server.on('error', () => process.exit(46));
server.listen(19677, '127.0.0.1', async () => {
  try {
    const response = await fetch(base + defaultPath, {
      method: 'POST', headers: { Authorization: 'Bearer ' + apiKey }, signal: AbortSignal.timeout(5000),
    });
    process.exit(response.status === 204 ? 0 : 47);
  } catch { process.exit(48); }
});
PROBE
for attempt in $(seq 1 90); do
  if ccplant client consume-secret >/dev/null 2>&1; then exec {{ .Command }}; fi
  sleep 2
done
exit 49
`
