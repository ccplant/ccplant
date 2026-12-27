//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestSlackWorkerAuthorizationBoundary verifies the public side of the Slack
// worker boundary without requiring a real Slack delivery. User credentials
// cannot call either internal worker role. The challenge contains no member
// claim; only the restricted Slack worker may bind the workspace/member from
// authenticated DM evidence, and unlinking revokes home-channel resolution.
func TestSlackWorkerAuthorizationBoundary(t *testing.T) {
	c := client(t)
	workerToken := os.Getenv("E2E_SLACK_WORKER_TOKEN")
	if workerToken == "" {
		t.Fatal("E2E_SLACK_WORKER_TOKEN is required")
	}
	t.Run("schedule worker isolation", func(t *testing.T) {
		for _, path := range []string{"/internal/worker/schedules/claim-due", "/internal/worker/schedules/nonexistent/finalize"} {
			request(t, c, http.MethodPost, path, nil, nil, http.StatusUnauthorized)
			requestSlackWorker(t, c, workerToken, http.MethodPost, path, nil, nil, http.StatusUnauthorized)
		}
	})
	t.Run("worker lease isolation", func(t *testing.T) { checkWorkerLeases(t, c, workerToken) })
	t.Run("delivery worker isolation", func(t *testing.T) { checkDeliveryWorker(t, c, workerToken) })
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}

	request(t, c, http.MethodGet, "/internal/worker/sessions", nil, nil, http.StatusUnauthorized)
	request(t, c, http.MethodGet, "/internal/slack-worker/sessions", nil, nil, http.StatusUnauthorized)
	workspaceID := os.Getenv("E2E_PARAM_SLACK_WORKSPACE_ID")
	if workspaceID == "" {
		workspaceID = "T-E2E"
	}
	registration := map[string]string{"workspace_id": workspaceID}
	request(t, c, http.MethodPost, "/internal/slack-worker/managed-workspace", registration, nil, http.StatusUnauthorized)
	requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/managed-workspace", registration, nil, http.StatusNoContent)
	requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/managed-workspace", registration, nil, http.StatusNoContent)

	otherWorkspace := "T-FOREIGN"
	if otherWorkspace == workspaceID {
		otherWorkspace = "T-SECOND"
	}
	t.Run("managed workspace immutable", func(t *testing.T) {
		requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/managed-workspace", map[string]string{"workspace_id": otherWorkspace}, nil, http.StatusConflict)
		requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/managed-workspace", registration, nil, http.StatusNoContent)
	})
	settingsPath := "/settings/" + url.PathEscape(user.PrincipalID)
	var before map[string]any
	request(t, c, http.MethodGet, settingsPath, nil, &before, http.StatusOK)
	if before["slack_identity"] != nil {
		// The preview deploy reuses one deterministic QA principal. A previous
		// interrupted or failed run may therefore leave the identity behind.
		request(t, c, http.MethodDelete, settingsPath+"/slack-identity", nil, nil, http.StatusNoContent)
	}
	defer request(t, c, http.MethodDelete, settingsPath+"/slack-identity", nil, nil, http.StatusNoContent)

	request(t, c, http.MethodPut, settingsPath, map[string]any{"slack_identity": map[string]string{
		"connection_id": "managed", "workspace_id": "T-E2E", "member_id": "U-E2E",
	}}, nil, http.StatusBadRequest)

	var challenge struct {
		Code        string `json:"code"`
		WorkspaceID string `json:"workspace_id"`
	}
	request(t, c, http.MethodPost, settingsPath+"/slack-identity/challenge", map[string]any{}, &challenge, http.StatusAccepted)
	if challenge.Code == "" || challenge.WorkspaceID == "" {
		t.Fatal("challenge must return a code and managed workspace")
	}
	if challenge.WorkspaceID != workspaceID {
		t.Fatalf("challenge workspace %q does not match worker registration %q", challenge.WorkspaceID, workspaceID)
	}
	memberID := fmt.Sprintf("UE2E%d", time.Now().UnixNano())
	completion := map[string]string{
		"workspace_id": challenge.WorkspaceID,
		"member_id":    memberID,
		"channel_type": "im",
		"event_id":     fmt.Sprintf("EvE2E%d", time.Now().UnixNano()),
		"code":         challenge.Code,
	}
	request(t, c, http.MethodPost, "/internal/slack-worker/slack-identities/complete", completion, nil, http.StatusUnauthorized)
	t.Run("managed workspace challenge isolation", func(t *testing.T) {
		completion["workspace_id"] = otherWorkspace
		defer func() { completion["workspace_id"] = workspaceID }()
		requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/slack-identities/complete", completion, nil, http.StatusConflict)
	})
	requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/slack-identities/complete", completion, nil, http.StatusNoContent)
	requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/slack-identities/complete", completion, nil, http.StatusConflict)

	var after map[string]any
	request(t, c, http.MethodGet, settingsPath, nil, &after, http.StatusOK)
	identity, ok := after["slack_identity"].(map[string]any)
	if !ok || identity["member_id"] != memberID || identity["workspace_id"] != challenge.WorkspaceID || identity["assurance"] != "dm_verified" {
		t.Fatal("Slack DM evidence was not projected as the verified identity")
	}
	if enabled, _ := after["slack_home_channel_enabled"].(bool); !enabled {
		t.Fatal("verified Slack DM identity did not automatically enable personal session control")
	}
	encoded := strings.ToLower(string(mustJSON(t, after)))
	for _, forbidden := range []string{"attempts_remaining", "\"hash\"", "\"salt\""} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("settings response exposed challenge field %q", forbidden)
		}
	}

	resolvePath := "/internal/slack-worker/slack-home/resolve?workspace_id=" + url.QueryEscape(challenge.WorkspaceID) + "&member_id=" + url.QueryEscape(memberID)
	var resolved struct {
		Owner string `json:"owner"`
	}
	requestSlackWorker(t, c, workerToken, http.MethodGet, resolvePath, nil, &resolved, http.StatusOK)
	requestSlackWorker(t, c, workerToken, http.MethodGet, strings.Replace(resolvePath, url.QueryEscape(workspaceID), otherWorkspace, 1), nil, nil, http.StatusForbidden)
	if resolved.Owner != user.PrincipalID {
		t.Fatal("home-channel principal resolved to a different CCPlant user")
	}

	// The deploy workflow owns the restricted worker credential. Once the
	// separately installed PR Session Manager exposes its deterministic pool,
	// reuse that credential to run the reply-delivery scenario in the same job.
	if pool := availablePreviewPool(t, c); pool != "" {
		t.Run("default-credential-reply-delivery", func(t *testing.T) {
			testDefaultCredentialSlackDelivery(t, c, workerToken, pool, workspaceID, user.PrincipalID, memberID)
		})
	}
	request(t, c, http.MethodDelete, settingsPath+"/slack-identity", nil, nil, http.StatusNoContent)
	requestSlackWorker(t, c, workerToken, http.MethodGet, resolvePath, nil, nil, http.StatusForbidden)
}

