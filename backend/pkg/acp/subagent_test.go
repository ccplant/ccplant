package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSubagentOwnershipAndCancellation(t *testing.T) {
	var wire bytes.Buffer
	c := NewClientWithAgentProfile(strings.NewReader(""), &wire, false, AgentProfileCodex)
	workspace := t.TempDir()
	c.setSessionRuntimeInfo("root", workspace, nil, nil)
	update := func(id, body string) {
		c.handleSessionUpdate(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s}`, id, body)))
	}

	update("child", `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"too early"}}`)
	update("foreign", `{"sessionUpdate":"subagent_update","sessionId":"unowned"}`)
	update("root", `{"sessionUpdate":"subagent_update","sessionId":"child","capabilities":{"cancel":{}},"state":{"state":"running"}}`)
	update("child", `{"sessionUpdate":"subagent_update","sessionId":"nested"}`)
	update("nested", `{"sessionUpdate":"subagent_update","sessionId":"child"}`)
	update("root", `{"sessionUpdate":"subagent_update","sessionId":"nested"}`)
	update("child", `{"sessionUpdate":"config_option_update","configOptions":[]}`)
	update("nested", `{"sessionUpdate":"session_message","senderSessionId":"foreign","content":[]}`)
	update("nested", `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"child output"}}`)
	events := c.TakeUpdates()
	require.Len(t, events, 4)
	for _, event := range events {
		require.Equal(t, SessionUpdateKindSubagentEvent, event.Kind)
		require.Equal(t, "root", event.SourceSessionId)
	}
	require.Equal(t, "nested", events[3].Subagent.SessionID)
	require.JSONEq(t, `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"child output"}}`, string(events[3].Subagent.Update))
	require.False(t, c.OwnsSession("unowned"))

	root, path, err := c.filesystemTarget("nested", filepath.Join(workspace, "in-workspace"))
	require.NoError(t, err)
	require.NoError(t, root.Close())
	require.Equal(t, "in-workspace", path)
	_, _, err = c.filesystemTarget("nested", filepath.Join(workspace, "..", "outside"))
	require.Error(t, err)

	require.Error(t, c.CancelSubagent("root"))
	require.Error(t, c.CancelSubagent("nested"))
	require.NoError(t, c.CancelSubagent("child"))
	require.JSONEq(t, `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"child"}}`, wire.String())
	update("root", `{"sessionUpdate":"subagent_update","sessionId":"child","title":"Renamed"}`)
	require.NoError(t, c.CancelSubagent("child"))
	update("root", `{"sessionUpdate":"subagent_update","sessionId":"child","capabilities":null}`)
	require.Error(t, c.CancelSubagent("child"))
}

func TestPiDoesNotRegisterSubagents(t *testing.T) {
	c := NewClientWithAgentProfile(strings.NewReader(""), io.Discard, false, AgentProfilePi)
	c.setSessionRuntimeInfo("root", t.TempDir(), nil, nil)
	c.handleSessionUpdate(json.RawMessage(`{"sessionId":"root","update":{"sessionUpdate":"subagent_update","sessionId":"child"}}`))
	require.False(t, c.OwnsSession("child"))
	require.Empty(t, c.TakeUpdates())
}

func TestSubagentPermissionInheritsBridgeDecision(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	agentOut, toClient := io.Pipe()
	fromClient, agentIn := io.Pipe()
	defer func() { _ = toClient.Close() }()
	defer func() { _ = fromClient.Close() }()
	c := NewClientWithAgentProfile(agentOut, agentIn, false, AgentProfileClaude)
	c.setSessionRuntimeInfo("root", t.TempDir(), nil, nil)
	go func() { _ = c.Listen(ctx) }()

	decoder := json.NewDecoder(fromClient)
	var response struct {
		Error  json.RawMessage
		Result RequestPermissionResult
	}
	permission := func(source string) {
		_, err := fmt.Fprintf(toClient, `{"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{"sessionId":%q,"options":[{"optionId":"allow"}]}}`+"\n", source)
		require.NoError(t, err)
	}
	permission("foreign")
	require.NoError(t, decoder.Decode(&response))
	require.NotEmpty(t, response.Error)

	_, err := io.WriteString(toClient, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"root","update":{"sessionUpdate":"subagent_update","sessionId":"child","state":{"state":"requires_action"}}}}`+"\n")
	require.NoError(t, err)
	permission("child")
	select {
	case req := <-c.PermissionRequests():
		require.Equal(t, "child", req.Params.SessionId)
		require.NoError(t, req.Reply("allow"))
	case <-ctx.Done():
		t.Fatal("child permission did not reach the bridge")
	}
	require.NoError(t, decoder.Decode(&response))
	require.Equal(t, RequestPermissionOutcome{Outcome: "selected", OptionId: "allow"}, response.Result.Outcome)
}
