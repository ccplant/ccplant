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
	t.Run("codex-plan-adapter-validation-is-atomic", testE2EPlanAdapterValidationIsAtomic)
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
	toolFingerprints := map[string]string{}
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
		fingerprintUpdate := update
		if status := e2eToolStatus(fingerprintUpdate.Status); status != "" {
			fingerprintUpdate.Status = status
		}
		if len(fingerprintUpdate.RawInput) > 0 && json.Valid(fingerprintUpdate.RawInput) {
			var input any
			if err := json.Unmarshal(fingerprintUpdate.RawInput, &input); err == nil {
				if canonical, err := json.Marshal(input); err == nil {
					fingerprintUpdate.RawInput = canonical
				}
			}
		}
		fingerprintBytes, _ := json.Marshal(fingerprintUpdate)
		fingerprint := string(fingerprintBytes)
		switch update.Kind {
		case "tool_call":
			if update.ToolCallID == "" {
				return fmt.Errorf("tool_call has empty toolCallId")
			}
			if _, duplicate := toolStates[update.ToolCallID]; duplicate {
				return fmt.Errorf("duplicate tool_call owner %q", update.ToolCallID)
			}
			toolStates[update.ToolCallID] = "running"
			toolFingerprints[update.ToolCallID] = fingerprint
			toolCalls++
			// codex-acp represents update_plan as a tool call rather than a
			// native ACP plan notification. Normalize both adapter shapes.
			entries, err := e2ePlanEntriesFromTool(update.Title, update.RawInput)
			if err != nil {
				return err
			}
			if len(entries) > 0 {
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
			if toolFingerprints[update.ToolCallID] == fingerprint {
				return fmt.Errorf("duplicate tool update for id %q", update.ToolCallID)
			}
			next := e2eToolStatus(update.Status)
			if isE2ETerminalTool(previous) && next != "" && next != previous {
				return fmt.Errorf("tool %q revived from %s to %s", update.ToolCallID, previous, next)
			}
			if next != "" {
				toolStates[update.ToolCallID] = next
			}
			toolFingerprints[update.ToolCallID] = fingerprint
			// Codex may stream update_plan rawInput after the initial tool_call.
			// Only a complete, schema-valid snapshot is applied.
			entries, err := e2ePlanEntriesFromTool(update.Title, update.RawInput)
			if err != nil {
				return err
			}
			if len(entries) > 0 {
				planSnapshots++
				if err := applyE2EPlanSnapshot(planStates, entries); err != nil {
					return err
				}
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
	if owner == "" || toolCalls == 0 {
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
	if planSnapshots > 0 {
		if len(planStates) < 2 {
			return fmt.Errorf("only %d plan entries observed, want at least 2", len(planStates))
		}
		for key, status := range planStates {
			if status != "completed" && status != "cancelled" {
				return fmt.Errorf("plan entry %q is not terminal: %s", key, status)
			}
		}
	}
	return nil
}

type e2ePlanEntry struct {
	Content string
	Status  string
}

func e2ePlanEntriesFromTool(title string, raw json.RawMessage) ([]e2ePlanEntry, error) {
	isPlanTitle := strings.Contains(strings.ToLower(title), "plan")
	if len(raw) == 0 {
		// ACP adapters may emit the owner event before streaming rawInput.
		return nil, nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		if isPlanTitle {
			return nil, fmt.Errorf("decode plan tool rawInput: %w", err)
		}
		return nil, nil
	}
	planRaw, hasPlan := probe["plan"]
	if !hasPlan {
		// A partial streamed object must not replace the last valid snapshot.
		return nil, nil
	}
	var plan []struct {
		Step   string `json:"step"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(planRaw, &plan); err != nil {
		return nil, fmt.Errorf("decode plan tool entries: %w", err)
	}
	if len(plan) == 0 {
		return nil, fmt.Errorf("plan tool has no entries")
	}
	entries := make([]e2ePlanEntry, len(plan))
	for index, entry := range plan {
		if strings.TrimSpace(entry.Step) == "" {
			return nil, fmt.Errorf("plan tool entry %d has empty step", index)
		}
		if e2ePlanStatus(entry.Status) == "" {
			return nil, fmt.Errorf("plan tool entry %d has invalid status %q", index, entry.Status)
		}
		entries[index] = e2ePlanEntry{Content: entry.Step, Status: entry.Status}
	}
	return entries, nil
}

func applyE2EPlanSnapshot(states map[string]string, entries []e2ePlanEntry) error {
	next := make(map[string]string, len(entries))
	for index, entry := range entries {
		if strings.TrimSpace(entry.Content) == "" {
			return fmt.Errorf("plan entry %d has empty content", index)
		}
		status := e2ePlanStatus(entry.Status)
		if status == "" {
			return fmt.Errorf("plan entry %q has invalid status %q", entry.Content, entry.Status)
		}
		key := fmt.Sprintf("%d\x00%s", index, entry.Content)
		if previous, exists := states[key]; exists && !e2ePlanTransition(previous, status) {
			return fmt.Errorf("plan entry %q regressed from %s to %s", entry.Content, previous, status)
		}
		next[key] = status
	}
	for key, status := range next {
		states[key] = status
	}
	return nil
}

func testE2EPlanAdapterValidationIsAtomic(t *testing.T) {
	validRaw := json.RawMessage(`{"plan":[{"step":"first","status":"pending"},{"step":"second","status":"pending"}]}`)
	entries, err := e2ePlanEntriesFromTool("", validRaw)
	if err != nil {
		t.Fatalf("valid codex update_plan rawInput rejected: %v", err)
	}
	states := map[string]string{}
	if err := applyE2EPlanSnapshot(states, entries); err != nil {
		t.Fatalf("initial plan rejected: %v", err)
	}

	invalidRaw := json.RawMessage(`{"plan":[{"step":"first","status":"in_progress"},{"step":"second"}]}`)
	if _, err := e2ePlanEntriesFromTool("update_plan", invalidRaw); err == nil {
		t.Fatal("partial codex update_plan rawInput accepted")
	}
	if entries, err := e2ePlanEntriesFromTool("update_plan", json.RawMessage(`{"explanation":"streaming"}`)); err != nil || len(entries) != 0 {
		t.Fatalf("incomplete streamed input changed plan: entries=%v err=%v", entries, err)
	}
	invalidSnapshot := []e2ePlanEntry{{Content: "first", Status: "in_progress"}, {Content: "second", Status: "invalid"}}
	if err := applyE2EPlanSnapshot(states, invalidSnapshot); err == nil {
		t.Fatal("partially invalid normalized plan accepted")
	}
	if states["0\x00first"] != "pending" || states["1\x00second"] != "pending" {
		t.Fatalf("invalid snapshot partially mutated plan: %#v", states)
	}
	validNext := []e2ePlanEntry{{Content: "first", Status: "in_progress"}, {Content: "second", Status: "in_progress"}}
	if err := applyE2EPlanSnapshot(states, validNext); err != nil {
		t.Fatalf("invalid snapshot corrupted subsequent transition: %v", err)
	}
	terminal := []e2ePlanEntry{{Content: "first", Status: "completed"}, {Content: "second", Status: "cancelled"}}
	if err := applyE2EPlanSnapshot(states, terminal); err != nil {
		t.Fatalf("terminal plan rejected: %v", err)
	}
	if err := applyE2EPlanSnapshot(states, validNext); err == nil {
		t.Fatal("terminal plan entries revived")
	}
}

func e2ePlanStatus(status string) string {
	switch status {
	case "pending", "in_progress", "completed", "cancelled":
		return status
	default:
		return ""
	}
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