func testDefaultCredentialSlackDelivery(t *testing.T, c *apitest.Client, workerToken, pool, workspaceID, principal, memberID string) {
	t.Helper()
	tag := apitest.UniqueName()
	channel := "C-" + tag
	var bot struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	request(t, c, http.MethodPost, "/slackbots", map[string]any{
		"name": tag, "scope": "user", "status": "active",
		"allowed_event_types": []string{"message"}, "allowed_user_ids": []string{memberID}, "allowed_channel_names": []string{channel},
	}, &bot, http.StatusCreated, http.StatusConflict)
	if bot.ID == "" && strings.Contains(bot.Message, "slackbot routing overlaps") {
		// A pre-existing catch-all bot owns this credential group. Never edit
		// it or bypass routing admission. Use the verified DM assignment instead.
		t.Log("routing overlap: exercising the default credential via Slack Home")
		bot.ID = "slack-home:" + principal
		channel = "D-" + tag
	} else if bot.ID == "" {
		t.Fatal("default-credential SlackBot has no ID")
	} else {
		botPath := "/slackbots/" + url.PathEscape(bot.ID)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := c.Do(ctx, http.MethodDelete, botPath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("delete default-credential SlackBot: %v", err)
			}
		})
	}

	var started searchSession
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": "pi", "docker": map[string]any{"enabled": false}},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("default-credential delivery session has no ID")
	}
	sessionPath := "/sessions/" + url.PathEscape(started.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete default-credential delivery session: %v", err)
		}
	})

	waitForSessionStatus(t, c, tag, started.SessionID, 80*time.Second, "active", "running")
	query := "slackbot_id=" + url.QueryEscape(bot.ID) + "&workspace_id=" + url.QueryEscape(workspaceID) + "&member_id=" + url.QueryEscape(memberID)
	deadline := time.Now().Add(45 * time.Second)
	for {
		var attachable []struct {
			ID string `json:"id"`
		}
		requestSlackWorker(t, c, workerToken, http.MethodGet, "/internal/slack-worker/attachable-sessions?"+query, nil, &attachable, http.StatusOK)
		found := false
		for _, session := range attachable {
			found = found || session.ID == started.SessionID
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("new session did not become attachable")
		}
		time.Sleep(250 * time.Millisecond)
	}

	assignment := map[string]string{
		"slackbot_id": bot.ID, "channel": channel, "thread_ts": fmt.Sprintf("%d.000001", time.Now().Unix()),
		"workspace_id": workspaceID, "member_id": memberID,
	}
	attachPath := "/internal/slack-worker/sessions/" + url.PathEscape(started.SessionID) + "/attach"
	requestSlackWorker(t, c, workerToken, http.MethodPost, attachPath, assignment, nil, http.StatusOK)
	assertDefaultCredentialDeliverySelected(t, c, workerToken, started.SessionID, assignment, tag)
}

func availablePreviewPool(t *testing.T, c *apitest.Client) string {
	t.Helper()
	parsed, err := url.Parse(c.BaseURL)
	if err != nil {
		return ""
	}
	const prefix = "ccplant-api-pr-"
	host := parsed.Hostname()
	if !strings.HasPrefix(host, prefix) {
		return ""
	}
	prNumber := strings.TrimPrefix(strings.SplitN(host, ".", 2)[0], prefix)
	if prNumber == "" {
		return ""
	}
	pool := "preview-pr-" + prNumber
	var response struct {
		Pools []struct {
			Name string `json:"name"`
		} `json:"session_pools"`
	}
	request(t, c, http.MethodGet, "/available-session-pools", nil, &response, http.StatusOK)
	for _, candidate := range response.Pools {
		if candidate.Name == pool || candidate.Name == "ccplant-pr-"+prNumber {
			return candidate.Name
		}
	}
	return ""
}

func requestSlackWorker(t *testing.T, c *apitest.Client, token, method, path string, input, output any, want int) {
	t.Helper()
	var body bytes.Buffer
	if input != nil {
		if err := json.NewEncoder(&body).Encode(input); err != nil {
			t.Fatal("encode Slack worker request")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, &body)
	if err != nil {
		t.Fatal("create Slack worker request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal("Slack worker request failed")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != want {
		t.Fatalf("Slack worker request returned HTTP %d; expected %d", res.StatusCode, want)
	}
	if output != nil {
		if err := json.NewDecoder(res.Body).Decode(output); err != nil {
			t.Fatal("invalid Slack worker JSON response")
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal response fragment: %v", err)
	}
	return encoded
}
