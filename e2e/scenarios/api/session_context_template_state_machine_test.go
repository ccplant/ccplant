//go:build e2e

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionContextTemplateStateMachine(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify a Kubernetes Session Manager pool")
	}
	c := client(t)
	// Portable snapshot packing and upload can exceed the suite-wide 20 second
	// request timeout on a cold persistent workspace.
	c.HTTP.Timeout = 3 * time.Minute
	marker := "sm13-" + apitest.UniqueName()
	agentType := envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp")
	start := func(workspaceID string) string {
		body := map[string]any{
			"scope": "user", "tags": map[string]string{"e2e_run": marker},
			"params": map[string]any{"pool": pool, "agent_type": agentType, "session_ttl": "15m", "docker": map[string]any{"enabled": false}},
		}
		if workspaceID != "" {
			body["workspace_id"] = workspaceID
		}
		var created struct {
			SessionID string `json:"session_id"`
		}
		request(t, c, http.MethodPost, "/start", body, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
		if created.SessionID == "" {
			t.Fatal("start response did not contain session_id")
		}
		return created.SessionID
	}
	deleteSession := func(id string) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		_ = c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(id), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound, http.StatusGone)
	}
	sendPrompt := func(sessionID, prompt string) {
		messageDeadline := time.Now().Add(2 * time.Minute)
		var lastMessageErr error
		for time.Now().Before(messageDeadline) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			var rpcResponse struct {
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			lastMessageErr = c.Do(ctx, http.MethodPost, "/"+url.PathEscape(sessionID)+"/rpc", map[string]any{
				"jsonrpc": "2.0", "id": time.Now().UnixNano(), "method": "session/prompt",
				"params": map[string]any{
					"sessionId": sessionID,
					"prompt":    []map[string]string{{"type": "text", "text": prompt}},
				},
			}, &rpcResponse, http.StatusOK, http.StatusAccepted)
			cancel()
			if lastMessageErr == nil && rpcResponse.Error == nil {
				return
			}
			if lastMessageErr == nil {
				lastMessageErr = fmt.Errorf("ACP prompt rejected: %s", rpcResponse.Error.Message)
			}
			time.Sleep(2 * time.Second)
		}
		t.Fatalf("send prompt after runtime route became ready: %v", lastMessageErr)
	}

	sourceID := start("")
	t.Cleanup(func() { deleteSession(sourceID) })
	waitForSessionStatus(t, c, marker, sourceID, 4*time.Minute, "active", "running")
	sendPrompt(sourceID, "Reply with exactly this token and nothing else: "+marker)
	waitForConversationMarker(t, c, sourceID, marker, 4*time.Minute)
	// Message history can expose the final ACP chunk just before the provisioner
	// clears its busy flag. Let that state settle before asking for a checkpoint.
	time.Sleep(15 * time.Second)
	waitForSessionStatus(t, c, marker, sourceID, 2*time.Minute, "active")

	var workspace struct {
		ID         string `json:"id"`
		Status     string `json:"status"`
		SnapshotID string `json:"snapshot_id"`
		Message    string `json:"message"`
	}
	for attempt := 1; attempt <= 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := c.Do(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sourceID)+"/templateize", map[string]any{"name": marker, "wait_for_idle": true}, &workspace, http.StatusCreated, http.StatusServiceUnavailable)
		cancel()
		if err != nil {
			t.Fatalf("templateize attempt %d: %v", attempt, err)
		}
		if workspace.Status == "ready" {
			break
		}
		t.Logf("templateize attempt %d returned %q; retrying", attempt, workspace.Message)
		time.Sleep(15 * time.Second)
	}
	if workspace.ID == "" || workspace.SnapshotID == "" || workspace.Status != "ready" {
		t.Fatalf("template final state = %+v, want ready with snapshot", workspace)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/session-context-templates/"+url.PathEscape(workspace.ID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete template: %v", err)
		}
	})
	request(t, c, http.MethodGet, "/session-context-templates/"+url.PathEscape(workspace.ID), nil, &workspace, http.StatusOK)
	if workspace.Status != "ready" {
		t.Fatalf("persisted template status=%q", workspace.Status)
	}
	request(t, c, http.MethodGet, "/"+url.PathEscape(sourceID)+"/status", nil, nil, http.StatusGone)

	restoredID := start(workspace.ID)
	t.Cleanup(func() { deleteSession(restoredID) })
	waitForSessionStatus(t, c, marker, restoredID, 4*time.Minute, "active", "running")
	// A restored ACP resumes its private conversation state; the new public
	// session does not replay the source session's API message log. Ask a
	// follow-up that can only succeed when the prior turn was restored.
	sendPrompt(restoredID, "Reply with exactly the token I asked you to repeat in our previous turn. Do not add any other text.")
	waitForConversationMarker(t, c, restoredID, marker, 4*time.Minute)
	t.Logf("ready template %s restored snapshot into session %s after source %s became templated", workspace.ID, restoredID, sourceID)
}
