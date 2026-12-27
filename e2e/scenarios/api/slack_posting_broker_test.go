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
	"github.com/google/uuid"
)

func TestSlackPostingBrokerDryRun(t *testing.T) {
	testSlackPostingBroker(t, false)
}

func TestSlackWebAPIProxy(t *testing.T) {
	testSlackPostingBroker(t, true)
}

func testSlackPostingBroker(t *testing.T, webAPI bool) {
	t.Helper()
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a Kubernetes session")
	}
	pool, namespace := os.Getenv("E2E_PARAM_POOL"), os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if pool == "" || namespace == "" {
		t.Fatal("pool and manager_namespace are required")
	}

	c := client(t)
	tag := apitest.UniqueName()
	var credential map[string]any
	if webAPI {
		var user struct {
			PrincipalID string `json:"principal_id"`
		}
		request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
		if user.PrincipalID == "" {
			t.Fatal("missing principal ID")
		}
		path := "/settings/" + url.PathEscape(user.PrincipalID) + "/secrets"
		var secret struct{ ID string }
		request(t, c, http.MethodPost, path, map[string]any{
			"name": tag, "tags": []string{"slack-bot-token"},
			"values": map[string]string{"bot_token": "xoxb-e2e-invalid-" + tag},
		}, &secret, http.StatusCreated)
		cleanupAuthorizationResource(t, c, path+"/"+url.PathEscape(secret.ID))
		credential = map[string]any{"secret_id": secret.ID, "allow_web_api": true}
	} else {
		var bot struct {
			ID string `json:"id"`
		}
		request(t, c, http.MethodPost, "/slackbots", map[string]any{
			"name": tag, "scope": "user", "status": "active", "bot_token": "xoxb-e2e-dry-run-only", "allowed_channel_names": []string{tag},
		}, &bot, http.StatusCreated)
		cleanupAuthorizationResource(t, c, "/slackbots/"+url.PathEscape(bot.ID))
		credential = map[string]any{"slackbot_id": bot.ID}
	}

	const allowed, denied = "C0123456789", "C0987654321"
	profileInput := func(channel string) map[string]any {
		if !webAPI {
			credential["allowed_channel_ids"] = []string{channel}
		}
		return map[string]any{
			"name": tag, "scope": "user",
			"config": map[string]any{
				"slack_posting": credential,
			},
		}
	}
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", profileInput(allowed), &profile, http.StatusCreated, http.StatusOK)
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	cleanupAuthorizationResource(t, c, profilePath)

	var session struct {
		ID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profile.ID, "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
	}, &session, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if session.ID == "" {
		t.Fatal("start response did not contain session_id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(session.ID), nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete Slack posting session: %v", err)
		}
	})
	status := waitForSessionStatus(t, c, tag, session.ID, 3*time.Minute, "active", "running", "stable", "error", "failed")
	if status == "error" || status == "failed" {
		t.Fatalf("session failed before becoming ready: %s", status)
	}
	// Select only this session in the dedicated namespace.
	runnerID := waitForDinDRunnerID(t, c, session.ID, pool, 90*time.Second)
	// The delivery record below verifies that the selected Pod owns this session.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-l", "agentapi.proxy/session-id="+runnerID,
		"-o", "jsonpath={.items[*].metadata.name}").Output()
	if err != nil {
		t.Fatalf("find preview session Pod: %v", err)
	}
	pods := strings.Fields(string(raw))
	if len(pods) != 1 {
		t.Fatalf("expected one session Pod in the dedicated namespace, found %v", pods)
	}
	pod := pods[0]
	skill, err := apitest.KubectlCommand(ctx, namespace, "exec", pod, "-c", "agentapi", "--",
		"cat", "/home/agentapi/.pi/agent/skills/ccplant-slack-posting/SKILL.md").Output()
	if err != nil || !strings.Contains(string(skill), "name: ccplant-slack-posting") ||
		!strings.Contains(string(skill), "/slack/api/chat.postMessage?dry_run=true") {
		t.Fatalf("embedded Slack posting skill missing from the Pi session: %v", err)
	}

	probe := func(args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		command := []string{"exec", pod, "-c", "agentapi", "--", "curl", "-sS", "--unix-socket", "/tmp/ccplant/provisioner.sock"}
		output, err := apitest.KubectlCommand(ctx, namespace, append(command, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("call Slack provisioner broker: %v\n%s", err, output)
		}
		return output
	}
	const authTest = "http://unix/slack/api/auth.test"
	if webAPI {
		for _, args := range [][]string{{authTest}, {"--data", "example=value", authTest}} {
			var result struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			output := probe(append([]string{"--fail-with-body"}, args...)...)
			if err := json.Unmarshal(output, &result); err != nil || result.OK || result.Error != "invalid_auth" {
				t.Fatalf("expected Slack to reject the test credential, got %s", output)
			}
		}
		// Exercise the socket directly from the runtime used by Node Slack clients.
		nodeCtx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		output, err := apitest.KubectlCommand(nodeCtx, namespace, "exec", pod, "-c", "agentapi", "--",
			"env", "AGENTAPI_PROXY_ENDPOINT=unix:///tmp/ccplant/provisioner.sock", "node", "-e", `
const http = require('node:http')
const endpoint = process.env.AGENTAPI_PROXY_ENDPOINT
if (!endpoint?.startsWith('unix:///')) throw new Error('missing provisioner socket')
const req = http.get({
  socketPath: endpoint.slice('unix://'.length),
  path: '/slack/api/auth.test',
}, res => {
  res.setEncoding('utf8')
  let body = ''
  res.on('data', chunk => { body += chunk })
  res.on('end', () => {
    if (res.statusCode !== 200 || JSON.parse(body).error !== 'invalid_auth') {
      throw new Error('unexpected Slack response: ' + res.statusCode + ' ' + body)
    }
  })
})
req.setTimeout(10000, () => req.destroy(new Error('Slack socket request timed out')))
`).CombinedOutput()
		if err != nil {
			t.Fatalf("call Slack through the provisioner socket from Node: %v\n%s", err, output)
		}
		credential["allow_web_api"] = false
		credential["allowed_channel_ids"] = []string{allowed}
		request(t, c, http.MethodPut, profilePath, profileInput(allowed), nil, http.StatusOK)
	}
	if output := probe("-o", "/dev/null", "-w", "%{http_code}", authTest); strings.TrimSpace(string(output)) != "403" {
		t.Fatalf("expected the channel-scoped profile to reject auth.test, got %q", output)
	}
	if webAPI {
		return
	}
	const endpoint = "http://unix/slack/api/chat.postMessage?dry_run=true"
	post := func(channel string, args ...string) []byte {
		t.Helper()
		var payload = `{"channel":"` + channel + `","text":"dry-run","blocks":[{"type":"section","text":{"type":"plain_text","text":"rich"}}],"attachments":[{"text":"attachment"}]}`
		return probe(append([]string{"-H", "Content-Type: application/json", "--data-binary", payload, endpoint}, args...)...)
	}
	var result struct {
		OK     bool   `json:"ok"`
		DryRun bool   `json:"dry_run"`
		ID     string `json:"delivery_id"`
	}
	if output := post(allowed, "--fail-with-body"); json.Unmarshal(output, &result) != nil || !result.OK || !result.DryRun {
		t.Fatalf("unexpected dry-run response: %s", output)
	}
	if _, err := uuid.Parse(result.ID); err != nil {
		t.Fatalf("dry-run response has no valid delivery ID: %q", result.ID)
	}

	var record struct {
		ID        string    `json:"id"`
		SessionID string    `json:"session_id"`
		BotID     string    `json:"slackbot_id"`
		Channel   string    `json:"channel"`
		Status    string    `json:"status"`
		DryRun    bool      `json:"dry_run"`
		CreatedAt time.Time `json:"created_at"`
	}
	output := probe("--fail-with-body", "http://unix/slack/deliveries/"+result.ID)
	if err := json.Unmarshal(output, &record); err != nil || record.ID != result.ID || record.SessionID != session.ID ||
		record.BotID != credential["slackbot_id"] || record.Channel != allowed || record.Status != "dry_run" || !record.DryRun || record.CreatedAt.IsZero() {
		t.Fatalf("unexpected persisted delivery: %s", output)
	}
	expectForbidden := func(channel string) {
		t.Helper()
		output := post(channel, "-o", "/dev/null", "-w", "%{http_code}")
		if strings.TrimSpace(string(output)) != "403" {
			t.Fatalf("expected channel %s to be forbidden, got %q", channel, output)
		}
	}
	expectForbidden(denied)
	request(t, c, http.MethodPut, profilePath, profileInput(denied), nil, http.StatusOK)
	expectForbidden(allowed)
	expectForbidden(denied)
	// Restoring the channel does not restore the original posting authority.
	request(t, c, http.MethodPut, profilePath, profileInput(allowed), nil, http.StatusOK)
	expectForbidden(allowed)
	if output := probe("-o", "/dev/null", "-w", "%{http_code}", "http://unix/slack/deliveries/"+result.ID); strings.TrimSpace(string(output)) != "403" {
		t.Fatalf("stale delivery history returned %q", output)
	}
}
