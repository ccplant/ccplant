package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

const (
	completionTestID   = "ea9ef1fb-049c-459b-9608-bf96b5eacdc6"
	completionTestBody = `{"request_id":"` + completionTestID + `","content":"Scheduled session finished"}`
)

func getCompletionStatus(t *testing.T, s *Server, query string) map[string]string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.echo.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status"+query, nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var status map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
	return status
}

func TestInitialOutcomeUsesOnlyFirstPromptAndSurvivesRestore(t *testing.T) {
	const meta = `{"jetbrains":{"air":{"version":1,"sessionFailure":{"id":"x","revision":1,"severity":"error","title":"sensitive"}}}}`
	for _, test := range []struct {
		name, id string
		stop     acp.StopReason
		meta     json.RawMessage
		err      error
		want     string
	}{
		{"done", "1", acp.StopReasonEndTurn, nil, nil, "completed"},
		{"refused", "1", acp.StopReasonRefusal, nil, nil, "failed"},
		{"truncated", "1", acp.StopReasonMaxTokens, nil, nil, "failed"},
		{"limited", "1", acp.StopReasonMaxTurnRequests, nil, nil, "failed"},
		{"missing reason", "1", "", nil, nil, "failed"},
		{"failure extension", "1", acp.StopReasonEndTurn, json.RawMessage(meta), nil, "failed"},
		{"rpc error", "1", "", nil, errors.New("sensitive"), "failed"},
		{"agent cancelled", "1", acp.StopReasonCancelled, nil, nil, "cancelled"},
		{"context cancelled", "1", "", nil, context.Canceled, "cancelled"},
		{"other prompt", "2", acp.StopReasonEndTurn, nil, nil, "interrupted"},
		{"string id", `"1"`, acp.StopReasonEndTurn, nil, nil, "interrupted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("AGENTAPI_AGENT_TYPE", "example-acp")
			b := New(nil, "session-1", false, "", false)
			path := filepath.Join(t.TempDir(), "history.jsonl")
			require.NoError(t, b.SetHistoryFile(path))
			s := NewServer(b, false)
			s.SetNewConversation(true)
			require.Equal(t, map[string]string{
				"status": "stable", "conversation": "unprompted", "agent_type": "example-acp",
			}, getCompletionStatus(t, s, ""))
			require.Equal(t, "pending", getCompletionStatus(t, s, "?completion=1")["initial_outcome"])
			b.setPromptRunning(true)
			b.broadcast(userPromptUpdate(t, "sensitive"))
			b.emitUpdate(acp.SessionUpdate{Kind: acp.SessionUpdateKindAgentMessageChunk, Content: json.RawMessage(`{"type":"text","text":"sensitive"}`)})
			require.Equal(t, "pending", getCompletionStatus(t, s, "?completion=1")["initial_outcome"])
			b.finishPrompt(json.RawMessage(test.id), acp.PromptResult{StopReason: test.stop, Meta: test.meta}, test.err)
			check := func(s *Server) {
				t.Helper()
				normal := getCompletionStatus(t, s, "")
				require.NotContains(t, normal, "initial_outcome")
				require.NotContains(t, normal, "completion_delivery")
				normal["initial_outcome"] = test.want
				normal["completion_delivery"] = "v1"
				require.Equal(t, normal, getCompletionStatus(t, s, "?completion=1"))
			}
			check(s)
			b.setPromptRunning(true)
			b.broadcast(userPromptUpdate(t, "second prompt"))
			b.finishPrompt(json.RawMessage("1"), acp.PromptResult{StopReason: acp.StopReasonEndTurn}, nil)
			check(s)
			restored := New(nil, "session-1", false, "", false)
			require.NoError(t, restored.SetHistoryFile(path))
			check(NewServer(restored, false))
		})
	}
}

