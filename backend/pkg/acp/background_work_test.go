package acp

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

func observeWork(t *testing.T, model *V2Background, raw string) []BackgroundWorkEvent {
	t.Helper()
	var update WireV2[SessionUpdateV2Fields]
	if err := json.Unmarshal([]byte(raw), &update); err != nil {
		t.Fatal(err)
	}
	if _, err := update.Decode(); err != nil {
		t.Fatalf("transport rejected update before projection: %v", err)
	}
	return model.Observe(SessionUpdateV2Params{SessionID: "root", Update: update})
}

func TestV2BackgroundSeparatesForegroundAndWorkOutcomes(t *testing.T) {
	work := V2Background{SessionID: "root"}
	observeWork(t, &work, `{"sessionUpdate":"tool_call_update","toolCallId":"job","status":"in_progress","title":"Watcher","capabilities":{"cancel":{}}}`)
	observeWork(t, &work, `{"sessionUpdate":"terminal_update","terminalId":"job","command":"server","output":{"data":"c3RhcnRpbmc="}}`)
	observeWork(t, &work, `{"sessionUpdate":"state_update","state":"running","background":[]}`)
	idle := `{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn","background":[{"type":"tool_call","toolCallId":"job"},{"type":"terminal","terminalId":"job"}]}`
	events := observeWork(t, &work, idle)
	if len(events) != 3 || events[0].StopReason != "end_turn" || !events[1].CanStop ||
		events[2].Summary == nil || *events[2].Summary != "starting" || !work.Busy() {
		t.Fatalf("foreground completion with live work: %#v", events)
	}
	if events := observeWork(t, &work, idle); len(events) != 0 {
		t.Fatalf("repeated idle re-issued outcomes: %#v", events)
	}
	events = observeWork(t, &work, `{"sessionUpdate":"tool_call_update","toolCallId":"job","content":[{"type":"content","content":{"type":"text","text":"Scan complete"}}]}`)
	if len(events) != 1 || events[0].Summary == nil || *events[0].Summary != "Scan complete" {
		t.Fatalf("background progress: %#v", events)
	}
	events = observeWork(t, &work, `{"sessionUpdate":"terminal_update","terminalId":"job","exitStatus":{"exitCode":3}}`)
	if len(events) != 1 || events[0].State != "failed" || events[0].CanStop || events[0].Type != "terminal" {
		t.Fatalf("exit outcome: %#v", events)
	}
	events = observeWork(t, &work, `{"sessionUpdate":"tool_call_update","toolCallId":"job","status":"cancelled"}`)
	if len(events) != 1 || events[0].State != "cancelled" || events[0].StopReason != "" {
		t.Fatalf("tool outcome: %#v", events)
	}
	events = observeWork(t, &work, `{"sessionUpdate":"state_update","state":"idle","background":[]}`)
	if len(events) != 0 || work.Busy() {
		t.Fatalf("empty snapshot changed terminal history: %#v", events)
	}
	observeWork(t, &work, `{"sessionUpdate":"terminal_output_chunk","terminalId":"job","data":"4oI="}`)
	events = observeWork(t, &work, `{"sessionUpdate":"terminal_output_chunk","terminalId":"job","data":"rA=="}`)
	if len(events) != 1 || events[0].State != "failed" || events[0].Summary == nil ||
		*events[0].Summary != "starting€" || work.Busy() {
		t.Fatalf("late output changed terminal activity or lost a split codepoint: %#v", events)
	}
}

