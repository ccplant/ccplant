package acp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV2StateReplayAndDuplicates(t *testing.T) {
	journal := v2Journal{SessionID: "active"}
	journal.append("session/baseline", json.RawMessage("{}"))
	running := v2Update{
		session: "active",
		fields:  SessionUpdateV2Fields{Kind: "state_update", State: "running"},
		state:   json.RawMessage(`{"state":"running","background":[]}`),
		params:  json.RawMessage(`{"sessionId":"active","update":{"state":"running","background":[]}}`),
	}
	require.True(t, journal.apply(running, true))
	require.Nil(t, journal.State)
	require.True(t, journal.apply(running, false))
	require.JSONEq(t, string(running.state), string(journal.State))

	chunk := v2Update{fields: SessionUpdateV2Fields{Kind: "agent_message_chunk"}, params: json.RawMessage(`{"content":"a"}`)}
	require.True(t, journal.apply(chunk, false))
	require.True(t, journal.apply(chunk, false), "identical chunks may represent separate content")
	running.params = json.RawMessage(`{"update":{"background":[],"state":"running"},"sessionId":"active"}`)
	require.False(t, journal.apply(running, false))
	require.Equal(t, uint64(6), journal.Next)
}

func TestV2JournalFailureKeepsUnpublishedState(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "history.json")
	runtime := V2Runtime{path: file, changed: make(chan struct{}), failed: make(chan struct{})}
	require.NoError(t, runtime.lockJournal())
	t.Cleanup(runtime.Close)
	second := V2Runtime{path: file}
	require.ErrorContains(t, second.lockJournal(), "lock ACP v2 journal")

	initial := v2Journal{SessionID: "active"}
	initial.append("session/baseline", json.RawMessage("{}"))
	require.NoError(t, runtime.commit(initial))
	published := runtime.changed
	browserCursor := runtime.browser.cursor
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	var stored v2Journal
	require.NoError(t, json.Unmarshal(data, &stored))
	require.NoError(t, stored.validate())

	// The path cannot be atomically replaced when it names a directory.
	runtime.path = dir
	update := json.RawMessage(`{"sessionUpdate":"subagent_update","sessionId":"child"}`)
	runtime.record(v2Update{
		session: "active",
		fields:  SessionUpdateV2Fields{Kind: "subagent_update"},
		state:   update,
		params:  json.RawMessage(`{"sessionId":"active","update":` + string(update) + `}`),
	})
	require.ErrorContains(t, runtime.err, "persist v2 session")
	require.Empty(t, runtime.subagents.children)
	require.Equal(t, uint64(2), runtime.journal.Next)
	require.Equal(t, published, runtime.changed)
	require.Equal(t, browserCursor, runtime.browser.cursor)
	select {
	case <-runtime.failed:
	default:
		t.Fatal("journal error did not signal the server to stop")
	}
}

