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

func TestSessionContextTemplateStateMachine(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify a Kubernetes Session Manager pool")
	}
	c := client(t)
	marker := "sm13-" + apitest.UniqueName()
	agentType := envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp")
	start := func(workspaceID string) string {
		body := map[string]any{
			"scope": "user", "tags": map[string]string{"e2e_run": marker},
			"params": map[string]any{"pool": pool, "agent_type": agentType, "session_ttl": "15m", "docker": map[string]any{"enabled": false}},
		}
		if workspaceID == "" {
			body["params"].(map[string]any)["message"] = "Reply with exactly this token and nothing else: " + marker
		} else {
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

	sourceID := start("")
	t.Cleanup(func() { deleteSession(sourceID) })
	waitForContextTemplateReply(t, c, sourceID, marker, 4*time.Minute)
	waitForSessionStatus(t, c, marker, sourceID, 2*time.Minute, "active")

	var workspace struct {
		ID         string `json:"id"`
		Status     string `json:"status"`
		SnapshotID string `json:"snapshot_id"`
	}
	request(t, c, http.MethodPost, "/sessions/"+url.PathEscape(sourceID)+"/templateize", map[string]any{"name": marker, "wait_for_idle": true}, &workspace, http.StatusCreated)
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
	waitForContextTemplateReply(t, c, restoredID, marker, 4*time.Minute)
	t.Logf("ready template %s restored snapshot into session %s after source %s became templated", workspace.ID, restoredID, sourceID)
}

func waitForContextTemplateReply(t *testing.T, c *apitest.Client, sessionID, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/messages"
	last, stable := "", 0
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		var body json.RawMessage
		err := c.Do(ctx, http.MethodGet, path, nil, &body, http.StatusOK)
		cancel()
		current := string(body)
		if err == nil && strings.Contains(current, marker) {
			if current == last {
				stable++
			} else {
				last, stable = current, 1
			}
			// ACP history is chunked. Require an unchanged marker-bearing history
			// across several polls so checkpointing cannot race the final chunks.
			if stable >= 5 {
				return
			}
		} else {
			last, stable = "", 0
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("ACP reply did not contain marker %q before timeout", marker)
}