func TestInitialOutcomeDoesNotAssumeIdleMeansCompleted(t *testing.T) {
	b := restoredBridge(t, ad1aUser1, ad1aAgentHead)
	s := NewServer(b, false)
	status := getCompletionStatus(t, s, "?completion=1")
	require.Equal(t, "stable", status["status"])
	require.Equal(t, "interrupted", status["initial_outcome"])
	b.broadcast(userPromptUpdate(t, "new prompt"))
	b.finishPrompt(json.RawMessage("1"), acp.PromptResult{StopReason: acp.StopReasonEndTurn}, nil)
	require.Equal(t, "interrupted", getCompletionStatus(t, s, "?completion=1")["initial_outcome"])
}

func postCompletion(s *Server, body string) int {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/session-completion", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	s.echo.ServeHTTP(rec, req)
	return rec.Code
}

func TestCompletionRejectsBusyAndInteractiveSessions(t *testing.T) {
	for name, prepare := range map[string]func(*Bridge){
		"running": func(b *Bridge) { b.setPromptRunning(true) },
		"concurrent ordinary prompts": func(b *Bridge) {
			b.setPromptRunning(true)
			b.setPromptRunning(true)
			b.setPromptRunning(false)
		},
		"error": func(b *Bridge) { b.setStatus("error") },
		"async": func(b *Bridge) {
			b.emitUpdate(acp.SessionUpdate{Kind: acp.SessionUpdateKindAsyncTaskSpawned, AsyncTaskId: "task"})
		},
		"subagent": func(b *Bridge) {
			b.backgroundSubagents["child"] = struct{}{}
			b.updateActivityStatusLocked()
		},
		"permission":     func(b *Bridge) { b.pendingPermissions[1] = pendingPermission{} },
		"elicitation":    func(b *Bridge) { b.elicitations["id"] = &pendingElicitation{} },
		"authentication": func(b *Bridge) { b.gateway.Status = "submitting" },
	} {
		t.Run(name, func(t *testing.T) {
			b := New(nil, "session", false, "", false)
			prepare(b)
			status := b.Status()
			require.Equal(t, http.StatusConflict, postCompletion(NewServer(b, false), completionTestBody))
			require.Equal(t, status, b.Status())
			require.Zero(t, b.UserPromptCount())
		})
	}
}