func TestV2BrowserJournalFollowsCommittedLifecycle(t *testing.T) {
	file := filepath.Join(t.TempDir(), "journal.json")
	runtime := V2Runtime{path: file, changed: make(chan struct{}), failed: make(chan struct{})}
	require.NoError(t, runtime.completeOpen("session/new", "", json.RawMessage(`{"sessionId":"active"}`), false, nil))
	update := func(session, kind, fields string) {
		runtime.receive(json.RawMessage(`{"sessionId":"` + session + `","update":{"sessionUpdate":"` + kind + `",` + fields + `}}`))
	}
	update("active", "tool_call_update", `"toolCallId":"run","title":"Run","content":[{"type":"terminal","terminalId":"one"},{"type":"terminal","terminalId":"two"}]`)
	update("active", "terminal_output_chunk", `"terminalId":"one","data":"YRtd"`) // a followed by the start of OSC
	update("foreign", "terminal_output_chunk", `"terminalId":"one","data":"bm8="`)
	before := runtime.browser.cursor
	require.Greater(t, before, runtime.journal.Next-1)
	require.Equal(t, "session/update", runtime.browser.events[1].Message.Method)
	require.Contains(t, string(runtime.browser.events[1].Message.Params), `"sessionUpdate":"tool_call"`)
	require.Contains(t, string(runtime.journal.Events[1].Message.Params), `"sessionUpdate":"tool_call_update"`)

	data, err := os.ReadFile(file)
	require.NoError(t, err)
	var saved v2Journal
	require.NoError(t, json.Unmarshal(data, &saved))
	runtime.browser.reset(saved.SessionID, saved.BrowserStart)
	runtime.browser.project(saved.Events)
	require.Equal(t, before, runtime.browser.cursor)
	update("active", "terminal_output_chunk", `"terminalId":"one","data":"aGlkZGVuB2I="`) // finish OSC, then b
	require.Contains(t, string(runtime.browser.events[len(runtime.browser.events)-1].Message.Params), `"data":"b"`)

	closed := runtime.journal
	closed.Closed = true
	closed.append("session/closed", json.RawMessage(`{"sessionId":"active"}`))
	require.NoError(t, runtime.commit(closed))
	require.Len(t, runtime.browser.events, int(before)+4)
	for _, event := range runtime.browser.events[len(runtime.browser.events)-2:] {
		require.Equal(t, DisplayTerminalMethod, event.Message.Method)
		require.Contains(t, string(event.Message.Params), `"disposed":true`)
	}
	update("active", "terminal_output_chunk", `"terminalId":"one","data":"bm8="`)
	closedCursor := runtime.browser.cursor
	require.NoError(t, runtime.completeOpen("session/resume", "active", json.RawMessage(`{}`), false, nil))
	update("active", "terminal_output_chunk", `"terminalId":"one","data":"bm8="`)
	require.Equal(t, closedCursor+1, runtime.browser.cursor)

	beforeFork := runtime.browser.cursor
	require.NoError(t, runtime.completeOpen("session/fork", "active", json.RawMessage(`{"sessionId":"fork"}`), false, nil))
	update("fork", "terminal_output_chunk", `"terminalId":"one","data":"bmV3"`)
	require.Len(t, runtime.browser.events, 2)
	require.Equal(t, beforeFork+1, runtime.browser.events[0].Sequence)
	require.Equal(t, beforeFork+2, runtime.browser.cursor)
	require.Contains(t, string(runtime.browser.events[1].Message.Params), `"revision":1`)
	require.Equal(t, beforeFork, runtime.journal.BrowserStart)

	beforeReplay := runtime.browser.cursor
	var pending []v2Update
	runtime.pending = &pending
	update("fork", "terminal_output_chunk", `"terminalId":"one","data":"cmVwbGF5"`)
	runtime.pending = nil
	require.ErrorContains(t, runtime.completeOpen("session/resume", "fork", json.RawMessage(`{}`), true, pending), "replay_complete")
	require.Equal(t, beforeReplay, runtime.browser.cursor)

	runtime.pending = &pending
	update("fork", "replay_complete", `"fixture":true`)
	runtime.pending = nil
	require.NoError(t, runtime.completeOpen("session/resume", "fork", json.RawMessage(`{}`), true, pending))
	require.Len(t, runtime.browser.events, 3)
	require.Equal(t, beforeReplay+1, runtime.browser.events[0].Sequence)
	require.Contains(t, string(runtime.browser.events[1].Message.Params), `"data":"replay"`)
	require.Contains(t, string(runtime.browser.events[1].Message.Params), `"revision":1`)

	// EventSource reconnects with a query cursor when it opens a new connection.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response := httptest.NewRecorder()
	cursor := strconv.FormatUint(beforeReplay+1, 10)
	req := httptest.NewRequest("GET", "/sse?view=browser&lastEventId="+cursor, nil).WithContext(ctx)
	runtime.stream(response, req)
	require.NotContains(t, response.Body.String(), "session/baseline")
	require.Contains(t, response.Body.String(), DisplayTerminalMethod)
	require.Contains(t, response.Body.String(), "replay_complete")
}

