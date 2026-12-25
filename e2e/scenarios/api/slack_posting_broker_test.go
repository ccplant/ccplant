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
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a Kubernetes session")
	}
	pool, namespace := os.Getenv("E2E_PARAM_POOL"), os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if pool == "" || namespace == "" {
		t.Fatal("pool and manager_namespace are required")
	}

	c := client(t)
	tag := apitest.UniqueName()
	var bot struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/slackbots", map[string]any{
		"name": tag, "scope": "user", "status": "active", "bot_token": "xoxb-e2e-dry-run-only", "allowed_channel_names": []string{tag},
	}, &bot, http.StatusCreated)
	cleanupAuthorizationResource(t, c, "/slackbots/"+url.PathEscape(bot.ID))

	const allowed, denied = "C0123456789", "C0987654321"
	profileInput := func(channel string) map[string]any {
		return map[string]any{
			"name": tag, "scope": "user",
			"config": map[string]any{
				"slack_posting": map[string]any{"slackbot_id": bot.ID, "allowed_channel_ids": []string{channel}},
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
	// The scenario requires a dedicated namespace with a single runner.
	// The delivery record below verifies that the selected Pod owns this session.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-l", "agentapi.proxy/session-id",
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
		record.BotID != bot.ID || record.Channel != allowed || record.Status != "dry_run" || !record.DryRun || record.CreatedAt.IsZero() {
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
}
