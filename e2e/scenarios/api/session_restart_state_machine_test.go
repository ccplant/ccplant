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

type restartStatus struct {
	RequestID string `json:"request_id"`
	Phase     string `json:"phase"`
	Revision  int64  `json:"revision"`
	Error     string `json:"error"`
}

var restartSafeAPIMessages = []string{
	"session settings unavailable",
	"conversation checkpoint storage is required for restart",
	"conversation resume supports only Claude ACP and Codex ACP",
	"agent type cannot change when resuming a conversation",
	"oneshot sessions cannot restart",
	"repository settings cannot change when resuming a conversation",
	"model or provider routing cannot change when resuming",
	"Codex connection or model cannot change when resuming",
	"Claude connection or model cannot change when resuming",
}

func restartMutation(ctx context.Context, c *apitest.Client, path, key string, input, output any, want ...int) error {
	return c.DoIdempotentAllowlistedMessage(ctx, http.MethodPost, path, key, input, output, restartSafeAPIMessages, want...)
}

func TestSessionRestartStateMachine(t *testing.T) {
	t.Run("assistant-marker-across-chunks", checkAssistantMarkerAcrossChunks)
	markerProof := "checkpoint-marker"
	if assistantMarkerPresent(map[string]any{"messages": []any{map[string]any{"role": "user", "content": markerProof}}}, markerProof) {
		t.Fatal("user prompt must not prove a persisted assistant conversation")
	}
	if !assistantMarkerPresent(map[string]any{"messages": []any{map[string]any{"role": "assistant", "content": markerProof}}}, markerProof) {
		t.Fatal("persisted assistant event was not detected")
	}
	if assistantMarkerPresent(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"text": markerProof}}, markerProof) {
		t.Fatal("persisted user ACP event must not prove an assistant response")
	}
	if !assistantMarkerPresent(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": markerProof}}, markerProof) {
		t.Fatal("persisted assistant ACP event was not detected")
	}
	if assistantMarkerPresent(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "another-session-marker"}, "echo": markerProof}, markerProof) {
		t.Fatal("marker outside the ACP assistant payload must not prove a response")
	}
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}
	c := client(t)
	tag := apitest.UniqueName()
	marker := tag + "-checkpoint"
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"), "message": "Reply with exactly this token and nothing else: " + marker, "session_ttl": "15m", "docker": map[string]any{"enabled": false}},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	path := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		deadline := time.Now().Add(3 * time.Minute)
		for time.Now().Before(deadline) {
			var status restartStatus
			statusCtx, statusCancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := c.Do(statusCtx, http.MethodGet, path+"/restart", nil, &status, http.StatusOK)
			statusCancel()
			if err != nil || status.Phase == "" || status.Phase == "ready" || status.Phase == "paused" || status.Phase == "failed" {
				break
			}
			time.Sleep(2 * time.Second)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("delete restart test session: %v", err)
		}
	})
	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running")
	waitForAssistantConversationMarker(t, c, created.SessionID, marker, 4*time.Minute)

	pauseKey := tag + "-pause"
	var accepted restartStatus
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := restartMutation(ctx, c, path+"/pause", pauseKey, map[string]any{"busy_policy": "wait"}, &accepted, http.StatusAccepted); err != nil {
		t.Fatal(err)
	}
	paused := waitRestartPhase(t, c, path, pauseKey, "paused", 3*time.Minute)
	var duplicate restartStatus
	if err := restartMutation(ctx, c, path+"/pause", pauseKey, map[string]any{"busy_policy": "wait"}, &duplicate, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	if duplicate.Revision != paused.Revision {
		t.Fatalf("idempotent pause changed revision: %d -> %d", paused.Revision, duplicate.Revision)
	}

	restartKey := tag + "-restart"
	if err := restartMutation(ctx, c, path+"/restart", restartKey, map[string]any{"reload_settings": false, "busy_policy": "wait", "revision": paused.Revision}, &accepted, http.StatusAccepted); err != nil {
		t.Fatal(err)
	}
	var joined restartStatus
	if err := restartMutation(ctx, c, path+"/restart", restartKey, map[string]any{"reload_settings": false, "busy_policy": "wait", "revision": paused.Revision}, &joined, http.StatusOK, http.StatusAccepted); err != nil {
		t.Fatal(err)
	}
	if joined.RequestID != restartKey || joined.Revision != paused.Revision+1 {
		t.Fatalf("same-owner retry did not join generation: accepted=%+v joined=%+v", accepted, joined)
	}
	if err := restartMutation(ctx, c, path+"/restart", restartKey, map[string]any{"reload_settings": true, "busy_policy": "wait", "revision": paused.Revision}, nil, http.StatusConflict); err != nil {
		t.Fatalf("same owner with changed settings did not hit idempotency fence: %v", err)
	}
	cancelled, cancelRequest := context.WithCancel(context.Background())
	cancelRequest()
	if err := restartMutation(cancelled, c, path+"/restart", tag+"-cancelled", map[string]any{"reload_settings": false}, nil, http.StatusConflict); err == nil {
		t.Fatal("cancelled competing restart unexpectedly completed")
	}
	timedOut, timeoutRequest := context.WithTimeout(context.Background(), time.Nanosecond)
	defer timeoutRequest()
	<-timedOut.Done()
	if err := restartMutation(timedOut, c, path+"/restart", tag+"-timeout", map[string]any{"reload_settings": false}, nil, http.StatusConflict); err == nil {
		t.Fatal("timed-out competing restart unexpectedly completed")
	}
	if err := restartMutation(ctx, c, path+"/restart", tag+"-competing", map[string]any{"reload_settings": false}, nil, http.StatusConflict); err != nil {
		t.Fatal(err)
	}
	ready := waitRestartPhase(t, c, path, restartKey, "ready", 4*time.Minute)
	if ready.Revision != paused.Revision+1 {
		t.Fatalf("restart revision=%d, want %d", ready.Revision, paused.Revision+1)
	}
	if err := restartMutation(ctx, c, path+"/restart", restartKey, map[string]any{"reload_settings": false, "busy_policy": "wait", "revision": paused.Revision}, nil, http.StatusPreconditionFailed); err != nil {
		t.Fatalf("completed same-owner stale retry did not hit revision fence: %v", err)
	}
	if err := restartMutation(ctx, c, path+"/restart", tag+"-stale-owner", map[string]any{"reload_settings": false, "busy_policy": "wait", "revision": paused.Revision}, nil, http.StatusPreconditionFailed); err != nil {
		t.Fatalf("different-owner stale retry did not hit revision fence: %v", err)
	}
	waitForSessionStatus(t, c, tag, created.SessionID, 2*time.Minute, "active", "running")
}