func TestV2BackgroundSuspendAndResume(t *testing.T) {
	work := V2Background{SessionID: "root"}
	observeWork(t, &work, `{"sessionUpdate":"tool_call_update","toolCallId":"job","status":"paused","capabilities":{"cancel":{}}}`)
	list := `{"sessionUpdate":"state_update","state":"idle","stopReason":"cancelled","background":[{"type":"tool_call","toolCallId":"job"}]}`
	events := observeWork(t, &work, list)
	if len(events) != 2 || events[0].StopReason != "" || events[1].State != "paused" || work.Busy() {
		t.Fatalf("paused work or previous stop reason was incorrectly restored: %#v", events)
	}
	events = observeWork(t, &work, `{"sessionUpdate":"state_update","state":"idle","background":null}`)
	if len(events) != 1 || events[0].State != "unconfirmed" || events[0].CanStop {
		t.Fatalf("unknown background snapshot: %#v", events)
	}
	observeWork(t, &work, list)
	events = work.Suspend()
	if len(events) != 1 || events[0].State != "suspended" || work.Busy() {
		t.Fatalf("suspend: %#v", events)
	}
	if _, _, err := work.PrepareCancel("tool_call", "job"); err == nil {
		t.Fatal("suspended work remained cancellable")
	}
	observeWork(t, &work, `{"sessionUpdate":"tool_call_update","toolCallId":"job","status":"in_progress","capabilities":{"cancel":{}}}`)
	events = observeWork(t, &work, list)
	if len(events) != 2 || events[0].StopReason != "" || !events[1].CanStop || !work.Busy() {
		t.Fatalf("resume: %#v", events)
	}
	events = observeWork(t, &work, `{"sessionUpdate":"state_update","state":"requires_action","background":[]}`)
	if len(events) != 2 || events[1].State != "unconfirmed" || !work.Busy() {
		t.Fatalf("transfer to foreground: %#v", events)
	}
}

func TestV2BackgroundChildAndUnknownWork(t *testing.T) {
	work := V2Background{SessionID: "root"}
	observeWork(t, &work, `{"sessionUpdate":"subagent_update","sessionId":"child","state":{"state":"idle","background":[{"type":"future"}]},"capabilities":{"cancel":{}}}`)
	events := observeWork(t, &work, `{"sessionUpdate":"state_update","state":"idle","background":[{"type":"subagent","sessionId":"child"},{"type":"future","extension":{"id":"x"}}]}`)
	if len(events) != 3 || events[1].State != "running" || !events[1].CanStop || events[2].CanStop || !work.Busy() {
		t.Fatalf("child's own background work and opaque work: %#v", events)
	}
	events = observeWork(t, &work, `{"sessionUpdate":"subagent_update","sessionId":"child","state":{"state":"idle","stopReason":"error","background":[]}}`)
	if len(events) != 1 || events[0].State != "failed" {
		t.Fatalf("background child failure: %#v", events)
	}
}

func TestV2BackgroundCancellationUsesEntityRPC(t *testing.T) {
	work := V2Background{SessionID: "root"}
	observeWork(t, &work, `{"sessionUpdate":"tool_call_update","toolCallId":"job","capabilities":{"cancel":{}}}`)
	observeWork(t, &work, `{"sessionUpdate":"state_update","state":"idle","background":[{"type":"tool_call","toolCallId":"job"}]}`)
	call, finish, err := work.PrepareCancel("tool_call", "job")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := work.PrepareCancel("tool_call", "job"); err == nil {
		t.Fatal("accepted duplicate cancellation")
	}
	// A journal transaction can advance while the RPC is in flight.
	work = work.Clone()
	finish(&work, false)
	if _, _, err := work.PrepareCancel("tool_call", "job"); err != nil {
		t.Fatalf("failed dispatch did not release the reservation: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	agentOut, toClient := io.Pipe()
	fromClient, agentIn := io.Pipe()
	t.Cleanup(func() {
		_ = agentOut.Close()
		_ = toClient.Close()
		_ = fromClient.Close()
		_ = agentIn.Close()
	})
	rpc := jsonrpc.New(agentOut, agentIn, false)
	go func() { _ = rpc.Listen(ctx) }()
	request := make(chan jsonrpc.Message, 1)
	go func() {
		var msg jsonrpc.Message
		if json.NewDecoder(fromClient).Decode(&msg) == nil {
			request <- msg
			_ = json.NewEncoder(toClient).Encode(jsonrpc.Message{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage("{}")})
		}
	}()
	if _, err := call.Send(ctx, rpc); err != nil {
		t.Fatal(err)
	}
	msg := <-request
	var params map[string]string
	if json.Unmarshal(msg.Params, &params) != nil || msg.Method != "tool_call/cancel" ||
		params["sessionId"] != "root" || params["toolCallId"] != "job" || !work.Busy() {
		t.Fatalf("unexpected cancellation request or premature completion: %#v", msg)
	}
}
