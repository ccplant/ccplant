//go:build e2e

package api_test

import (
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

func TestACPCompactionIsNotUserMessage(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real ACP session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated preview pool")
	}

	c := client(t)
	marker := "acp-compaction-" + apitest.UniqueName()
	initialPrompt := "Reply with exactly this token and nothing else: " + marker
	params := map[string]any{
		"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"),
		"session_ttl": "10m", "message": initialPrompt, "docker": map[string]any{"enabled": false},
	}
	if managerID := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID")); managerID != "" {
		params["manager_id"] = managerID
	}
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "tags": map[string]string{"e2e_run": marker}, "params": params,
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound, http.StatusGone); err != nil {
			t.Errorf("delete ACP compaction session: %v", err)
		}
	})

	waitForConversationMarker(t, c, created.SessionID, marker, 4*time.Minute)
	sendACPTextPrompt(t, c, created.SessionID, 2, "/compact")
	beforeResume := waitForNativeCompaction(t, c, created.SessionID, 3*time.Minute)
	assertCompactionIsNotConversationContent(t, beforeResume, initialPrompt, "/compact")

	if err := suspendWhenIdle(c, sessionPath, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	err := c.Do(ctx, http.MethodPost, sessionPath+"/resume", nil, nil, http.StatusOK, http.StatusAccepted)
	cancel()
	if err != nil {
		t.Fatalf("resume session: %v", err)
	}
	afterResume := waitForNativeCompaction(t, c, created.SessionID, 3*time.Minute)
	assertCompactionIsNotConversationContent(t, afterResume, initialPrompt, "/compact")
}

func sendACPTextPrompt(t *testing.T, c *apitest.Client, sessionID string, requestID int, text string) {
	t.Helper()
	body := map[string]any{
		"jsonrpc": "2.0", "id": requestID, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []map[string]string{{"type": "text", "text": text}},
		},
	}
	request(t, c, http.MethodPost, "/"+url.PathEscape(sessionID)+"/rpc", body, nil, http.StatusOK, http.StatusAccepted)
}

func waitForNativeCompaction(t *testing.T, c *apitest.Client, sessionID string, timeout time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/messages"
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		var body json.RawMessage
		err := c.Do(ctx, http.MethodGet, path, nil, &body, http.StatusOK)
		cancel()
		if err == nil {
			if strings.Contains(string(body), `"sessionUpdate":"compaction_update"`) {
				return append([]byte(nil), body...)
			}
			lastErr = fmt.Errorf("native compaction_update not present")
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("native ACP compaction evidence did not appear: %v", lastErr)
	return nil
}

func assertCompactionIsNotConversationContent(t *testing.T, body []byte, allowedUserTexts ...string) {
	t.Helper()
	allowed := make(map[string]struct{}, len(allowedUserTexts))
	for _, text := range allowedUserTexts {
		allowed[text] = struct{}{}
	}
	var response struct {
		Messages []struct {
			Method string `json:"method"`
			Params struct {
				Update struct {
					Kind    string `json:"sessionUpdate"`
					Title   string `json:"title"`
					Content struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			} `json:"params"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode ACP compaction transcript: %v", err)
	}
	foundCompaction := false
	for _, message := range response.Messages {
		if message.Method != "session/update" {
			continue
		}
		update := message.Params.Update
		switch update.Kind {
		case "compaction_update":
			foundCompaction = true
		case "user_message_chunk":
			if _, ok := allowed[update.Content.Text]; !ok {
				t.Fatalf("compaction appeared as user conversation content: %q", update.Content.Text)
			}
		case "tool_call", "tool_call_update":
			if strings.EqualFold(strings.TrimSpace(update.Title), "Compact conversation") {
				t.Fatalf("compaction used the synthetic conversation fallback: kind=%s", update.Kind)
			}
		}
	}
	if !foundCompaction {
		t.Fatal("native compaction_update was not decoded from the transcript")
	}
}
