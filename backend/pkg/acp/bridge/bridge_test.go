package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
)

func TestSubscribeStatusStartsWithCurrentStatusAndDoesNotMissNextTransition(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	b.setStatus("running")

	ch, cancel := b.SubscribeStatus()
	defer cancel()

	assertStatus := func(want string) {
		t.Helper()
		select {
		case got := <-ch:
			if got != want {
				t.Fatalf("status = %q, want %q", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for status %q", want)
		}
	}

	assertStatus("running")
	b.setStatus("stable")
	assertStatus("stable")
}

func TestAsyncTaskKeepsStatusRunningAfterPromptFinishes(t *testing.T) {
	b := New(nil, "session", false, "", false)
	b.setPromptRunning(true)
	b.emitUpdate(acp.SessionUpdate{
		Kind:        acp.SessionUpdateKindAsyncTaskSpawned,
		AsyncTaskId: "schedule-worker-1",
	})

	b.setPromptRunning(false)
	if got := b.Status(); got != "running" {
		t.Fatalf("status after prompt finished with live async task = %q, want running", got)
	}

	b.emitUpdate(acp.SessionUpdate{
		Kind:        acp.SessionUpdateKindAsyncTaskStateUpdate,
		AsyncTaskId: "schedule-worker-1",
		AsyncState:  "completed",
	})
	if got := b.Status(); got != "stable" {
		t.Fatalf("status after async task completed = %q, want stable", got)
	}
}

func TestAsyncTaskTerminalDoesNotEndRunningPrompt(t *testing.T) {
	b := New(nil, "session", false, "", false)
	b.setPromptRunning(true)
	b.emitUpdate(acp.SessionUpdate{
		Kind:        acp.SessionUpdateKindAsyncTaskSpawned,
		AsyncTaskId: "schedule-worker-1",
	})
	b.emitUpdate(acp.SessionUpdate{
		Kind:        acp.SessionUpdateKindAsyncTaskStateUpdate,
		AsyncTaskId: "schedule-worker-1",
		AsyncState:  "stopped",
	})

	if got := b.Status(); got != "running" {
		t.Fatalf("status while prompt is still running = %q, want running", got)
	}
}

func TestAsyncTaskReplayDoesNotChangeLiveStatus(t *testing.T) {
	b := New(nil, "session", false, "", false)
	b.emitUpdate(acp.SessionUpdate{
		Kind: acp.SessionUpdateKindAsyncTaskSpawned, AsyncTaskId: "task", Replayed: true,
	})
	if got := b.Status(); got != "stable" {
		t.Fatalf("status after historical spawn = %q, want stable", got)
	}
	b.emitUpdate(acp.SessionUpdate{
		Kind: acp.SessionUpdateKindAsyncTaskSpawned, AsyncTaskId: "task",
	})
	b.emitUpdate(acp.SessionUpdate{
		Kind: acp.SessionUpdateKindAsyncTaskStateUpdate, AsyncTaskId: "task", AsyncState: "completed", Replayed: true,
	})
	if got := b.Status(); got != "running" {
		t.Fatalf("status after historical completion of live task = %q, want running", got)
	}
}

func TestAsyncTaskSSEOverflowCanReplayFromLastDeliveredEvent(t *testing.T) {
	b := New(nil, "session", false, "", false)
	updates, _, _, _, next, cancel := b.SubscribeFrom(SubscribeFromCurrent)
	defer cancel()
	total := cap(updates) + 2
	for i := range total {
		b.emitUpdate(acp.SessionUpdate{
			Kind: acp.SessionUpdateKindAsyncTaskSpawned, AsyncTaskId: fmt.Sprint(i),
		})
	}
	for len(updates) > 0 {
		<-updates
		next++
	}
	select {
	case _, open := <-updates:
		if open {
			t.Fatal("overflowed subscriber should reconnect")
		}
	default:
		t.Fatal("overflowed subscriber was not disconnected")
	}

	_, _, _, replayed, _, disconnect := b.SubscribeFrom(next - 1)
	defer disconnect()
	if len(replayed) != 2 || !bytes.Contains(replayed[0], fmt.Appendf(nil, `"asyncTaskId":"%d"`, next)) {
		t.Fatalf("reconnect did not recover the missed tail: %s", replayed)
	}
}

func TestCancelClosesOutstandingAsyncTaskAndToolLifecycle(t *testing.T) {
	t.Setenv("CCPLANT_EXECUTOR_REQUIRED", "0")
	b := New(nil, "session", false, "", false)
	b.emitUpdate(acp.SessionUpdate{
		Kind:       acp.SessionUpdateKindToolCall,
		ToolCallId: "exec-1",
		Status:     acp.ToolCallStatusRunning,
	})
	b.emitUpdate(acp.SessionUpdate{
		Kind:        acp.SessionUpdateKindAsyncTaskSpawned,
		AsyncTaskId: "exec-1",
		ToolCallId:  "exec-1",
	})
	if got := b.Status(); got != "running" {
		t.Fatalf("status before cancel = %q, want running", got)
	}

	if err := b.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.Status(); got != "stable" {
		t.Fatalf("status after cancel = %q, want stable", got)
	}

	b.histMu.RLock()
	history := append([]json.RawMessage(nil), b.history...)
	b.histMu.RUnlock()
	var asyncCancelled, toolCancelled bool
	for _, raw := range history {
		var envelope struct {
			Params sessionUpdateParams `json:"params"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		update := envelope.Params.Update
		if update.Kind == acp.SessionUpdateKindAsyncTaskStateUpdate && update.AsyncTaskId == "exec-1" && update.AsyncState == "cancelled" {
			asyncCancelled = true
		}
		if update.Kind == acp.SessionUpdateKindToolCallUpdate && update.ToolCallId == "exec-1" && update.Status == acp.ToolCallStatusCancelled {
			toolCancelled = true
		}
	}
	if !asyncCancelled || !toolCancelled {
		t.Fatalf("cancel lifecycle updates: async=%t tool=%t", asyncCancelled, toolCancelled)
	}
}

func TestCancelClosesRunningToolWithoutAsyncTask(t *testing.T) {
	t.Setenv("CCPLANT_EXECUTOR_REQUIRED", "0")
	b := New(nil, "session", false, "", false)
	b.emitUpdate(acp.SessionUpdate{
		Kind:       acp.SessionUpdateKindToolCall,
		ToolCallId: "terminal-1",
		Status:     acp.ToolCallStatusRunning,
	})

	if err := b.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}

	b.histMu.RLock()
	history := append([]json.RawMessage(nil), b.history...)
	b.histMu.RUnlock()
	for _, raw := range history {
		var envelope struct {
			Params sessionUpdateParams `json:"params"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		update := envelope.Params.Update
		if update.Kind == acp.SessionUpdateKindToolCallUpdate && update.ToolCallId == "terminal-1" && update.Status == acp.ToolCallStatusCancelled {
			return
		}
	}
	t.Fatal("cancel did not close the running non-async tool call")
}

func TestCancelExecutorFenceOutlivesRequestContext(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "executor.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	received := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			received <- acceptErr
			return
		}
		defer func() { _ = conn.Close() }()
		var request executorproxy.Request
		if readErr := executorproxy.ReadJSON(conn, &request); readErr != nil {
			received <- readErr
			return
		}
		if request.Action != executorproxy.ActionCancelAll {
			received <- fmt.Errorf("action = %q, want %q", request.Action, executorproxy.ActionCancelAll)
			return
		}
		data, _ := json.Marshal(executorproxy.Exit{})
		received <- executorproxy.WriteFrame(conn, executorproxy.FrameExit, data)
	}()

	t.Setenv("CCPLANT_EXECUTOR_REQUIRED", "1")
	t.Setenv("CCPLANT_EXECUTOR_SOCKET", socket)
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	cancelRequest()
	if err := New(nil, "session", false, "", false).Cancel(requestCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-received:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("executor did not receive cancellation after request context ended")
	}
}

func TestFinishPromptPersistsContextCancellationAsCancelledResult(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	historyFile := filepath.Join(t.TempDir(), "history.jsonl")
	if err := b.SetHistoryFile(historyFile); err != nil {
		t.Fatal(err)
	}

	clientID := json.RawMessage(`7`)
	b.finishPrompt(clientID, acp.PromptResult{}, fmt.Errorf("acp session/prompt: %w", context.Canceled))

	data, err := os.ReadFile(historyFile)
	if err != nil {
		t.Fatal(err)
	}
	var got jsonRPCMsg
	if err := json.Unmarshal(bytes.TrimSpace(data), &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != nil {
		t.Fatalf("persisted cancellation as RPC error: %#v", got.Error)
	}
	result, ok := got.Result.(map[string]interface{})
	if !ok {
		t.Fatalf("result type = %T, want map[string]interface{}", got.Result)
	}
	if result["stopReason"] != string(acp.StopReasonCancelled) {
		t.Fatalf("stopReason = %v, want %q", result["stopReason"], acp.StopReasonCancelled)
	}
}

func TestMessagesReturnsMessagesSinceLastUserMessage(t *testing.T) {
	b := New(nil, "session-1", false, "", false)

	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindUserMessageChunk, 0))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 1))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindToolCall, 2))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindUserMessageChunk, 3))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindToolCall, 4))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindToolCallUpdate, 5))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 6))

	msgs := b.Messages()
	if len(msgs) != 4 {
		t.Fatalf("expected 4 messages, got %d", len(msgs))
	}

	for i, msg := range msgs {
		want := i + 3
		if got := messageIndex(t, msg); got != want {
			t.Fatalf("message %d index = %d, want %d", i, got, want)
		}
	}
}

