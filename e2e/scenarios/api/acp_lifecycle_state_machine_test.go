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

func TestACPLifecycleStateMachine(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real ACP session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated preview pool")
	}
	c := client(t)
	marker := "sm21-" + apitest.UniqueName()
	prompt := "Use your plan tool first and publish exactly two plan entries. " +
		"Then use the shell tool to run `printf '%s' " + marker + "`. " +
		"Complete both plan entries and reply with exactly " + marker + "."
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
			t.Errorf("delete ACP lifecycle session: %v", err)
		}
	})

	body := waitForACPLifecycleEvidence(t, c, created.SessionID, 6*time.Minute)
	assertACPLifecycleTranscript(t, body)
}

func waitForACPLifecycleEvidence(t *testing.T, c *apitest.Client, sessionID string, timeout time.Duration) []byte {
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
			lastErr = validateACPLifecycleTranscript(body)
			if lastErr == nil {
				return append([]byte(nil), body...)
			}
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("ACP lifecycle evidence did not become complete: %v", lastErr)
	return nil
}

func assertACPLifecycleTranscript(t *testing.T, body []byte) {
	t.Helper()
	if err := validateACPLifecycleTranscript(body); err != nil {
		t.Fatal(err)
	}
}

func validateACPLifecycleTranscript(body []byte) error {
	var response struct {
		Messages []struct {
			Method string `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Update    struct {
					Kind       string          `json:"sessionUpdate"`
					ToolCallID string          `json:"toolCallId"`
					Title      string          `json:"title"`
					Status     string          `json:"status"`
					RawInput   json.RawMessage `json:"rawInput"`
					Entries    []struct {
						Content string `json:"content"`
						Status  string `json:"status"`
					} `json:"entries"`
				} `json:"update"`
			} `json:"params"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return fmt.Errorf("decode ACP transcript: %w", err)
	}
	toolStates := map[string]string{}
	planStates := map[string]string{}
	owner := ""
	toolCalls, planSnapshots := 0, 0
	for _, message := range response.Messages {
		if message.Method != "session/update" {
			continue
		}
		if owner == "" {
			owner = message.Params.SessionID
		} else if message.Params.SessionID != owner {
			return fmt.Errorf("mixed ACP session ownership: got %q, want %q", message.Params.SessionID, owner)
		}
		update := message.Params.Update
		switch update.Kind {
		case "tool_call":
			if update.ToolCallID == "" {
				return fmt.Errorf("tool_call has empty toolCallId")
			}
			if _, duplicate := toolStates[update.ToolCallID]; duplicate {
				return fmt.Errorf("duplicate tool_call owner %q", update.ToolCallID)
			}
			toolStates[update.ToolCallID] = "running"
			toolCalls++
			// codex-acp represents update_plan as a tool call rather than a
			// native ACP plan notification. Normalize both adapter shapes.
			if entries := e2ePlanEntriesFromTool(update.Title, update.RawInput); len(entries) > 0 {
				planSnapshots++
				if err := applyE2EPlanSnapshot(planStates, entries); err != nil {
					return err
				}
			}
		case "tool_call_update":
			previous, exists := toolStates[update.ToolCallID]
			if !exists {
				return fmt.Errorf("tool update for unowned id %q", update.ToolCallID)
			}
			next := e2eToolStatus(update.Status)
			if isE2ETerminalTool(previous) && next != "" && next != previous {
				return fmt.Errorf("tool %q revived from %s to %s", update.ToolCallID, previous, next)
			}
			if next != "" {
				toolStates[update.ToolCallID] = next
			}
		case "plan":
			planSnapshots++
			entries := make([]e2ePlanEntry, len(update.Entries))
			for index, entry := range update.Entries {
				entries[index] = e2ePlanEntry{Content: entry.Content, Status: entry.Status}
			}
			if err := applyE2EPlanSnapshot(planStates, entries); err != nil {
				return err
			}
		}
	}
	if owner == "" || toolCalls == 0 || planSnapshots == 0 {
		return fmt.Errorf("incomplete ACP lifecycle evidence: owner=%t toolCalls=%d planSnapshots=%d", owner != "", toolCalls, planSnapshots)
	}
	terminalTools := 0
	for _, status := range toolStates {
		if isE2ETerminalTool(status) {
			terminalTools++
		}
	}
	if terminalTools == 0 {
		return fmt.Errorf("no tool call reached a terminal state")
	}
	if len(planStates) < 2 {
		return fmt.Errorf("only %d plan entries observed, want at least 2", len(planStates))
	}
	for key, status := range planStates {
		if status != "completed" && status != "cancelled" {
			return fmt.Errorf("plan entry %q is not terminal: %s", key, status)
		}
	}
	return nil
}

type e2ePlanEntry struct {
	Content string
	Status  string
}

func e2ePlanEntriesFromTool(title string, raw json.RawMessage) []e2ePlanEntry {
	if !strings.Contains(strings.ToLower(title), "plan") || len(raw) == 0 {
		return nil
	}
	var input struct {
		Plan []struct {
			Step   string `json:"step"`
			Status string `json:"status"`
		} `json:"plan"`
	}
	if json.Unmarshal(raw, &input) != nil || len(input.Plan) == 0 {
		return nil
	}
	entries := make([]e2ePlanEntry, len(input.Plan))
	for index, entry := range input.Plan {
		entries[index] = e2ePlanEntry{Content: entry.Step, Status: entry.Status}
	}
	return entries
}

func applyE2EPlanSnapshot(states map[string]string, entries []e2ePlanEntry) error {
	for index, entry := range entries {
		key := fmt.Sprintf("%d\x00%s", index, entry.Content)
		if previous, exists := states[key]; exists && !e2ePlanTransition(previous, entry.Status) {
			return fmt.Errorf("plan entry %q regressed from %s to %s", entry.Content, previous, entry.Status)
		}
		states[key] = entry.Status
	}
	return nil
}

func e2eToolStatus(status string) string {
	switch status {
	case "pending", "running", "in_progress":
		return "running"
	case "completed", "success":
		return "success"
	case "failed", "error":
		return "error"
	case "cancelled", "canceled":
		return "cancelled"
	default:
		return ""
	}
}

func isE2ETerminalTool(status string) bool {
	return status == "success" || status == "error" || status == "cancelled"
}

func e2ePlanTransition(previous, next string) bool {
	if previous == next {
		return true
	}
	return previous == "pending" && (next == "in_progress" || next == "cancelled") ||
		previous == "in_progress" && (next == "completed" || next == "cancelled")
}
