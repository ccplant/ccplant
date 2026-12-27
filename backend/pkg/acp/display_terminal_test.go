package acp

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/internal/terminaltext"
)

func applyDisplayFixture(t *testing.T, projection *DisplayTerminalProjection, owner, update string) *DisplayTerminalUpdate {
	t.Helper()
	var wire SessionUpdateV2Params
	if err := json.Unmarshal([]byte(`{"sessionId":"`+owner+`","update":`+update+`}`), &wire); err != nil {
		t.Fatal(err)
	}
	return projection.Apply(wire)
}

func terminalChunk(id, data string) string {
	return `{"sessionUpdate":"terminal_output_chunk","terminalId":"` + id + `","data":"` +
		base64.StdEncoding.EncodeToString([]byte(data)) + `"}`
}

func TestV2DisplayTerminalLifecycleAndReplay(t *testing.T) {
	projection := NewDisplayTerminalProjection("session")
	replayed := NewDisplayTerminalProjection("session")
	var events []DisplayTerminalUpdate
	apply := func(update string) *DisplayTerminalUpdate {
		got := applyDisplayFixture(t, projection, "session", update)
		rebuilt := applyDisplayFixture(t, replayed, "session", update)
		if !reflect.DeepEqual(got, rebuilt) {
			t.Fatalf("replay diverged for %s", update)
		}
		if got != nil {
			events = append(events, *got)
		}
		return got
	}
	if applyDisplayFixture(t, projection, "", terminalChunk("one", "unowned")) != nil ||
		applyDisplayFixture(t, projection, "other", terminalChunk("one", "foreign")) != nil ||
		projection.Dispose("other") != nil {
		t.Fatal("published a terminal event without session ownership")
	}

	if apply(`{"sessionUpdate":"terminal_output_chunk","terminalId":"invalid","data":"%%%"}`) != nil ||
		apply(`{"sessionUpdate":"terminal_output_chunk","terminalId":"invalid","data":null}`) != nil ||
		apply(`{"sessionUpdate":"terminal_output_chunk","terminalId":"invalid","data":[97]}`) != nil {
		t.Fatal("accepted a terminal chunk without valid base64 bytes")
	}

	apply(terminalChunk("one", "initial"))
	apply(`{"sessionUpdate":"tool_call","toolCallId":"one","content":[{"type":"terminal","terminalId":"two"}]}`)
	apply(`{"sessionUpdate":"tool_call_content_chunk","toolCallId":"one","content":{"type":"terminal","terminalId":"one"}}`)
	apply(`{"sessionUpdate":"terminal_update","terminalId":"one","command":"printf \u001b[31msafe","cwd":"/work","size":{"cols":80,"rows":24}}`)
	apply(`{"sessionUpdate":"tool_call_update","toolCallId":"one","status":"completed"}`)
	apply(terminalChunk("one", "\x1b]52;clipboard"))
	apply(terminalChunk("one", "\x07 \xe2\x82"))
	if output := apply(terminalChunk("one", "\xac\x9dunsafe\x07")).Terminal.Data; output != "€" {
		t.Fatalf("sanitized output = %q", output)
	}
	replacement := apply(`{"sessionUpdate":"terminal_update","terminalId":"one","output":{"data":"cmVwbGFjZWQ="},"exitStatus":{"exitCode":7}}`)
	if !replacement.Terminal.Reset || replacement.Terminal.Data != "replaced" || !replacement.Terminal.Exited {
		t.Fatalf("invalid replacement: %+v", replacement.Terminal)
	}
	full := apply(terminalChunk("one", strings.Repeat("a", terminaltext.MaxOutputBytes)))
	if len(full.Terminal.Data) != terminaltext.MaxOutputBytes-len("replaced") || !full.Terminal.Truncated ||
		apply(terminalChunk("one", "dropped")) != nil {
		t.Fatal("terminal output did not reset its budget and enforce its byte limit")
	}

	apply(`{"sessionUpdate":"terminal_update","terminalId":"one","command":null,"output":null,"size":null}`)
	terminal := apply(terminalChunk("one", "after exit")).Terminal
	if terminal.Data != "after exit" || terminal.Command != "" || terminal.Cwd != "/work" ||
		terminal.Size != nil || terminal.Truncated || terminal.ExitCode == nil || *terminal.ExitCode != 7 {
		t.Fatal("metadata or output patch did not preserve omitted fields and clear null fields")
	}
	if refs := projection.refs["one"]; !reflect.DeepEqual(refs, []string{"two", "one"}) {
		t.Fatalf("tool references = %v", refs)
	}
	apply(`{"sessionUpdate":"tool_call_update","toolCallId":"one","content":[{"type":"terminal","terminalId":"one"}]}`)
	apply(`{"sessionUpdate":"tool_call_update","toolCallId":"different","content":[{"type":"terminal","terminalId":"two"}]}`)
	apply(`{"sessionUpdate":"tool_call_update","toolCallId":"different","content":null}`)
	if len(projection.refs["different"]) != 0 {
		t.Fatal("cleared tool binding remains")
	}

	disposed := projection.Dispose("session")
	if len(disposed) != 2 || !disposed[0].Terminal.Disposed ||
		!disposed[1].Terminal.Disposed || *disposed[0].Terminal.ExitCode != 7 {
		t.Fatalf("unexpected disposal: %+v", disposed)
	}
	if !reflect.DeepEqual(disposed, replayed.Dispose("session")) ||
		projection.Dispose("session") != nil ||
		applyDisplayFixture(t, projection, "session", terminalChunk("one", "resurrected")) != nil ||
		applyDisplayFixture(t, projection, "session", terminalChunk("three", "resurrected")) != nil {
		t.Fatal("disposal was non-idempotent, diverged on replay or allowed output")
	}
	projection.Reopen("session")
	if applyDisplayFixture(t, projection, "session", terminalChunk("one", "resurrected")) != nil ||
		applyDisplayFixture(t, projection, "session", terminalChunk("three", "new terminal")) == nil {
		t.Fatal("reopened session did not reserve disposed terminal identities")
	}

	data, err := json.Marshal(append(events, disposed...))
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"unowned", "foreign", "clipboard", "unsafe", "dropped", "resurrected", `\u001b`} {
		if strings.Contains(string(data), hidden) {
			t.Errorf("terminal projection includes %q", hidden)
		}
	}
}

func TestV2DisplayTerminalReplayResumesParser(t *testing.T) {
	owner := "session"
	projection := NewDisplayTerminalProjection(owner)
	history := []string{
		terminalChunk("one", "first\x1b]52;"),
		terminalChunk("one", "hidden\x07 \xe2\x82"),
	}
	for _, update := range history {
		applyDisplayFixture(t, projection, owner, update)
	}
	live := applyDisplayFixture(t, projection, owner, terminalChunk("one", "\xac"))
	if live == nil || live.Terminal.Data != "€" || live.Terminal.Revision != 3 {
		t.Fatalf("unexpected terminal continuation: %+v", live)
	}
}
