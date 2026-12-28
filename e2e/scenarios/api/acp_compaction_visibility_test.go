//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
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
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": marker, "scope": "user", "is_default": false,
		"config": map[string]any{
			"acp_capabilities": map[string][]string{"interactive": {"session.compaction"}},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("missing compaction profile ID")
	}
	cleanupAuthorizationResource(t, c, "/session-profiles/"+url.PathEscape(profile.ID))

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
		"scope": "user", "session_profile_id": profile.ID, "tags": map[string]string{"e2e_run": marker}, "params": params,
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
	})

	waitForConversationMarker(t, c, created.SessionID, marker, 4*time.Minute)
	waitForACPBridgeStatus(t, c, created.SessionID, "stable", time.Minute)
	assertACPClientOffer(t, c, created.SessionID,
		`{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false,"session":{"compaction":{}}}`)
	if _, err := c.SendACPTextPrompt(t.Context(), created.SessionID, 2, "/compact"); err != nil {
		t.Fatal(err)
	}
	beforeResume := waitForNativeCompaction(t, c, created.SessionID, 3*time.Minute)
	before := assertCompactionIsNotConversationContent(t, beforeResume, initialPrompt, "/compact")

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
	after := assertCompactionIsNotConversationContent(t, afterResume, initialPrompt, "/compact")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("compaction history changed across resume: before=%s after=%s", before, after)
	}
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
			updates, decodeErr := compactionTranscript(body)
			if decodeErr != nil {
				lastErr = decodeErr
			} else if updates.completed {
				return append([]byte(nil), body...)
			} else {
				lastErr = fmt.Errorf("completed compaction_update with ID not present")
			}
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("native ACP compaction evidence did not appear: %v", lastErr)
	return nil
}

type compactionUpdate struct {
	Kind         string          `json:"sessionUpdate"`
	CompactionID string          `json:"compactionId"`
	Status       string          `json:"status"`
	Title        string          `json:"title"`
	Content      json.RawMessage `json:"content"`
}

type compactionHistory struct {
	updates   []compactionUpdate
	events    []json.RawMessage
	completed bool
}

func compactionTranscript(body []byte) (compactionHistory, error) {
	var response struct {
		Messages []struct {
			Method string `json:"method"`
			Params struct {
				Update json.RawMessage `json:"update"`
			} `json:"params"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return compactionHistory{}, err
	}
	var result compactionHistory
	for _, message := range response.Messages {
		if message.Method != "session/update" {
			continue
		}
		var update compactionUpdate
		if err := json.Unmarshal(message.Params.Update, &update); err != nil {
			return compactionHistory{}, err
		}
		result.updates = append(result.updates, update)
		switch update.Kind {
		case "compaction_update", "compaction_summary_chunk":
			result.events = append(result.events, message.Params.Update)
			if update.Kind == "compaction_update" && update.CompactionID != "" && update.Status == "completed" {
				result.completed = true
			}
		}
	}
	return result, nil
}

func assertCompactionIsNotConversationContent(t *testing.T, body []byte, allowedUserTexts ...string) []json.RawMessage {
	t.Helper()
	allowed := make(map[string]struct{}, len(allowedUserTexts))
	for _, text := range allowedUserTexts {
		allowed[text] = struct{}{}
	}
	history, err := compactionTranscript(body)
	if err != nil {
		t.Fatalf("decode ACP compaction transcript: %v", err)
	}
	for _, update := range history.updates {
		switch update.Kind {
		case "compaction_update", "compaction_summary_chunk":
			if update.CompactionID == "" || (update.Kind == "compaction_update" && update.Status == "") {
				t.Fatalf("compaction event lost its ID or lifecycle status: %+v", update)
			}
		case "user_message_chunk":
			var content struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(update.Content, &content); err != nil {
				t.Fatal(err)
			}
			if _, ok := allowed[content.Text]; !ok {
				t.Fatalf("compaction appeared as user conversation content: %q", content.Text)
			}
		case "tool_call", "tool_call_update":
			if strings.EqualFold(strings.TrimSpace(update.Title), "Compact conversation") {
				t.Fatalf("compaction used the synthetic conversation fallback: kind=%s", update.Kind)
			}
		}
	}
	return history.events
}
