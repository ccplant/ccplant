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

// TestHerdrChildCompletionNotification proves that a child which reaches done
// without hc send still causes a follow-up ACP turn in its parent session.
func TestHerdrChildCompletionNotification(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the resource-consuming Herdr completion scenario")
	}

	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated preview pool")
	}
	marker := "hcchild-" + apitest.UniqueName()
	completion := "HERDR_CHILD_COMPLETION_" + strings.ToUpper(strings.ReplaceAll(marker, "-", "_"))
	childCommand := fmt.Sprintf("hc run --bg --name %s sh -c 'printf \"\\033]7501;state=working:app=e2e\\033\\\\\"; "+
		"sleep 2; printf \"\\033]7501;state=done:app=e2e\\033\\\\\"; sleep 120'", marker)
	prompt := "Use the shell to run exactly `" + childCommand + "`. " +
		"Do not use hc send, hc wait, or hc read. After launching it, end this turn. " +
		"Only after an automatic <hc ...> Child task completed follow-up arrives, reply with exactly " + completion + "."

	c := client(t)
	params := map[string]any{
		"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"),
		"session_ttl": "10m", "message": prompt, "docker": map[string]any{"enabled": false},
	}
	if managerID := os.Getenv("E2E_PARAM_MANAGER_ID"); managerID != "" {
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
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound, http.StatusGone); err != nil {
			t.Errorf("delete Herdr completion test session: %v", err)
		}
	})

	waitForHerdrCompletionReply(t, c, created.SessionID, completion, 10*time.Minute)
}

func waitForHerdrCompletionReply(t *testing.T, c *apitest.Client, sessionID, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/messages"
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		var raw json.RawMessage
		err := c.Do(ctx, http.MethodGet, path, nil, &raw, http.StatusOK)
		cancel()
		if err == nil {
			var messages any
			if err := json.Unmarshal(raw, &messages); err != nil {
				lastErr = err
			} else if assistantMarkerPresent(messages, marker) {
				return
			} else {
				lastErr = fmt.Errorf("assistant completion marker is not present yet")
			}
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("Herdr child completion did not trigger the parent reply: %v", lastErr)
}
