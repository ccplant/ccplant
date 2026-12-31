package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

func writeHistoryFile(t *testing.T, updates ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.jsonl")
	lines := make([]string, len(updates))
	for i, update := range updates {
		lines[i] = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"old","update":` + update + `,"time":"2026-11-06T08:50:00Z"}}`
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func restoredBridge(t *testing.T, updates ...string) *Bridge {
	t.Helper()
	b := New(nil, "session", false, "", false)
	if len(updates) > 0 {
		if err := b.SetHistoryFile(writeHistoryFile(t, updates...)); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func parseUpdate(t *testing.T, raw string, replayed bool) acp.SessionUpdate {
	t.Helper()
	var update acp.SessionUpdate
	if err := json.Unmarshal([]byte(raw), &update); err != nil {
		t.Fatal(err)
	}
	update.Replayed = replayed
	return update
}

func emitAll(t *testing.T, b *Bridge, replayed bool, updates ...string) {
	t.Helper()
	for _, raw := range updates {
		b.emitUpdate(parseUpdate(t, raw, replayed))
	}
	b.flushChunkBuffer()
}

func historyKinds(t *testing.T, b *Bridge) []string {
	t.Helper()
	kinds := make([]string, len(b.history))
	for i, raw := range b.history {
		var msg struct {
			Params struct {
				Update struct {
					SessionUpdate string          `json:"sessionUpdate"`
					Content       json.RawMessage `json:"content"`
				} `json:"update"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		kinds[i] = msg.Params.Update.SessionUpdate
		if text := acp.ExtractTextContent(msg.Params.Update.Content); text != "" {
			kinds[i] += ":" + text
		}
	}
	return kinds
}

const (
	ad1aUser1          = `{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"今日の社会情勢を教えてください。"}}`
	ad1aAgentHead      = `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"最新の情報を確認するため、Web検索ツールを読"}}`
	ad1aUsage          = `{"sessionUpdate":"usage_update"}`
	ad1aAgentTail      = `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"み込みます。"}}`
	ad1aSearchCall     = `{"sessionUpdate":"tool_call","toolCallId":"toolu_01HXuncE2fgmPHbzdeRXti5R","kind":"fetch","title":"Web search","status":"pending","content":[]}`
	ad1aSearchTitle    = `{"sessionUpdate":"tool_call_update","toolCallId":"toolu_01HXuncE2fgmPHbzdeRXti5R","title":"Search \"主要ニュース 2026年11月6日\"","rawInput":{"query":"主要ニュース 2026年11月6日"}}`
	ad1aSearchDone     = `{"sessionUpdate":"tool_call_update","toolCallId":"toolu_01HXuncE2fgmPHbzdeRXti5R","status":"completed"}`
	ad1aAnswer1        = `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"2026年11月6日の主な動きを、検索結果をもとにまとめます。"}}`
	ad1aUser2          = `{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"レスポンスが早いですねw"}}`
	ad1aTerminalCall   = `{"sessionUpdate":"tool_call","toolCallId":"toolu_01AbCdEf4nxJdm","kind":"execute","title":"Terminal","status":"pending","content":[]}`
	ad1aTerminalTitle  = `{"sessionUpdate":"tool_call_update","toolCallId":"toolu_01AbCdEf4nxJdm","title":"ccplant client send-notification --title done"}`
	ad1aTerminalFailed = `{"sessionUpdate":"tool_call_update","toolCallId":"toolu_01AbCdEf4nxJdm","status":"failed"}`
	ad1aAnswer2        = `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"速かったのは、2つの検索を同時に走らせたからです。"}}`

	ad1aReplayAgent      = `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"最新の情報を確認するため、Web検索ツールを読み込みます。"}}`
	ad1aReplaySearch     = `{"sessionUpdate":"tool_call","toolCallId":"toolu_01HXuncE2fgmPHbzdeRXti5R","kind":"fetch","title":"Search \"主要ニュース 2026年11月6日\"","status":"pending","rawInput":{"query":"主要ニュース 2026年11月6日"},"content":[]}`
	ad1aReplaySearchDone = `{"sessionUpdate":"tool_call_update","toolCallId":"toolu_01HXuncE2fgmPHbzdeRXti5R","status":"completed","rawOutput":{"result":"..."}}`
	ad1aReplayTerminal   = `{"sessionUpdate":"tool_call","toolCallId":"toolu_01AbCdEf4nxJdm","kind":"execute","title":"ccplant client send-notification --title done","status":"pending","content":[]}`
	ad1aAvailableCmds    = `{"sessionUpdate":"available_commands_update","availableCommands":[]}`
)

var ad1aRestored = []string{
	ad1aUser1, ad1aAgentHead, ad1aUsage, ad1aAgentTail,
	ad1aSearchCall, ad1aSearchTitle, ad1aSearchDone, ad1aAnswer1,
	ad1aUser2, ad1aTerminalCall, ad1aTerminalTitle, ad1aTerminalFailed, ad1aAnswer2,
}

