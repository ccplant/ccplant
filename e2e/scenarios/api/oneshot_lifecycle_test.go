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

// TestOneshotLifecycle owns only the resource-consuming lifecycle contract.
// Health, authentication, search semantics, and generic dry-run behavior are
// separate catalog scenarios and are intentionally not repeated here.
func TestOneshotLifecycle(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the resource-consuming oneshot scenario")
	}

	profileID := strings.TrimSpace(os.Getenv("E2E_PARAM_SESSION_PROFILE_ID"))
	if profileID == "" {
		t.Fatal("E2E_PARAM_SESSION_PROFILE_ID must select an isolated E2E profile")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		pool = "fly-dev"
	}

	c := client(t)
	tag := apitest.UniqueName()
	expected := "CCPLANT_ONESHOT_E2E_OK"
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope":              "user",
		"session_profile_id": profileID,
		"tags":               map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool":        pool,
			"oneshot":     true,
			"session_ttl": "1m",
			"message":     "Run `sleep 90` in the shell, wait for it to finish, then return exactly " + expected,
		},
	}, &created, http.StatusOK)
	if created.SessionID == "" {
		t.Fatal("start response must contain session_id")
	}

	cleaned := false
	t.Cleanup(func() {
		if cleaned {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("cleanup session %s failed: %v", created.SessionID, err)
		}
	})

	// SM-27 requires the running session to survive its full TTL before
	// completion can arm the deletion clock. A fast echo is not evidence.
	waitForSessionStatus(t, c, tag, created.SessionID, 2*time.Minute, "running")
	assertSessionPresentFor(t, c, tag, created.SessionID, time.Minute, "running")
	waitForExpectedMessage(t, c, created.SessionID, expected, 4*time.Minute)
	waitForSessionStatus(t, c, tag, created.SessionID, 2*time.Minute, "active")
	assertSessionPresentFor(t, c, tag, created.SessionID, 30*time.Second, "active")
	waitForAutomaticDeletion(t, c, tag, created.SessionID, 4*time.Minute)
	cleaned = true
}

func assertSessionPresentFor(t *testing.T, c *apitest.Client, tag, sessionID string, duration time.Duration, want string) {
	t.Helper()
	deadline := time.Now().Add(duration)
	for {
		var out struct {
			Sessions []searchSession `json:"sessions"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		err := c.Do(ctx, http.MethodGet, "/search?scope=user&tag.e2e_run="+url.QueryEscape(tag), nil, &out, http.StatusOK)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		var status string
		for _, session := range out.Sessions {
			if session.SessionID == sessionID {
				status = session.Status
			}
		}
		if status != want {
			t.Fatalf("oneshot within %s: status %q, want %q", duration, status, want)
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(5 * time.Second)
	}
}

// The user's prompt contains the marker too. Only count agent text
// from AgentAPI messages or adjacent ACP assistant chunks.
type oneshotHistory struct {
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Method  string          `json:"method"`
		Params  struct {
			Update struct {
				Kind    string          `json:"sessionUpdate"`
				Content json.RawMessage `json:"content"`
			} `json:"update"`
		} `json:"params"`
	} `json:"messages"`
}

func (h oneshotHistory) hasReply(expected string) bool {
	var chunks strings.Builder
	for _, m := range h.Messages {
		if m.Method == "session/update" && m.Params.Update.Kind == "agent_message_chunk" {
			var block struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Params.Update.Content, &block) != nil {
				chunks.Reset()
				continue
			}
			chunks.WriteString(block.Text)
			if strings.Contains(chunks.String(), expected) {
				return true
			}
			continue
		}
		chunks.Reset()
		if m.Role == "agent" || m.Role == "assistant" {
			var text string
			if json.Unmarshal(m.Content, &text) == nil && strings.Contains(text, expected) {
				return true
			}
		}
	}
	return false
}

func TestOneshotReplyEvidence(t *testing.T) {
	for _, tc := range []struct {
		messages string
		want     bool
	}{
		{`[{"role":"user","content":"REPLY_MARKER"}]`, false},
		{`[{"role":"agent","content":"REPLY_MARKER"}]`, true},
		{`[{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","content":[{"text":"REPLY_MARKER"}]}}}]`, false},
		{`[{"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"text":"REPLY_MARKER"}}}}]`, false},
		{`[{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"REPLY_"}}}},{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"MARKER"}}}}]`, true},
	} {
		var h oneshotHistory
		if err := json.Unmarshal([]byte(`{"messages":`+tc.messages+`}`), &h); err != nil {
			t.Fatal(err)
		}
		if h.hasReply("REPLY_MARKER") != tc.want {
			t.Errorf("invalid reply classification: %s", tc.messages)
		}
	}
}

func waitForExpectedMessage(t *testing.T, c *apitest.Client, sessionID, expected string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		var messages oneshotHistory
		lastErr = c.Do(ctx, http.MethodGet, "/"+url.PathEscape(sessionID)+"/messages", nil, &messages, http.StatusOK)
		cancel()
		if lastErr == nil && messages.hasReply(expected) {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("missing oneshot agent reply, last messages request error: %v", lastErr)
}

func waitForAutomaticDeletion(t *testing.T, c *apitest.Client, tag, sessionID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var out struct {
			Sessions []searchSession `json:"sessions"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		err := c.Do(ctx, http.MethodGet, "/search?scope=user&tag.e2e_run="+url.QueryEscape(tag), nil, &out, http.StatusOK)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, session := range out.Sessions {
			found = found || session.SessionID == sessionID
		}
		if !found {
			return
		}
		if time.Now().Add(5 * time.Second).After(deadline) {
			t.Fatalf("oneshot session %s was not automatically deleted", sessionID)
		}
		time.Sleep(5 * time.Second)
	}
}
