package apitest

import (
	"encoding/json"
	"testing"
)

func TestOneshotReplyEvidence(t *testing.T) {
	for _, tc := range []struct {
		messages string
		want     bool
	}{
		{`[{"role":"user","content":"REPLY_MARKER"}]`, false},
		{`[{"role":"agent","content":"REPLY_MARKER"}]`, true},
		{`[{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","content":[{"text":"REPLY_MARKER"}]}}}]`, false},
		{`[{"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"text":"REPLY_MARKER"}}}}]`, false},
		{`[{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"REPLY_"}}}},{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"MARKER"}}}}]`, true},
	} {
		var h OneshotHistory
		if err := json.Unmarshal([]byte(`{"messages":`+tc.messages+`}`), &h); err != nil {
			t.Fatal(err)
		}
		if h.HasReply("REPLY_MARKER") != tc.want {
			t.Errorf("invalid reply classification: %s", tc.messages)
		}
	}
}