func TestSetHistoryFileRestoresRawMessages(t *testing.T) {
	b := restoredBridge(t, `{"sessionUpdate":"user_message_chunk"}`)
	if len(b.history) != 1 || len(b.userMessageIndices) != 1 {
		t.Fatalf("history=%d user messages=%d", len(b.history), len(b.userMessageIndices))
	}
}

func TestSetHistoryFileDropsLegacyPromptContextCancellationError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	history := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"hello"}}}}`,
		`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"acp session/prompt: context canceled"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}

	b := New(nil, "session", false, "", false)
	if err := b.SetHistoryFile(path); err != nil {
		t.Fatal(err)
	}
	if len(b.history) != 1 {
		t.Fatalf("restored history length = %d, want 1", len(b.history))
	}
	if b.UserPromptCount() != 1 {
		t.Fatalf("user prompt count = %d, want 1", b.UserPromptCount())
	}
}

func TestEmitUpdateDropsSessionLoadReplayWithDifferentShape(t *testing.T) {
	b := restoredBridge(t, ad1aRestored...)
	want := historyKinds(t, b)

	emitAll(t, b, true,
		ad1aUser1, ad1aReplayAgent, ad1aReplaySearch, ad1aReplaySearchDone, ad1aAnswer1,
		ad1aUser2, ad1aReplayTerminal, ad1aAnswer2,
	)

	if got := historyKinds(t, b); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("history after replay:\n%s\nwant restored history only:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if b.UserPromptCount() != 2 {
		t.Fatalf("user prompts=%d, want 2", b.UserPromptCount())
	}
}

func TestEmitUpdateKeepsNonTranscriptUpdatesDuringSessionLoad(t *testing.T) {
	b := restoredBridge(t, ad1aRestored...)

	emitAll(t, b, true, ad1aReplayAgent, ad1aAvailableCmds)

	kinds := historyKinds(t, b)
	if len(kinds) != len(ad1aRestored)+1 || kinds[len(kinds)-1] != "available_commands_update" {
		t.Fatalf("history=%v, want restored history plus available_commands_update", kinds)
	}
}

func TestEmitUpdateRecordsLiveOutputMatchingRestoredText(t *testing.T) {
	b := restoredBridge(t, ad1aRestored...)

	emitAll(t, b, true, ad1aReplayAgent, ad1aAnswer2)
	emitAll(t, b, false, `{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"もう一度"}}`, ad1aAnswer2)

	kinds := historyKinds(t, b)
	if len(kinds) != len(ad1aRestored)+2 {
		t.Fatalf("history=%d, want restored history plus the new prompt and its answer", len(kinds))
	}
	if kinds[len(kinds)-1] != "agent_message_chunk:速かったのは、2つの検索を同時に走らせたからです。" {
		t.Fatalf("last history entry=%q, want live answer", kinds[len(kinds)-1])
	}
}

func TestEmitUpdateDropsReplayDeliveredAfterNewPrompt(t *testing.T) {
	b := restoredBridge(t, ad1aRestored...)

	emitAll(t, b, false, `{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"続けて"}}`)
	emitAll(t, b, true, ad1aReplayAgent, ad1aReplaySearch)
	emitAll(t, b, false, `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"新しい回答"}}`)

	kinds := historyKinds(t, b)
	got := strings.Join(kinds[len(ad1aRestored):], "\n")
	if want := "user_message_chunk:続けて\nagent_message_chunk:新しい回答"; got != want {
		t.Fatalf("history after restored:\n%s\nwant:\n%s", got, want)
	}
}

func TestEmitUpdateRecordsReplayWithoutRestoredHistory(t *testing.T) {
	b := restoredBridge(t)

	emitAll(t, b, true, ad1aUser1, ad1aReplayAgent)

	if got := strings.Join(historyKinds(t, b), "\n"); got != "user_message_chunk:今日の社会情勢を教えてください。\nagent_message_chunk:最新の情報を確認するため、Web検索ツールを読み込みます。" {
		t.Fatalf("history=%s, want replay recorded", got)
	}
}