func waitForAssistantConversationMarker(t *testing.T, c *apitest.Client, sessionID, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/messages"
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		var messages any
		err := c.Do(ctx, http.MethodGet, path, nil, &messages, http.StatusOK)
		cancel()
		if err == nil && assistantMarkerPresent(messages, marker) {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("assistant response marker was not persisted before restart")
}

// A single assistant reply can span several ACP notifications. Only join
// consecutive text chunks from the same session, never across a user turn.
func assistantChunk(item any) (string, string, bool) {
	frame, _ := item.(map[string]any)
	params, _ := frame["params"].(map[string]any)
	update, _ := params["update"].(map[string]any)
	content, _ := update["content"].(map[string]any)
	text, ok := content["text"].(string)
	session, _ := params["sessionId"].(string)
	return text, session, ok && frame["method"] == "session/update" && update["sessionUpdate"] == "agent_message_chunk" && content["type"] == "text"
}

func assistantMarkerPresent(value any, marker string) bool {
	switch value := value.(type) {
	case []any:
		var reply strings.Builder
		var session string
		for _, item := range value {
			text, id, ok := assistantChunk(item)
			if !ok || id != session {
				if strings.Contains(reply.String(), marker) {
					return true
				}
				reply.Reset()
			}
			if ok {
				session = id
				reply.WriteString(text)
				continue
			}
			if assistantMarkerPresent(item, marker) {
				return true
			}
		}
		return strings.Contains(reply.String(), marker)
	case map[string]any:
		if role, _ := value["role"].(string); role == "assistant" {
			raw, _ := json.Marshal(value)
			return strings.Contains(string(raw), marker)
		}
		if event, _ := value["sessionUpdate"].(string); event == "agent_message_chunk" {
			content, _ := value["content"].(map[string]any)
			text, _ := content["text"].(string)
			return strings.Contains(text, marker)
		}
		for _, item := range value {
			if assistantMarkerPresent(item, marker) {
				return true
			}
		}
	}
	return false
}

func waitRestartPhase(t *testing.T, c *apitest.Client, path, owner, want string, timeout time.Duration) restartStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var status restartStatus
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := c.Do(ctx, http.MethodGet, path+"/restart", nil, &status, http.StatusOK)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if status.RequestID == owner && status.Phase == want {
			return status
		}
		if status.Phase == "failed" {
			t.Fatalf("restart failed: %s", status.Error)
		}
		if time.Now().After(deadline) {
			t.Fatal(fmt.Sprintf("restart did not reach %s; owner=%s phase=%s", want, status.RequestID, status.Phase))
		}
		time.Sleep(2 * time.Second)
	}
}

func checkAssistantMarkerAcrossChunks(t *testing.T) {
	chunk := func(id, kind, text string) any {
		return map[string]any{"method": "session/update", "params": map[string]any{"sessionId": id, "update": map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": text}}}}
	}
	first, last := chunk("a", "agent_message_chunk", "check"), chunk("a", "agent_message_chunk", "point")
	if !assistantMarkerPresent([]any{first, last}, "checkpoint") {
		t.Fatal("split assistant reply not detected")
	}
	for _, frames := range [][]any{
		{first, chunk("b", "agent_message_chunk", "point")},
		{first, chunk("a", "user_message_chunk", "point")},
		{first, chunk("a", "user_message_chunk", ""), last},
		{last, first},
	} {
		if assistantMarkerPresent(frames, "checkpoint") {
			t.Fatal("unrelated chunks proved a reply")
		}
	}
}
