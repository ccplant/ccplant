package acp

import (
	"encoding/json"
	"testing"
)

func TestAIRCapabilitiesMetaUsesACPMetadataExtensionPoint(t *testing.T) {
	raw, err := json.Marshal(ClientCapabilities{Meta: AIRCapabilitiesMeta()})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false,"_meta":{"jetbrains":{"air":{"capabilities":["asyncTasks","ccplantWorkspaceRewindV1","recommendedValue","sessionFailure","diffPatch","agentFileChangeReport","customInstructions","nativeSubagentSessions"],"version":1}},"terminal_output_delta":true}}`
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

func TestConfigOptionRequestValueTypes(t *testing.T) {
	for _, tt := range []struct {
		body  string
		valid bool
	}{
		{`{"configId":"model","value":"default"}`, true},
		{`{"configId":"feature","type":"boolean","value":false}`, true},
		{`{"configId":"feature","type":"boolean","value":true}`, true},
		{`{"configId":"feature","type":"boolean","value":"false"}`, false},
		{`{"configId":"feature","type":"boolean","value":null}`, false},
		{`{"configId":"feature","value":false}`, false},
	} {
		var params SessionSetConfigOptionParams
		if err := json.Unmarshal([]byte(tt.body), &params); err != nil {
			t.Fatal(err)
		}
		if params.HasValidValue() != tt.valid {
			t.Errorf("unexpected validation for %s", tt.body)
		}
		if tt.valid {
			wire, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			if string(wire) != `{"sessionId":"",`+tt.body[1:] {
				t.Errorf("wire = %s for %s", wire, tt.body)
			}
		}
	}
}