func TestMessagesForUserPromptIndexReturnsTurnSlice(t *testing.T) {
	b := New(nil, "session-1", false, "", false)

	b.broadcast(userPromptUpdate(t, "first prompt"))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 1))
	b.broadcast(userPromptUpdate(t, "second prompt"))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindToolCall, 3))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 4))

	if got := b.UserPromptCount(); got != 2 {
		t.Fatalf("UserPromptCount = %d, want 2", got)
	}

	turn0, ok := b.MessagesForUserPromptIndex(0)
	if !ok {
		t.Fatal("expected turn 0 to exist")
	}
	if len(turn0) != 2 {
		t.Fatalf("turn 0 length = %d, want 2", len(turn0))
	}

	turn1, ok := b.MessagesForUserPromptIndex(1)
	if !ok {
		t.Fatal("expected turn 1 to exist")
	}
	if len(turn1) != 3 {
		t.Fatalf("turn 1 length = %d, want 3", len(turn1))
	}

	if _, ok := b.MessagesForUserPromptIndex(2); ok {
		t.Fatal("expected turn 2 to be out of range")
	}
}

func TestUserPromptInfosIncludePreview(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	b.broadcast(userPromptUpdate(t, "hello from user"))

	infos := b.UserPromptInfos()
	if len(infos) != 1 {
		t.Fatalf("expected 1 user prompt info, got %d", len(infos))
	}
	if infos[0].Index != 0 {
		t.Fatalf("index = %d, want 0", infos[0].Index)
	}
	if infos[0].Preview != "hello from user" {
		t.Fatalf("preview = %q, want %q", infos[0].Preview, "hello from user")
	}
}

