package bridge

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

func TestPendingPermissionSurvivesSubscription(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b := New(nil, "session", false, "", false)
	b.serverCtx = ctx
	selected := make(chan string, 1)
	b.handlePermissionRequest(acp.PermissionRequest{
		Context: ctx,
		Params:  acp.RequestPermissionParams{SessionId: "session"},
		Reply: func(option string) error {
			selected <- option
			return nil
		},
	})

	_, _, first, history, _, disconnect := b.SubscribeFrom(-1)
	if len(history) != 0 {
		t.Fatal("permission request appeared in transcript")
	}
	readSnapshot := func(snapshots <-chan []jsonRPCMsg) []jsonRPCMsg {
		t.Helper()
		select {
		case snapshot := <-snapshots:
			return snapshot
		case <-ctx.Done():
			t.Fatal("timed out waiting for permission state")
			return nil
		}
	}
	initial := readSnapshot(first)
	if len(initial) != 1 {
		t.Fatalf("initial pending requests = %d, want 1", len(initial))
	}
	disconnect()

	_, _, reconnected, _, _, closeReconnect := b.SubscribeFrom(SubscribeFromCurrent)
	defer closeReconnect()
	restored := readSnapshot(reconnected)
	if len(restored) != 1 || string(*restored[0].ID) != string(*initial[0].ID) {
		t.Fatalf("restored requests = %+v, want the original request", restored)
	}
	var id int64
	if err := json.Unmarshal(*restored[0].ID, &id); err != nil {
		t.Fatal(err)
	}
	result := json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)
	if err := b.HandleReply(id, result); err != nil {
		t.Fatal(err)
	}
	if err := b.HandleReply(id, result); err == nil {
		t.Fatal("duplicate reply was accepted")
	}
	if snapshot := readSnapshot(reconnected); len(snapshot) != 0 {
		t.Fatalf("pending requests after reply = %+v, want empty", snapshot)
	}
	select {
	case option := <-selected:
		if option != "allow-once" {
			t.Fatalf("selected option = %q", option)
		}
	case <-ctx.Done():
		t.Fatal("agent did not receive the reply")
	}

	_, _, afterReply, _, _, closeAfterReply := b.SubscribeFrom(SubscribeFromCurrent)
	defer closeAfterReply()
	if snapshot := readSnapshot(afterReply); len(snapshot) != 0 {
		t.Fatalf("pending requests after reconnect = %+v, want empty", snapshot)
	}
}

func TestSubagentCancellationClearsOnlyItsPermissions(t *testing.T) {
	b := New(nil, "root", false, "", false)
	for index, owner := range []string{"root", "child", "sibling"} {
		b.pendingPermissions[int64(index)] = pendingPermission{
			message: jsonRPCMsg{Params: acp.RequestPermissionParams{SessionId: owner}},
			reply:   make(chan json.RawMessage, 1),
		}
	}
	childReply := b.pendingPermissions[1].reply
	b.emitUpdate(acp.SessionUpdate{
		Kind: acp.SessionUpdateKindSubagentEvent,
		Subagent: &acp.SubagentEvent{
			SessionID: "root",
			Update:    json.RawMessage(`{"sessionUpdate":"subagent_update","sessionId":"child","state":{"state":"idle","stopReason":"cancelled"}}`),
		},
	})
	select {
	case result := <-childReply:
		if result != nil {
			t.Fatal("cancelled permission must have an empty result")
		}
	default:
		t.Fatal("child permission was not cancelled")
	}
	if len(b.pendingPermissions) != 2 || b.pendingPermissions[0].reply == nil || b.pendingPermissions[2].reply == nil {
		t.Fatal("root and sibling permissions should remain pending")
	}
}
