package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV2StateReplayAndDuplicates(t *testing.T) {
	journal := v2Journal{SessionID: "active"}
	journal.append("session/baseline", json.RawMessage("{}"))
	running := v2Update{
		session: "active",
		fields:  SessionUpdateV2Fields{Kind: "state_update", State: "running"},
		state:   json.RawMessage(`{"state":"running","background":[]}`),
		params:  json.RawMessage(`{"sessionId":"active","update":{"state":"running","background":[]}}`),
	}
	require.True(t, journal.apply(running, true))
	require.Nil(t, journal.State)
	require.True(t, journal.apply(running, false))
	require.JSONEq(t, string(running.state), string(journal.State))

	chunk := v2Update{fields: SessionUpdateV2Fields{Kind: "agent_message_chunk"}, params: json.RawMessage(`{"content":"a"}`)}
	require.True(t, journal.apply(chunk, false))
	require.True(t, journal.apply(chunk, false), "identical chunks may represent separate content")
	running.params = json.RawMessage(`{"update":{"background":[],"state":"running"},"sessionId":"active"}`)
	require.False(t, journal.apply(running, false))
	require.Equal(t, uint64(6), journal.Next)
}

func TestV2JournalFailureKeepsUnpublishedState(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "history.json")
	runtime := V2Runtime{path: file, changed: make(chan struct{}), failed: make(chan struct{})}
	require.NoError(t, runtime.lockJournal())
	t.Cleanup(runtime.Close)
	second := V2Runtime{path: file}
	require.ErrorContains(t, second.lockJournal(), "lock ACP v2 journal")

	initial := v2Journal{SessionID: "active"}
	initial.append("session/baseline", json.RawMessage("{}"))
	require.NoError(t, runtime.commit(initial))
	published := runtime.changed
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	var stored v2Journal
	require.NoError(t, json.Unmarshal(data, &stored))
	require.NoError(t, stored.validate())

	// The path cannot be atomically replaced when it names a directory.
	runtime.path = dir
	update := json.RawMessage(`{"sessionUpdate":"subagent_update","sessionId":"child"}`)
	runtime.record(v2Update{
		session: "active",
		fields:  SessionUpdateV2Fields{Kind: "subagent_update"},
		state:   update,
		params:  json.RawMessage(`{"sessionId":"active","update":` + string(update) + `}`),
	})
	require.ErrorContains(t, runtime.err, "persist v2 session")
	require.Empty(t, runtime.subagents.children)
	require.Equal(t, uint64(2), runtime.journal.Next)
	require.Equal(t, published, runtime.changed)
	select {
	case <-runtime.failed:
	default:
		t.Fatal("journal error did not signal the server to stop")
	}
}
