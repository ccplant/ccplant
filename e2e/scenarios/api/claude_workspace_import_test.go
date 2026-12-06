//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestClaudeWorkspaceImportInfersSessionIDFromFilename(t *testing.T) {
	c := client(t)
	claudeSessionID := apitest.UniqueName()
	var workspace struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := c.DoMultipartFile(ctx, "/workspaces/imports/claude", map[string]string{
		"scope": "user",
	}, "transcript", claudeSessionID+".jsonl", strings.NewReader("{\"type\":\"summary\"}\n"), &workspace, http.StatusCreated)
	cancel()
	if err != nil {
		t.Fatalf("import Claude workspace without explicit session ID: %v", err)
	}
	if workspace.ID == "" || workspace.Name != "Claude session "+claudeSessionID {
		t.Fatalf("session ID was not inferred from filename: id=%q name=%q", workspace.ID, workspace.Name)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/workspaces/"+url.PathEscape(workspace.ID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete imported workspace: %v", err)
		}
	})
}

func TestClaudeWorkspaceImportResume(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the Claude import scenario")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	transcriptPath := strings.TrimSpace(os.Getenv("E2E_PARAM_CLAUDE_TRANSCRIPT_PATH"))
	marker := strings.TrimSpace(os.Getenv("E2E_PARAM_CLAUDE_RESUME_MARKER"))
	if pool == "" || transcriptPath == "" || marker == "" {
		t.Fatal("E2E_PARAM_POOL, E2E_PARAM_CLAUDE_TRANSCRIPT_PATH and E2E_PARAM_CLAUDE_RESUME_MARKER are required")
	}
	transcript, err := os.Open(transcriptPath)
	if err != nil {
		t.Fatalf("open local Claude transcript: %v", err)
	}
	defer func() { _ = transcript.Close() }()

	c := client(t)
	var workspace struct {
		ID        string `json:"id"`
		AgentType string `json:"agent_type"`
		Status    string `json:"status"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = c.DoMultipartFile(ctx, "/workspaces/imports/claude", map[string]string{
		"scope": "user", "name": "E2E imported Claude conversation",
	}, "transcript", filepath.Base(transcriptPath), transcript, &workspace, http.StatusCreated)
	cancel()
	if err != nil {
		t.Fatalf("import Claude workspace: %v", err)
	}
	if workspace.ID == "" || workspace.AgentType != "claude-acp" || workspace.Status != "ready" {
		t.Fatalf("unexpected imported workspace metadata: id=%q agent=%q status=%q", workspace.ID, workspace.AgentType, workspace.Status)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/workspaces/"+url.PathEscape(workspace.ID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete imported workspace: %v", err)
		}
	})

	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	start := map[string]any{
		"scope": "user", "workspace_id": workspace.ID,
		"tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": "claude-acp", "session_ttl": "15m",
			"docker":  map[string]any{"enabled": false},
			"message": "Resume the imported conversation and reply with only the exact marker I asked you to remember earlier.",
		},
	}
	if profileID := strings.TrimSpace(os.Getenv("E2E_PARAM_SESSION_PROFILE_ID")); profileID != "" {
		start["session_profile_id"] = profileID
	}
	if connectionID := strings.TrimSpace(os.Getenv("E2E_PARAM_CONNECTION_ID")); connectionID != "" {
		start["params"].(map[string]any)["connection_id"] = connectionID
	}
	request(t, c, http.MethodPost, "/start", start, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete imported Claude session: %v", err)
		}
	})
	waitForConversationMarker(t, c, created.SessionID, marker, 5*time.Minute)
}