func TestImageBlockDoesNotCreateAnotherUserPromptTurn(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	b.broadcast(userPromptUpdate(t, "describe this image"))
	image, err := json.Marshal(map[string]interface{}{
		"type":     "image",
		"mimeType": "image/png",
		"data":     "iVBORw0KGgo=",
	})
	if err != nil {
		t.Fatal(err)
	}
	b.broadcast(jsonRPCMsg{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params: sessionUpdateParams{
			SessionId: "session-1",
			Update: acp.SessionUpdate{
				Kind:    acp.SessionUpdateKindUserMessageChunk,
				Content: image,
			},
		},
	})

	if got := b.UserPromptCount(); got != 1 {
		t.Fatalf("UserPromptCount = %d, want 1", got)
	}
	if got := len(b.Messages()); got != 2 {
		t.Fatalf("Messages length = %d, want 2 content blocks", got)
	}
}

func TestHandleGetMessagesUserPromptIndex(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	b.broadcast(userPromptUpdate(t, "turn one"))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 1))
	b.broadcast(userPromptUpdate(t, "turn two"))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 3))

	srv := NewServer(b, false)
	e := echo.New()

	req := httptest.NewRequest(http.MethodGet, "/messages?userPromptIndex=0", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetPath("/messages")

	if err := srv.handleGetMessages(c); err != nil {
		t.Fatalf("handleGetMessages returned error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	var resp struct {
		Messages        []json.RawMessage `json:"messages"`
		UserPromptCount int               `json:"userPromptCount"`
		UserPromptIndex int               `json:"userPromptIndex"`
		UserPrompts     []UserPromptInfo  `json:"userPrompts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if len(resp.Messages) != 2 {
		t.Fatalf("messages length = %d, want 2", len(resp.Messages))
	}
	if resp.UserPromptCount != 2 {
		t.Fatalf("userPromptCount = %d, want 2", resp.UserPromptCount)
	}
	if resp.UserPromptIndex != 0 {
		t.Fatalf("userPromptIndex = %d, want 0", resp.UserPromptIndex)
	}
	if len(resp.UserPrompts) != 2 {
		t.Fatalf("userPrompts length = %d, want 2", len(resp.UserPrompts))
	}
}

func TestHandleGetMessagesInvalidUserPromptIndex(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	srv := NewServer(b, false)
	e := echo.New()

	req := httptest.NewRequest(http.MethodGet, "/messages?userPromptIndex=abc", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetPath("/messages")

	if err := srv.handleGetMessages(c); err != nil {
		t.Fatalf("handleGetMessages returned error: %v", err)
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestMessagesReturnsAllMessagesWhenNoUserMessageExists(t *testing.T) {
	b := New(nil, "session-1", false, "", false)

	for i := 0; i < 3; i++ {
		b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindToolCall, i))
	}

	msgs := b.Messages()
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(msgs))
	}
}

func TestMessagesSnapshotReturnsMatchingSSECursor(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 0))
	b.broadcast(testIndexedUpdate(t, acp.SessionUpdateKindAgentMessageChunk, 1))

	msgs, lastEventID := b.MessagesSnapshot()
	if len(msgs) != 2 {
		t.Fatalf("messages length = %d, want 2", len(msgs))
	}
	if lastEventID != 1 {
		t.Fatalf("lastEventID = %d, want 1", lastEventID)
	}
}

func userPromptUpdate(t *testing.T, text string) jsonRPCMsg {
	t.Helper()
	content, err := json.Marshal(map[string]interface{}{
		"type": "text",
		"text": text,
	})
	if err != nil {
		t.Fatalf("failed to marshal content: %v", err)
	}
	return jsonRPCMsg{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params: sessionUpdateParams{
			SessionId: "session-1",
			Update: acp.SessionUpdate{
				Kind:    acp.SessionUpdateKindUserMessageChunk,
				Content: content,
			},
		},
	}
}

func testIndexedUpdate(t *testing.T, kind acp.SessionUpdateKind, index int) jsonRPCMsg {
	t.Helper()
	content, err := json.Marshal(map[string]interface{}{
		"type":  "text",
		"text":  "message",
		"index": index,
	})
	if err != nil {
		t.Fatalf("failed to marshal content: %v", err)
	}
	return jsonRPCMsg{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params: sessionUpdateParams{
			SessionId: "session-1",
			Update: acp.SessionUpdate{
				Kind:    kind,
				Content: content,
			},
		},
	}
}

func messageIndex(t *testing.T, msg json.RawMessage) int {
	t.Helper()
	var got struct {
		Params struct {
			Update struct {
				Content json.RawMessage `json:"content"`
			} `json:"update"`
		} `json:"params"`
	}
	if err := json.Unmarshal(msg, &got); err != nil {
		t.Fatalf("failed to unmarshal message: %v", err)
	}
	var content struct {
		Index int `json:"index"`
	}
	if err := json.Unmarshal(got.Params.Update.Content, &content); err != nil {
		t.Fatalf("failed to unmarshal content: %v", err)
	}
	return content.Index
}

func TestUserPromptPreviewTruncation(t *testing.T) {
	longText := strings.Repeat("あ", userPromptPreviewMaxLen+10)
	preview := userPromptPreviewFromRawLocked(mustMarshalUserPrompt(t, longText))
	if len([]rune(preview)) != userPromptPreviewMaxLen+1 {
		t.Fatalf("preview rune length = %d, want %d", len([]rune(preview)), userPromptPreviewMaxLen+1)
	}
	if !strings.HasSuffix(preview, "…") {
		t.Fatalf("preview should be truncated with ellipsis: %q", preview)
	}
}

func TestValidatePromptContentAllowsTextAndImage(t *testing.T) {
	err := validatePromptContent([]acp.ContentBlock{
		{Type: acp.ContentBlockTypeText, Text: "describe this"},
		{Type: acp.ContentBlockTypeImage, MimeType: "image/png", Data: "iVBORw0KGgo="},
	})
	if err != nil {
		t.Fatalf("validatePromptContent returned error: %v", err)
	}
}

func TestValidatePromptContentRejectsIncompleteImage(t *testing.T) {
	err := validatePromptContent([]acp.ContentBlock{
		{Type: acp.ContentBlockTypeImage, MimeType: "image/png"},
	})
	if err == nil || !strings.Contains(err.Error(), "base64 data") {
		t.Fatalf("validatePromptContent error = %v, want missing base64 data", err)
	}
}

func TestEmitUpdatePreservesImageContent(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	content, err := json.Marshal(acp.ContentBlock{
		Type:     acp.ContentBlockTypeImage,
		MimeType: "image/png",
		Data:     "iVBORw0KGgo=",
	})
	if err != nil {
		t.Fatal(err)
	}

	b.emitUpdate(acp.SessionUpdate{
		Kind:    acp.SessionUpdateKindAgentMessageChunk,
		Content: content,
	})

	msgs := b.Messages()
	if len(msgs) != 1 {
		t.Fatalf("Messages length = %d, want 1", len(msgs))
	}
	var envelope struct {
		Params struct {
			Update struct {
				Content acp.ContentBlock `json:"content"`
			} `json:"update"`
		} `json:"params"`
	}
	if err := json.Unmarshal(msgs[0], &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Params.Update.Content.Type != acp.ContentBlockTypeImage ||
		envelope.Params.Update.Content.Data != "iVBORw0KGgo=" {
		t.Fatalf("image content was not preserved: %+v", envelope.Params.Update.Content)
	}
}

func mustMarshalUserPrompt(t *testing.T, text string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(userPromptUpdate(t, text))
	if err != nil {
		t.Fatalf("failed to marshal user prompt: %v", err)
	}
	return raw
}

func TestTypedPromptFailurePersistsAndRestoresStatus(t *testing.T) {
	const meta = `{"jetbrains":{"air":{"version":1,"sessionFailure":{"id":"turn:error","revision":2,"severity":"error","title":"Turn failed","category":"future","details":"details","actions":["retry"]}}}}`
	for _, transport := range []string{"result", "rpc error"} {
		t.Run(transport, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "history.jsonl")
			b := New(nil, "session-1", false, "", false)
			if err := b.SetHistoryFile(path); err != nil {
				t.Fatal(err)
			}
			b.setPromptRunning(true)
			result := acp.PromptResult{StopReason: acp.StopReasonEndTurn}
			var promptErr error
			if transport == "result" {
				result.Meta = json.RawMessage(meta)
			} else {
				promptErr = &jsonrpc.RPCError{Code: -32003, Message: "Quota exceeded", Data: json.RawMessage(`{"_meta":` + meta + `}`)}
			}
			b.finishPrompt(json.RawMessage(`1`), result, promptErr)
			if got := b.Status(); got != "error" {
				t.Fatalf("terminal status = %q", got)
			}
			restored := New(nil, "session-1", false, "", false)
			if err := restored.SetHistoryFile(path); err != nil {
				t.Fatal(err)
			}
			if got := restored.Status(); got != "error" {
				t.Fatalf("restored status = %q", got)
			}
			messages := restored.Messages()
			if len(messages) != 2 || !bytes.Contains(messages[0], []byte(`"sessionUpdate":"session_info_update"`)) ||
				!bytes.Contains(messages[0], []byte(meta)) {
				t.Fatalf("unexpected history: %s", messages)
			}
			restored.setPromptRunning(true)
			restored.finishPrompt(json.RawMessage(`2`), acp.PromptResult{StopReason: acp.StopReasonEndTurn}, nil)
			if got := restored.Status(); got != "stable" {
				t.Fatalf("successful retry status = %q", got)
			}
		})
	}
}

func TestUnpromptedStatusOnlyForNewUnusedConversation(t *testing.T) {
	b := New(nil, "id", false, "", false)
	s := NewServer(b, false)
	check := func(want string) {
		t.Helper()
		res := httptest.NewRecorder()
		s.echo.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/status", nil))
		var out map[string]string
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out["conversation"] != want {
			t.Fatalf("status %s, want conversation %q", res.Body, want)
		}
	}
	check("")
	s.SetNewConversation(true)
	check("unprompted")
	b.broadcast(jsonRPCMsg{Method: "session/update", Params: sessionUpdateParams{SessionId: "id", Update: acp.SessionUpdate{Kind: acp.SessionUpdateKindUserMessageChunk, Content: json.RawMessage(`{"type":"text","text":"test"}`)}}})
	check("")
}

func TestFirstPromptInvalidatesVolumeMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marker")
	b := New(acp.NewClient(strings.NewReader(""), &bytes.Buffer{}, false), "thread", false, "", false)
	if err := b.TrackUnprompted(path, false); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "thread" {
		t.Fatalf("initial marker = %q, err = %v", data, err)
	}
	prompt := []acp.ContentBlock{{Type: "text", Text: "first"}}
	// If clearing the marker fails, the prompt must not reach the adapter.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "nonempty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.SendPrompt(json.RawMessage("1"), prompt); err == nil || b.UserPromptCount() != 0 {
		t.Fatalf("prompt accepted with stale marker: %v", err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("thread"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.SendPrompt(json.RawMessage("2"), prompt); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("marker survived first prompt: %v", err)
	}
	if err := os.WriteFile(path, []byte("thread"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New(nil, "thread", false, "", false).TrackUnprompted(path, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("marker survived successful session/load: %v", err)
	}
}

func TestLatestSnapshotIncludesSubagentsFromEarlierTurns(t *testing.T) {
	b := New(nil, "session-1", false, "", false)
	b.broadcast(userPromptUpdate(t, "first prompt"))
	b.emitUpdate(acp.SessionUpdate{
		Kind: acp.SessionUpdateKindSubagentEvent,
		Subagent: &acp.SubagentEvent{
			SessionID: "session-1",
			Update:    json.RawMessage(`{"sessionUpdate":"subagent_update","sessionId":"child"}`),
		},
	})
	b.broadcast(userPromptUpdate(t, "second prompt"))

	messages, lastEventID := b.MessagesSnapshot()
	if len(messages) != 2 || lastEventID != 2 || !bytes.Contains(messages[0], []byte("subagent_update")) {
		t.Fatalf("latest snapshot = %s, lastEventID = %d", messages, lastEventID)
	}
}

func TestBackgroundSubagentActivityTracksLiveGenerations(t *testing.T) {
	b := New(nil, "root", false, "", false)
	update := func(state string, replayed bool) {
		b.emitUpdate(acp.SessionUpdate{
			Kind:               acp.SessionUpdateKindSubagentEvent,
			BackgroundSubagent: true,
			Replayed:           replayed,
			Subagent: &acp.SubagentEvent{
				SessionID: "root",
				Update:    json.RawMessage(`{"sessionUpdate":"subagent_update","sessionId":"child","state":{"state":"` + state + `"}}`),
			},
		})
	}
	checkStatus := func(want string) {
		t.Helper()
		if got := b.Status(); got != want {
			t.Fatalf("status = %q, want %q", got, want)
		}
	}

	update("running", true)
	checkStatus("stable")
	update("running", false)
	update("running", false)
	update("idle", true)
	checkStatus("running")
	update("unknown", false)
	checkStatus("stable")
	update("running", false)
	checkStatus("running")
	update("idle", false)
	checkStatus("stable")
}
