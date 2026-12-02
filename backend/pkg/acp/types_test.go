package acp

import (
	"encoding/json"
	"testing"
)

func TestClaudeAsyncTasksMetaUsesACPMetadataExtensionPoint(t *testing.T) {
	raw, err := json.Marshal(ClientCapabilities{Meta: ClaudeAsyncTasksMeta()})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"_meta":{"jetbrains":{"air":{"capabilities":["asyncTasks"],"version":1}}}}`
	if string(raw) != want {
		t.Fatalf("capabilities JSON = %s, want %s", raw, want)
	}
}

func TestSessionUpdateDecodesClaudeAsyncTaskLifecycle(t *testing.T) {
	var update SessionUpdate
	if err := json.Unmarshal([]byte(`{"sessionUpdate":"async_task_state_update","asyncTaskId":"worker-1","state":"completed"}`), &update); err != nil {
		t.Fatal(err)
	}
	if update.Kind != SessionUpdateKindAsyncTaskStateUpdate || update.AsyncTaskId != "worker-1" || update.AsyncState != "completed" {
		t.Fatalf("unexpected async task update: %+v", update)
	}
}
