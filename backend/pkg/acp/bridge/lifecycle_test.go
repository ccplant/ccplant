package bridge

import (
	"encoding/json"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

func toolUpdate(kind acp.SessionUpdateKind, id, status string) acp.SessionUpdate {
	return acp.SessionUpdate{Kind: kind, ToolCallId: id, Status: acp.ToolCallStatus(status)}
}

func TestLifecycleGuardToolCallTerminalIsMonotonic(t *testing.T) {
	g := newLifecycleGuard()
	sequence := []struct {
		update acp.SessionUpdate
		want   bool
	}{
		{toolUpdate(acp.SessionUpdateKindToolCall, "owner-1", "pending"), true},
		{toolUpdate(acp.SessionUpdateKindToolCallUpdate, "owner-1", "running"), true},
		{toolUpdate(acp.SessionUpdateKindToolCallUpdate, "owner-1", "success"), true},
		// Exact duplicates and delayed running events cannot revive a terminal call.
		{toolUpdate(acp.SessionUpdateKindToolCallUpdate, "owner-1", "success"), false},
		{toolUpdate(acp.SessionUpdateKindToolCallUpdate, "owner-1", "running"), false},
		{toolUpdate(acp.SessionUpdateKindToolCallUpdate, "owner-1", "error"), false},
		// An update cannot claim an ID that was never introduced by tool_call.
		{toolUpdate(acp.SessionUpdateKindToolCallUpdate, "foreign", "success"), false},
	}
	for i, tc := range sequence {
		if got := g.accept(tc.update); got != tc.want {
			t.Fatalf("step %d accept=%v, want %v", i, got, tc.want)
		}
	}
}

func TestLifecycleGuardToolCallSemanticDuplicateIsRejected(t *testing.T) {
	g := newLifecycleGuard()
	initial := toolUpdate(acp.SessionUpdateKindToolCall, "call", "running")
	if !g.accept(initial) {
		t.Fatal("initial tool call rejected")
	}
	first := toolUpdate(acp.SessionUpdateKindToolCallUpdate, "call", "in_progress")
	first.RawInput = json.RawMessage(`{"first": 1, "second": 2}`)
	if !g.accept(first) {
		t.Fatal("first tool update rejected")
	}
	duplicate := toolUpdate(acp.SessionUpdateKindToolCallUpdate, "call", "running")
	duplicate.RawInput = json.RawMessage(`{"second":2,"first":1}`)
	if g.accept(duplicate) {
		t.Fatal("semantic duplicate with status alias and JSON whitespace accepted")
	}
	different := toolUpdate(acp.SessionUpdateKindToolCallUpdate, "call", "running")
	different.RawInput = json.RawMessage(`{"first":1,"second":3}`)
	if !g.accept(different) {
		t.Fatal("meaningfully different tool update was conflated with duplicate")
	}
}

func TestLifecycleGuardToolCallTerminalRaces(t *testing.T) {
	for iteration := 0; iteration < 100; iteration++ {
		g := newLifecycleGuard()
		if !g.accept(toolUpdate(acp.SessionUpdateKindToolCall, "call", "running")) {
			t.Fatal("initial tool call rejected")
		}
		start := make(chan struct{})
		results := make(chan bool, 2)
		for _, status := range []string{"success", "error"} {
			status := status
			go func() {
				<-start
				results <- g.accept(toolUpdate(acp.SessionUpdateKindToolCallUpdate, "call", status))
			}()
		}
		close(start)
		accepted := 0
		if <-results {
			accepted++
		}
		if <-results {
			accepted++
		}
		if accepted != 1 {
			t.Fatalf("iteration %d accepted %d competing terminal events, want 1", iteration, accepted)
		}
	}
}

func TestLifecycleGuardPlanEntryTerminalIsMonotonic(t *testing.T) {
	g := newLifecycleGuard()
	plan := func(status string) acp.SessionUpdate {
		return acp.SessionUpdate{Kind: acp.SessionUpdateKindPlan, Entries: []acp.PlanEntry{{Content: "verify", Status: status}}}
	}
	for i, tc := range []struct {
		status string
		want   bool
	}{{"pending", true}, {"pending", false}, {"in_progress", true}, {"completed", true}, {"in_progress", false}, {"cancelled", false}} {
		if got := g.accept(plan(tc.status)); got != tc.want {
			t.Fatalf("step %d status=%s accept=%v, want %v", i, tc.status, got, tc.want)
		}
	}
}

func TestLifecycleGuardPlanSnapshotValidationIsAtomic(t *testing.T) {
	g := newLifecycleGuard()
	plan := func(first, second string) acp.SessionUpdate {
		return acp.SessionUpdate{Kind: acp.SessionUpdateKindPlan, Entries: []acp.PlanEntry{
			{Content: "first", Status: first},
			{Content: "second", Status: second},
		}}
	}
	if !g.accept(plan("pending", "pending")) {
		t.Fatal("initial plan rejected")
	}
	if g.accept(plan("in_progress", "invalid")) {
		t.Fatal("partially invalid plan accepted")
	}
	if !g.accept(plan("in_progress", "in_progress")) {
		t.Fatal("invalid snapshot partially mutated the existing plan")
	}
}

func TestLifecycleGuardPlanTerminalRaces(t *testing.T) {
	for iteration := 0; iteration < 100; iteration++ {
		g := newLifecycleGuard()
		plan := func(status string) acp.SessionUpdate {
			return acp.SessionUpdate{Kind: acp.SessionUpdateKindPlan, Entries: []acp.PlanEntry{{Content: "verify", Status: status}}}
		}
		if !g.accept(plan("pending")) || !g.accept(plan("in_progress")) {
			t.Fatal("initial plan progression rejected")
		}
		start := make(chan struct{})
		results := make(chan bool, 2)
		for _, status := range []string{"completed", "cancelled"} {
			status := status
			go func() {
				<-start
				results <- g.accept(plan(status))
			}()
		}
		close(start)
		accepted := 0
		if <-results {
			accepted++
		}
		if <-results {
			accepted++
		}
		if accepted != 1 {
			t.Fatalf("iteration %d accepted %d competing plan terminal events, want 1", iteration, accepted)
		}
	}
}

func TestLifecycleGuardRestoredTerminalRejectsDelayedRevival(t *testing.T) {
	b := restoredBridge(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call","status":"running"}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call","status":"success"}`,
	)
	before := len(b.history)
	b.emitUpdate(toolUpdate(acp.SessionUpdateKindToolCallUpdate, "call", "running"))
	if len(b.history) != before {
		t.Fatalf("history length=%d, want restored terminal history length %d", len(b.history), before)
	}
}

func TestBridgeRejectsForeignSessionOwnerBeforePersistence(t *testing.T) {
	b := New(nil, "owned", false, "", false)
	update := toolUpdate(acp.SessionUpdateKindToolCall, "call", "running")
	update.SourceSessionId = "foreign"
	b.emitUpdate(update)
	if len(b.history) != 0 {
		t.Fatalf("foreign update persisted %d history records", len(b.history))
	}
}