func TestV2BrowserHistoryAndSSEOrderBackgroundWorkWithTerminals(t *testing.T) {
	runtime := V2Runtime{
		path: filepath.Join(t.TempDir(), "journal.json"), changed: make(chan struct{}), failed: make(chan struct{}),
	}
	require.NoError(t, runtime.completeOpen("session/new", "", json.RawMessage(`{"sessionId":"active"}`), false, nil))
	runtime.receive(json.RawMessage(`{"sessionId":"active","update":{"sessionUpdate":"state_update","state":"running"}}`))

	history := httptest.NewRecorder()
	runtime.messages(history, httptest.NewRequest("GET", "/messages?view=browser", nil))
	var snapshot struct {
		Messages    []v2ViewMessage `json:"messages"`
		LastEventID uint64          `json:"lastEventId"`
	}
	require.NoError(t, json.Unmarshal(history.Body.Bytes(), &snapshot))
	require.Len(t, snapshot.Messages, 2)
	require.Len(t, snapshot.Messages[1].BackgroundWork, 1)
	require.Equal(t, "running", snapshot.Messages[1].BackgroundWork[0].State)

	runtime.receive(json.RawMessage(`{"sessionId":"active","update":{"sessionUpdate":"terminal_output_chunk","terminalId":"one","data":"aGVsbG8="}}`))
	runtime.receive(json.RawMessage(`{"sessionId":"active","update":{"sessionUpdate":"state_update","state":"idle"}}`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := httptest.NewRecorder()
	cursor := strconv.FormatUint(snapshot.LastEventID, 10)
	runtime.stream(stream, httptest.NewRequest("GET", "/sse?view=browser&lastEventId="+cursor, nil).WithContext(ctx))
	body := stream.Body.String()
	require.NotContains(t, body, "session/baseline")
	require.NotContains(t, body, "aGVsbG8=")
	_, afterTerminal, found := strings.Cut(body, DisplayTerminalMethod)
	require.True(t, found)
	require.Contains(t, afterTerminal, `"backgroundWork":[{"sessionUpdate":"background_foreground_state","state":"idle"`)
}

func TestV2RewindCannotChangePendingWork(t *testing.T) {
	runtime := V2Runtime{
		path: filepath.Join(t.TempDir(), "journal.json"), changed: make(chan struct{}), failed: make(chan struct{}),
	}
	require.NoError(t, runtime.completeOpen("session/new", "", json.RawMessage(`{"sessionId":"active"}`), false, nil))
	for _, update := range []string{
		`{"sessionId":"active","update":{"sessionUpdate":"tool_call","toolCallId":"queued","status":"pending"}}`,
		`{"sessionId":"active","update":{"sessionUpdate":"tool_call_update","toolCallId":"paused","status":"paused"}}`,
		`{"sessionId":"active","update":{"sessionUpdate":"subagent_update","sessionId":"child","state":{"state":"idle","background":[]}}}`,
		`{"sessionId":"child","update":{"sessionUpdate":"subagent_update","sessionId":"nested","state":{"state":"running"}}}`,
		`{"sessionId":"active","update":{"sessionUpdate":"state_update","state":"idle","background":[{"type":"tool_call","toolCallId":"queued"},{"type":"tool_call","toolCallId":"paused"}]}}`,
	} {
		runtime.receive(json.RawMessage(update))
	}
	// Idle foreground and non-busy work still have records to preserve.
	require.False(t, runtime.journal.work.Busy())
	require.Len(t, runtime.journal.work.listed, 2)
	require.Equal(t, "child", runtime.subagents.snapshot()["nested"].ParentSessionID)

	history := func(query string) string {
		response := httptest.NewRecorder()
		runtime.messages(response, httptest.NewRequest("GET", "/messages?"+query, nil))
		return response.Body.String()
	}
	nativeBefore, browserBefore := history("format=history"), history("view=browser")
	require.Contains(t, browserBefore, `"state":"queued"`)
	require.Contains(t, browserBefore, `"state":"paused"`)
	diskBefore, err := os.ReadFile(runtime.path)
	require.NoError(t, err)
	childrenBefore := runtime.subagents.snapshot()
	for _, method := range []string{"_session/rewind", "_ccplant/workspace_rewind"} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest("POST", "/rpc", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{"sessionId":"active","cursorId":"cursor","checkpointId":"checkpoint","confirmed":true}}`))
		runtime.handleRPC(response, request)
		require.JSONEq(t, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"unsupported ACP v2 runtime method"}}`, response.Body.String())
	}
	require.Equal(t, nativeBefore, history("format=history"))
	require.Equal(t, browserBefore, history("view=browser"))
	require.Equal(t, childrenBefore, runtime.subagents.snapshot())
	require.Len(t, runtime.journal.work.listed, 2)
	diskAfter, err := os.ReadFile(runtime.path)
	require.NoError(t, err)
	require.Equal(t, diskBefore, diskAfter)
}