func TestCompletionRejectsInvalidPayloadAndReservedClientID(t *testing.T) {
	b := New(nil, "session", false, "", false)
	s := NewServer(b, false)
	for _, body := range []string{
		`{}`, completionTestBody + `{}`,
		strings.Replace(completionTestBody, completionTestID, "invalid", 1),
		strings.Replace(completionTestBody, "Scheduled session finished", "  ", 1),
		strings.Replace(completionTestBody, "Scheduled session finished", strings.Repeat("a", 16<<10), 1),
		strings.TrimSuffix(completionTestBody, "}") + `,"on_completion":{"target_session_id":"other"}}`,
	} {
		require.Equal(t, http.StatusBadRequest, postCompletion(s, body))
	}
	req := httptest.NewRequest(http.MethodPost, "/rpc", strings.NewReader(
		`{"jsonrpc":"2.0","id":"ccplant-completion:`+completionTestID+`","method":"session/prompt","params":{"prompt":[{"type":"text","text":"spoof"}]}}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.echo.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, b.Messages())
}

func TestCompletionDispatchDeduplicatesLivePendingAndRestored(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	clientPipe, agent := net.Pipe()
	require.NoError(t, agent.SetDeadline(time.Now().Add(5*time.Second)))
	client := acp.NewClient(clientPipe, clientPipe, false)
	listenDone := make(chan struct{})
	go func() {
		defer close(listenDone)
		_ = client.Listen(ctx)
	}()
	defer func() {
		_ = agent.Close()
		_ = clientPipe.Close()
		<-listenDone
	}()
	decoder, encoder := json.NewDecoder(agent), json.NewEncoder(agent)
	setup := make(chan error, 1)
	go func() { setup <- client.NewSession(ctx, "/tmp", nil) }()
	var create rpcEnvelope
	require.NoError(t, decoder.Decode(&create))
	require.Equal(t, "session/new", create.Method)
	require.NoError(t, encoder.Encode(rpcEnvelope{JSONRPC: "2.0", ID: create.ID, Result: json.RawMessage(`{"sessionId":"dest"}`)}))
	require.NoError(t, <-setup)

	path := filepath.Join(t.TempDir(), "history.jsonl")
	b := New(client, "dest", false, "", false)
	require.NoError(t, b.SetHistoryFile(path))
	go b.Run(ctx)
	<-b.Ready()
	defer func() {
		cancel()
		<-b.runDone
	}()
	s := NewServer(b, false)
	// A normal user prompt takes priority. A rejected completion must be
	// eligible for a later retry and must not cancel the original turn.
	user := httptest.NewRequest(http.MethodPost, "/rpc", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"prompt":[{"type":"text","text":"work"}]}}`))
	user.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.echo.ServeHTTP(rec, user)
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.Equal(t, http.StatusConflict, postCompletion(s, completionTestBody))
	var ordinary rpcEnvelope
	require.NoError(t, decoder.Decode(&ordinary))
	require.Equal(t, "session/prompt", ordinary.Method)
	require.NoError(t, encoder.Encode(rpcEnvelope{JSONRPC: "2.0", ID: ordinary.ID, Result: json.RawMessage(`{"stopReason":"end_turn"}`)}))
	require.Eventually(t, func() bool { return b.Status() == "stable" }, time.Second, time.Millisecond)
	require.Equal(t, "completed", getCompletionStatus(t, s, "?completion=1")["initial_outcome"])

	var wg sync.WaitGroup
	codes := make(chan int, 12)
	for range cap(codes) {
		wg.Go(func() { codes <- postCompletion(s, completionTestBody) })
	}
	wg.Wait()
	close(codes)
	accepted := 0
	for status := range codes {
		if status == http.StatusAccepted {
			accepted++
		} else {
			require.Equal(t, http.StatusOK, status)
		}
	}
	require.Equal(t, 1, accepted)
	require.Equal(t, "running", b.Status())
	require.Len(t, b.Messages(), 1)
	require.Equal(t, http.StatusConflict, postCompletion(s, strings.Replace(completionTestBody, "ea9ef1fb", "aa9ef1fb", 1)))
	checkRestored := func() {
		t.Helper()
		restored := New(nil, "dest", false, "", false)
		require.NoError(t, restored.SetHistoryFile(path))
		require.Equal(t, http.StatusOK, postCompletion(NewServer(restored, false), completionTestBody))
		require.Equal(t, 2, restored.UserPromptCount())
		require.Equal(t, "completed", restored.initialOutcome)
	}
	checkRestored()
	var prompt rpcEnvelope
	require.NoError(t, decoder.Decode(&prompt))
	require.Equal(t, "session/prompt", prompt.Method)
	require.JSONEq(t, `{"sessionId":"dest","prompt":[{"type":"text","text":"Scheduled session finished"}]}`, string(prompt.Params))
	require.NoError(t, encoder.Encode(rpcEnvelope{JSONRPC: "2.0", ID: prompt.ID, Result: json.RawMessage(`{"stopReason":"end_turn"}`)}))
	require.Eventually(t, func() bool { return b.Status() == "stable" }, time.Second, time.Millisecond)
	require.Equal(t, http.StatusOK, postCompletion(s, completionTestBody))
	require.Len(t, b.Messages(), 2)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":"ccplant-completion:`+completionTestID+`","result":{"stopReason":"end_turn"}}`, string(b.Messages()[1]))
	checkRestored()
	require.NoError(t, os.WriteFile(path, b.Messages()[1], 0o600))
	restored := New(nil, "dest", false, "", false)
	require.NoError(t, restored.SetHistoryFile(path))
	require.Equal(t, http.StatusOK, postCompletion(NewServer(restored, false), completionTestBody))
}

