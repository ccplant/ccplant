//go:build e2e

package api_test

import (
	"context"
	"github.com/ccplant/ccplant/e2e/pkg/apitest"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

type authAttempt struct {
	ID              string    `json:"attempt_id"`
	Status          string    `json:"status"`
	VerificationURI string    `json:"verification_uri"`
	ExpiresAt       time.Time `json:"expires_at"`
}

func TestAuthAttemptStateMachine(t *testing.T) {
	managerID := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID"))
	if managerID == "" {
		t.Fatal("E2E_PARAM_MANAGER_ID must identify the dedicated preview Session Manager")
	}
	challengeFixture := os.Getenv("E2E_PARAM_AUTH_CHALLENGE_FIXTURE") == "true"
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if challengeFixture && !regexp.MustCompile(`^ccplant-pr-[1-9][0-9]*$`).MatchString(namespace) {
		t.Fatal("the Antigravity challenge fixture requires E2E_PARAM_MANAGER_NAMESPACE to be a dedicated PR namespace")
	}
	c := client(t)
	for _, provider := range []struct {
		name, start, attempt, idPrefix string
	}{
		{"Codex", "/codex/device-auth", "/codex/device-auth", "cda-"},
		{"Antigravity", "/antigravity/auth/sso", "/antigravity/auth", "aga-"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			starter := c
			var generic, reader, outsider, canceller, input *apitest.Client
			var readerPath string
			{
				var team struct {
					ID string `json:"team_id"`
				}
				request(t, c, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
				if team.ID == "" {
					t.Fatal("team missing")
				}
				cleanupAuthorizationResource(t, c, "/teams/"+url.PathEscape(team.ID))
				issue := func(teamID string, permissions ...string) (*apitest.Client, string) {
					t.Helper()
					body := map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": permissions, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}
					if teamID != "" {
						body["scope"] = "team"
						body["team_id"] = teamID
					}
					var token tokenStateCreateResponse
					request(t, c, http.MethodPost, "/api-tokens", body, &token, http.StatusCreated)
					if token.Token.ID == "" || token.PlaintextToken == "" {
						t.Fatal("token missing")
					}
					path := "/api-tokens/" + url.PathEscape(token.Token.ID)
					cleanupAuthorizationResource(t, c, path)
					return c.WithBearer(token.PlaintextToken), path
				}

				generic, _ = issue("", "session:read", "session:create", "credentials:write")
				prefix := "codex_auth:"
				if provider.name == "Antigravity" {
					prefix = "antigravity_auth:"
					input, _ = issue("", prefix+"input")
				}
				starter, _ = issue("", prefix+"create")
				readerOps := []string{prefix + "config", prefix + "read"}
				if provider.name == "Codex" {
					readerOps = append(readerOps, prefix+"exchange")
				}
				reader, readerPath = issue("", readerOps...)
				canceller, _ = issue("", prefix+"cancel")
				outsiderOps := []string{prefix + "read", prefix + "cancel", prefix + "create"}
				if provider.name == "Antigravity" {
					outsiderOps = append(outsiderOps, prefix+"input")
				}
				outsider, _ = issue(team.ID, outsiderOps...)
				request(t, generic, http.MethodGet, provider.attempt+"/config", nil, nil, http.StatusForbidden)
				request(t, reader, http.MethodGet, provider.attempt+"/config", nil, nil, http.StatusOK)
				for _, denied := range []*apitest.Client{generic, outsider} {
					request(t, denied, http.MethodPost, provider.start, map[string]string{"scope": "user", "manager_id": managerID}, nil, http.StatusForbidden)
				}
				request(t, starter, http.MethodPost, provider.start, map[string]string{"scope": "user", "manager_id": apitest.UniqueName()}, nil, http.StatusServiceUnavailable)
			}
			start := func() authAttempt {
				t.Helper()
				var a authAttempt
				request(t, starter, http.MethodPost, provider.start, map[string]string{
					"manager_id": managerID,
					"scope":      "user",
				}, &a, http.StatusAccepted)
				if !strings.HasPrefix(a.ID, provider.idPrefix) || len(a.ID) != len(provider.idPrefix)+32 {
					t.Fatal("invalid attempt ID")
				}
				t.Logf("Created %s attempt %s", provider.name, a.ID)
				t.Cleanup(func() {
					ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
					defer stop()
					if err := c.Do(ctx, http.MethodDelete, provider.attempt+"/"+a.ID, nil, nil, http.StatusNoContent); err != nil {
						t.Errorf("cleanup of attempt %s: %v", a.ID, err)
					}
				})
				if !a.ExpiresAt.After(time.Now()) {
					t.Fatal("attempt deadline must be in the future")
				}
				return a
			}
			path := func(a authAttempt) string { return provider.attempt + "/" + a.ID }
			read := func(a authAttempt) authAttempt {
				t.Helper()
				var current authAttempt
				request(t, c, http.MethodGet, path(a), nil, &current, http.StatusOK)
				if current.ID != a.ID || !current.ExpiresAt.Equal(a.ExpiresAt) {
					t.Fatal("attempt identity or deadline changed")
				}
				return current
			}

			first := start()
			{
				request(t, generic, http.MethodGet, path(first), nil, nil, http.StatusForbidden)
				if provider.name == "Codex" {
					request(t, generic, http.MethodPost, provider.start+"/token", nil, nil, http.StatusForbidden)
					request(t, reader, http.MethodGet, provider.start+"/token", nil, nil, http.StatusNotFound)
					if got := read(first).Status; got != "starting" && got != "waiting_for_user" {
						t.Fatalf("expected an in-progress Codex attempt, got %s", got)
					}
					requireLegacyCodexStatus(t, reader, "pending")
				} else {
					payload := map[string]string{"input": "fixture"}
					request(t, reader, http.MethodPost, path(first)+"/input", payload, nil, http.StatusForbidden)
					request(t, outsider, http.MethodPost, path(first)+"/input", payload, nil, http.StatusNotFound)
					request(t, starter, http.MethodPost, provider.start, map[string]any{"manager_id": managerID, "scope": "user", "replace": true}, nil, http.StatusForbidden)
				}
				request(t, reader, http.MethodGet, path(first), nil, nil, http.StatusOK)
				request(t, reader, http.MethodDelete, path(first), nil, nil, http.StatusForbidden)
				request(t, outsider, http.MethodGet, path(first), nil, nil, http.StatusNotFound)
				request(t, outsider, http.MethodDelete, path(first), nil, nil, http.StatusNotFound)
				request(t, c, http.MethodDelete, readerPath, nil, nil, http.StatusNoContent)
				request(t, reader, http.MethodGet, path(first), nil, nil, http.StatusUnauthorized)
			}
			if provider.name == "Antigravity" && challengeFixture {
				provideAntigravityChallenge(t, namespace, first.ID)
			}
			deadline := time.Now().Add(90 * time.Second)
			for {
				current := read(first)
				if current.Status == "waiting_for_user" && current.VerificationURI != "" {
					break
				}
				if current.Status != "starting" && current.Status != "waiting_for_user" {
					t.Fatalf("worker reached %s before presenting a challenge", current.Status)
				}
				if time.Now().After(deadline) {
					t.Fatal("worker did not present a challenge")
				}
				time.Sleep(time.Second)
			}
			request(t, c, http.MethodPost, provider.start, map[string]string{
				"manager_id": managerID, "scope": "user",
			}, nil, http.StatusConflict)
			if input != nil {
				request(t, input, http.MethodPost, path(first)+"/input", map[string]string{"input": "sm10-fixture"}, nil, http.StatusNoContent)
			}
			request(t, canceller, http.MethodDelete, path(first), nil, nil, http.StatusNoContent)
			if input != nil {
				request(t, input, http.MethodPost, path(first)+"/input", map[string]string{"input": "sm10-stale"}, nil, http.StatusConflict)
			}
			if got := read(first).Status; got != "cancelled" {
				t.Fatalf("cancelled attempt status = %s", got)
			}
			if provider.name == "Codex" {
				// The scoped reader was revoked above. Poll as the same owner.
				requireLegacyCodexStatus(t, c, "denied")
			}
			second := start()
			if first.ID == second.ID {
				t.Fatal("new attempt reused the cancelled attempt ID")
			}
			request(t, c, http.MethodDelete, path(first), nil, nil, http.StatusNoContent)
			if got := read(first).Status; got != "cancelled" {
				t.Fatalf("repeated cancel changed terminal state to %s", got)
			}
			if got := read(second).Status; got != "starting" && got != "waiting_for_user" {
				t.Fatalf("new attempt changed unexpectedly to %s", got)
			}
		})
	}
}

func requireLegacyCodexStatus(t *testing.T, c *apitest.Client, want string) {
	t.Helper()
	var result map[string]any
	request(t, c, http.MethodPost, "/codex/device-auth/token", nil, &result, http.StatusOK)
	if len(result) != 1 || result["status"] != want {
		t.Fatalf("legacy Codex poll must return only status=%s", want)
	}
}

// Use the callback credentials of this test's own worker. Run inside the Pod so
// the request file and bearer token never leave the workload.
func provideAntigravityChallenge(t *testing.T, namespace, attempt string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	pod := "codex-auth-" + attempt
	wait := exec.CommandContext(ctx, "kubectl", "-n", namespace, "wait",
		"--for=condition=Ready", "--timeout=60s", "pod/"+pod)
	if err := wait.Run(); err != nil {
		t.Fatalf("Antigravity fixture worker was not ready: %v", err)
	}
	callback := "https://ccplant-api-" + strings.TrimPrefix(namespace, "ccplant-") + ".fly.dev/internal/antigravity-auth"
	command := exec.CommandContext(ctx, "kubectl", "-n", namespace, "exec", pod, "-c", "antigravity-auth",
		"--", "node", "-e", antigravityChallengeFixture, attempt, callback)
	if err := command.Run(); err != nil {
		t.Fatalf("Antigravity fixture could not report its challenge: %v", err)
	}
	t.Log("Antigravity worker sent a fixture challenge")
}

const antigravityChallengeFixture = `
const fs = require("node:fs");
const request = JSON.parse(fs.readFileSync("/run/agentapi/request.json", "utf8"));
const [attempt, callback] = process.argv.slice(1);
if (request.attempt_id !== attempt || request.provider !== "antigravity" || request.callback_url !== callback) {
  process.exit(1);
}
fetch(callback + "/" + attempt + "/challenge", {
  method: "POST",
  redirect: "error",
  signal: AbortSignal.timeout(10000),
  headers: {
    Authorization: "Bearer " + request.token,
    "Content-Type": "application/json"
  },
  body: JSON.stringify({
    verification_uri: "https://example.invalid/sm10",
    transcript: "SM-10 test challenge"
  })
}).then(response => {
  if (response.status !== 204) process.exitCode = 1;
}, () => { process.exitCode = 1; });
`