func TestEmitUpdateRestoresIdentifiedPlanOperations(t *testing.T) {
	const initial = `{"sessionUpdate":"plan_update","plan":{"type":"items","planId":"checklist","entries":[]}}`
	const revision = `{"sessionUpdate":"plan_update","plan":{"type":"markdown","planId":"checklist","content":"## Revised","path":"/workspace/PLAN.md"}}`
	const removal = `{"sessionUpdate":"plan_removed","planId":"checklist"}`
	b := restoredBridge(t, initial, revision, removal)

	emitAll(t, b, true, initial, revision)
	emitAll(t, b, false, revision, removal)

	want := []string{initial, revision, removal, revision, removal}
	if len(b.history) != len(want) {
		t.Fatalf("history length = %d, want %d", len(b.history), len(want))
	}
	for index, raw := range b.history {
		var notification struct {
			Params struct {
				Update json.RawMessage `json:"update"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &notification); err != nil {
			t.Fatal(err)
		}
		var got, expected acp.SessionUpdate
		if err := json.Unmarshal(notification.Params.Update, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(want[index]), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, expected) {
			t.Fatalf("history update %d = %s, want %s", index, notification.Params.Update, want[index])
		}
	}
}

func TestSessionEventsSurviveBroadcastAndHistoryRestore(t *testing.T) {
	updates := []string{
		`{"sessionUpdate":"compaction_update","compactionId":"context","status":"in_progress","summary":[{"type":"text","text":"Retained"}],"_meta":{"adapter":true}}`,
		`{"sessionUpdate":"compaction_summary_chunk","compactionId":"context","content":{"type":"text","text":" context"}}`,
		`{"sessionUpdate":"compaction_update","compactionId":"context","status":"completed","error":null}`,
		`{"sessionUpdate":"notice","severity":"warning","title":"Quota warning","description":"Running low","action":{"label":"Usage","url":"https://example.org"},"futureField":{"value":9007199254740993}}`,
	}
	path := filepath.Join(t.TempDir(), "history.jsonl")
	live := New(nil, "session", false, "", false)
	if err := live.SetHistoryFile(path); err != nil {
		t.Fatal(err)
	}
	emitAll(t, live, false, updates...)

	restored := New(nil, "session", false, "", false)
	if err := restored.SetHistoryFile(path); err != nil {
		t.Fatal(err)
	}
	emitAll(t, restored, true, updates...)
	if !reflect.DeepEqual(live.history, restored.history) || len(restored.history) != len(updates) {
		t.Fatalf("unexpected restored history: %q", restored.history)
	}
	for i, raw := range restored.history {
		var msg struct {
			Params struct {
				Update json.RawMessage `json:"update"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		if string(msg.Params.Update) != updates[i] {
			t.Fatalf("update %d = %s, want %s", i, msg.Params.Update, updates[i])
		}
	}
}

func TestReplayRecoversLegacyCompactionWithoutID(t *testing.T) {
	b := restoredBridge(t, `{"sessionUpdate":"compaction_update","status":"completed"}`)

	emitAll(t, b, true, `{"sessionUpdate":"compaction_update","compactionId":"recovered","status":"completed"}`)
	if len(b.history) != 2 || !strings.Contains(string(b.history[1]), `"compactionId":"recovered"`) {
		t.Fatalf("replayed compaction was not restored: %q", b.history)
	}
}

func TestConfigOptionsRetainBooleanAndRecommendationInHistory(t *testing.T) {
	const update = `{"sessionUpdate":"config_option_update","configOptions":[{"id":"feature","type":"boolean","currentValue":false,"default":true,"_meta":{"jetbrains":{"air":{"recommendedValue":false}},"unknown":{"version":2}}},{"id":"model","type":"select","currentValue":"default","recommendedValue":"fast"}]}`
	path := filepath.Join(t.TempDir(), "history.jsonl")
	live := New(nil, "session", false, "", false)
	if err := live.SetHistoryFile(path); err != nil {
		t.Fatal(err)
	}
	emitAll(t, live, false, update)
	restored := New(nil, "session", false, "", false)
	if err := restored.SetHistoryFile(path); err != nil {
		t.Fatal(err)
	}
	if len(restored.history) != 1 {
		t.Fatalf("expected one restored config update, got %d", len(restored.history))
	}
	var event struct {
		Params struct {
			Update json.RawMessage `json:"update"`
		} `json:"params"`
	}
	if err := json.Unmarshal(restored.history[0], &event); err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(event.Params.Update, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(update), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("restored config update = %s, want %s", event.Params.Update, update)
	}
}

func TestHistoryRecoveryKeepsNextEventAfterUnterminatedTail(t *testing.T) {
	large := `{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("x", 256*1024) + `"}`
	for _, tc := range []struct {
		name, tail string
		want       int
	}{
		{"complete", large, 1},
		{"interrupted", large + "\n" + `{"result":`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "history.jsonl")
			if err := os.WriteFile(path, []byte(tc.tail), 0600); err != nil {
				t.Fatal(err)
			}
			b := restoredBridge(t)
			if err := b.SetHistoryFile(path); err != nil {
				t.Fatal(err)
			}
			if len(b.history) != tc.want || string(b.history[0]) != large {
				t.Fatal("lost large event on recovery")
			}
			b.broadcast(jsonRPCMsg{JSONRPC: "2.0", Method: "after-recovery"})
			next := restoredBridge(t)
			if err := next.SetHistoryFile(path); err != nil {
				t.Fatal(err)
			}
			if len(next.history) != tc.want+1 || !strings.Contains(string(next.history[tc.want]), "after-recovery") {
				t.Fatal("first new event was merged into the interrupted line")
			}
		})
	}
}
