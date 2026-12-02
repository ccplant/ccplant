//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionSourceClone(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify a Kubernetes Session Manager pool")
	}
	c := client(t)
	c.HTTP.Timeout = 3 * time.Minute
	marker := "source-clone-" + apitest.UniqueName()
	agentType := envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp")

	deleteSession := func(id string) {
		if id == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		_ = c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(id), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound, http.StatusGone)
	}
	startBody := func() map[string]any {
		return map[string]any{
			"scope": "user",
			"tags":  map[string]string{"e2e_run": marker},
			"params": map[string]any{
				"pool": pool, "agent_type": agentType, "session_ttl": "15m",
				"docker": map[string]any{"enabled": false},
			},
		}
	}

	sourceBody := startBody()
	sourceBody["params"].(map[string]any)["message"] = "Reply with exactly this token and nothing else: " + marker
	var source struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", sourceBody, &source, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if source.SessionID == "" {
		t.Fatal("source start response did not contain session_id")
	}
	t.Cleanup(func() { deleteSession(source.SessionID) })
	waitForConversationMarker(t, c, source.SessionID, marker, 4*time.Minute)
	time.Sleep(15 * time.Second)
	waitForSessionStatus(t, c, marker, source.SessionID, 2*time.Minute, "active")

	cloneBody := startBody()
	cloneBody["src_session_id"] = source.SessionID
	var clone struct {
		SessionID   string `json:"session_id"`
		WorkspaceID string `json:"workspace_id"`
	}
	request(t, c, http.MethodPost, "/start", cloneBody, &clone, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if clone.SessionID == "" || clone.WorkspaceID == "" {
		t.Fatalf("clone start response = %+v, want session_id and workspace_id", clone)
	}
	t.Cleanup(func() { deleteSession(clone.SessionID) })
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/workspaces/"+url.PathEscape(clone.WorkspaceID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete clone workspace: %v", err)
		}
	})

	waitForConversationMarker(t, c, clone.SessionID, marker, 4*time.Minute)
	waitForSessionStatus(t, c, marker, source.SessionID, 2*time.Minute, "active")
	waitForConversationMarker(t, c, source.SessionID, marker, time.Minute)
	t.Logf("session %s restored source %s through workspace %s while the source remained active", clone.SessionID, source.SessionID, clone.WorkspaceID)
}
