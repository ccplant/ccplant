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
	const want = `{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false,"_meta":{"jetbrains":{"air":{"capabilities":["asyncTasks"],"version":1}}}}`
	if string(raw) != want {
		t.Fatalf("capabilities JSON = %s, want %s", raw, want)
	}
}

func TestCompactionCapabilitySerializesAsSupportedEmptyObject(t *testing.T) {
	raw, err := json.Marshal(ClientCapabilities{
		Filesystem: FileSystemCapabilities{},
		Session: &ClientSessionCapabilities{
			Compaction: &CompactionCapabilities{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var capabilities map[string]interface{}
	if err := json.Unmarshal(raw, &capabilities); err != nil {
		t.Fatal(err)
	}
	session, ok := capabilities["session"].(map[string]interface{})
	if !ok {
		t.Fatalf("session capability = %#v, want object", capabilities["session"])
	}
	compaction, ok := session["compaction"].(map[string]interface{})
	if !ok {
		t.Fatalf("compaction capability = %#v, want object", session["compaction"])
	}
	if len(compaction) != 0 {
		t.Fatalf("compaction capability = %#v, want empty object", compaction)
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