func TestCompletionDoesNotDispatchWhenHistoryCannotBeSaved(t *testing.T) {
	b := New(acp.NewClient(strings.NewReader(""), nil, false), "session", false, "", false)
	b.historyFile = t.TempDir()
	s := NewServer(b, false)
	for range 2 {
		require.Equal(t, http.StatusServiceUnavailable, postCompletion(s, completionTestBody))
		require.Equal(t, "stable", b.Status())
		require.Empty(t, b.Messages())
	}
}

func TestCompletionFileRestoresOutcomeAndReceiptsWithoutTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", ".acp-session-id.completion.json")
	b := New(nil, "adapter-1", false, "", false)
	require.NoError(t, b.SetCompletionFile(path, "public-session"))
	require.NoFileExists(t, path)
	b.broadcast(userPromptUpdate(t, "private user message"))
	require.Equal(t, "pending", b.initialOutcome)
	restart := func() *Bridge {
		t.Helper()
		next := New(nil, "adapter-2", false, "", false)
		require.NoError(t, next.SetCompletionFile(path, "public-session"))
		require.Empty(t, next.Messages())
		require.Zero(t, next.UserPromptCount())
		return next
	}
	require.Equal(t, "interrupted", restart().initialOutcome)
	b.emitUpdate(acp.SessionUpdate{Kind: acp.SessionUpdateKindAgentMessageChunk, Content: json.RawMessage(`{"type":"text","text":"private answer"}`)})
	b.finishPrompt(json.RawMessage("1"), acp.PromptResult{StopReason: acp.StopReasonEndTurn}, nil)
	require.Equal(t, "completed", restart().initialOutcome)

	marker := userPromptUpdate(t, "private summary")
	params := marker.Params.(sessionUpdateParams)
	params.CompletionID = completionTestID
	marker.Params = params
	require.NoError(t, b.broadcastMessage(marker))
	restored := restart()
	require.Equal(t, "completed", restored.initialOutcome)
	require.Equal(t, http.StatusOK, postCompletion(NewServer(restored, false), completionTestBody))
	require.Empty(t, restored.Messages())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.JSONEq(t, `{"session_id":"public-session","initial_outcome":"completed","received":{"`+completionTestID+`":{}}}`, string(data))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1)

	other := New(nil, "adapter-1", false, "", false)
	require.NoError(t, other.SetCompletionFile(path, "another-session"))
	require.Equal(t, "pending", other.initialOutcome)
	require.Empty(t, other.completionIDs)
}

func TestCompletionFileRejectsUnsafeOrCorruptState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".acp-session-id.completion.json")
	b := New(nil, "session", false, "", false)
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "outside"), path))
	require.Error(t, b.SetCompletionFile(path, ""))
	require.NoError(t, os.Remove(path))
	for _, malformed := range []string{
		`{`, `{"session_id":"session","initial_outcome":"sensitive text"}`,
		`{"session_id":"session","initial_outcome":"completed","received":{"malformed":{}}}`,
	} {
		require.NoError(t, os.WriteFile(path, []byte(malformed), 0600))
		require.Error(t, b.SetCompletionFile(path, ""))
	}
	require.NoError(t, os.Remove(path))
	require.NoError(t, b.SetCompletionFile(path, ""))
	b.finishPrompt(json.RawMessage("1"), acp.PromptResult{}, errors.New("private error"))
	restored := New(nil, "session", false, "", false)
	require.NoError(t, restored.SetCompletionFile(path, ""))
	require.Equal(t, "failed", restored.initialOutcome)
	require.NoError(t, os.Chmod(path, 0644))
	require.Error(t, restored.SetCompletionFile(path, ""))
}

func TestCompletionFailedReceiptWriteDoesNotMarkDelivered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	b := New(acp.NewClient(strings.NewReader(""), nil, false), "session", false, "", false)
	require.NoError(t, b.SetCompletionFile(path, ""))
	require.NoError(t, os.Mkdir(path, 0700))
	s := NewServer(b, false)
	for range 2 {
		require.Equal(t, http.StatusServiceUnavailable, postCompletion(s, completionTestBody))
		require.Empty(t, b.completionIDs)
		require.Empty(t, b.Messages())
		require.Equal(t, "stable", b.Status())
	}
}
