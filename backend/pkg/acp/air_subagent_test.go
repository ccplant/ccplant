package acp

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAIRSubagentNegotiation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		profile AgentProfile
		air     string
		want    bool
	}{
		{"Codex", AgentProfileCodex, `{"version":1,"capabilities":["nativeSubagentSessions"]}`, true},
		{"Claude", AgentProfileClaude, `{"version":1,"capabilities":["nativeSubagentSessions"]}`, true},
		{"Pi", AgentProfilePi, `{"version":1,"capabilities":["nativeSubagentSessions"]}`, false},
		{"No peer capability", AgentProfileCodex, `{"version":1,"capabilities":[]}`, false},
		{"Unknown version", AgentProfileClaude, `{"version":2,"capabilities":["nativeSubagentSessions"]}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := NewClientWithAgentProfile(strings.NewReader(""), io.Discard, false, tt.profile)
			c.negotiated.Meta = map[string]json.RawMessage{"jetbrains": json.RawMessage(`{"air":` + tt.air + `}`)}
			c.setSessionRuntimeInfo("root", t.TempDir(), nil, nil)
			_, accepted := c.routeSessionUpdate("root", json.RawMessage(`{"sessionUpdate":"subagent_spawned","subagentSessionId":"child"}`))
			require.Equal(t, tt.want, accepted)
			require.Equal(t, tt.want, c.OwnsSession("child"))
		})
	}
}

func TestAIRSubagentOwnershipAndOutcomes(t *testing.T) {
	c := NewClientWithAgentProfile(strings.NewReader(""), io.Discard, false, AgentProfileClaude)
	c.negotiated.Meta = map[string]json.RawMessage{
		"jetbrains": json.RawMessage(`{"air":{"version":1,"capabilities":["nativeSubagentSessions"]}}`),
	}
	c.setSessionRuntimeInfo("root", t.TempDir(), nil, nil)
	spawn := json.RawMessage(`{"sessionUpdate":"subagent_spawned","subagentSessionId":"child","name":"Research","task":"summary","prompt":"exact task","capabilities":{"cancel":{}}}`)
	terminal := json.RawMessage(`{"sessionUpdate":"subagent_state_update","subagentSessionId":"child","state":"completed"}`)
	for _, source := range []string{"foreign", "child", "root"} {
		_, accepted := c.routeSessionUpdate(source, terminal)
		require.False(t, accepted, "terminal update cannot establish ownership")
	}
	_, accepted := c.routeSessionUpdate("foreign", spawn)
	require.False(t, accepted)

	event, accepted := c.routeSessionUpdate("root", spawn)
	require.True(t, accepted)
	require.JSONEq(t, `{"sessionUpdate":"subagent_update","sessionId":"child","title":"Research","description":"exact task","state":{"state":"running"},"capabilities":null}`, string(event.Subagent.Update))
	require.Error(t, c.CancelSubagent("child"))
	require.True(t, c.CanInteractWithSession("child"))

	nested := json.RawMessage(`{"sessionUpdate":"subagent_spawned","subagentSessionId":"nested"}`)
	event, accepted = c.routeSessionUpdate("child", nested)
	require.True(t, accepted)
	require.Equal(t, "root", event.SourceSessionId)
	require.Equal(t, "child", event.Subagent.SessionID)
	_, accepted = c.routeSessionUpdate("root", nested)
	require.False(t, accepted, "child cannot be reparented")
	_, accepted = c.routeSessionUpdate("nested", spawn)
	require.False(t, accepted, "child cannot become an ancestor's parent")

	_, accepted = c.routeSessionUpdate("nested", terminal)
	require.False(t, accepted, "only the immediate parent can end a child")
	for _, tt := range []struct{ wire, want string }{
		{"completed", `{"state":"idle","stopReason":"end_turn"}`},
		{"failed", `{"state":"idle","stopReason":"error"}`},
		{"cancelled", `{"state":"idle","stopReason":"cancelled"}`},
		{"disconnected", `{"state":"unknown"}`},
	} {
		t.Run(tt.wire, func(t *testing.T) {
			_, accepted := c.routeSessionUpdate("root", spawn)
			require.True(t, accepted)
			require.True(t, c.CanInteractWithSession("child"))
			event, accepted := c.routeSessionUpdate("root", json.RawMessage(strings.ReplaceAll(string(terminal), "completed", tt.wire)))
			require.True(t, accepted)
			require.JSONEq(t, `{"sessionUpdate":"subagent_update","sessionId":"child","state":`+tt.want+`,"capabilities":null}`, string(event.Subagent.Update))
			require.True(t, c.OwnsSession("child"))
			require.False(t, c.CanInteractWithSession("child"))
			require.True(t, c.CanInteractWithSession("nested"))
		})
	}
}

func TestAIRBackgroundSubagentsRequireClaudeAndPeerCapability(t *testing.T) {
	for _, tt := range []struct {
		profile AgentProfile
		peer    string
		want    bool
	}{
		{AgentProfileClaude, `"nativeSubagentSessions","backgroundSubagents"`, true},
		{AgentProfileClaude, `"nativeSubagentSessions"`, false},
		{AgentProfileCodex, `"nativeSubagentSessions","backgroundSubagents"`, false},
	} {
		c := NewClientWithAgentProfile(strings.NewReader(""), io.Discard, false, tt.profile)
		c.negotiated.Meta = map[string]json.RawMessage{
			"jetbrains": json.RawMessage(`{"air":{"version":1,"capabilities":[` + tt.peer + `]}}`),
		}
		c.setSessionRuntimeInfo("root", t.TempDir(), nil, nil)
		spawn := json.RawMessage(`{"sessionUpdate":"subagent_spawned","subagentSessionId":"child"}`)
		for _, replayed := range []bool{true, false} {
			c.loadingSession.Store(replayed)
			update, accepted := c.routeSessionUpdate("root", spawn)
			require.True(t, accepted)
			require.Equal(t, tt.want, update.BackgroundSubagent)
			require.Equal(t, !replayed || !tt.want, c.CanInteractWithSession("child"))
		}
		for _, state := range []string{"completed", "failed", "cancelled", "disconnected"} {
			raw := `{"sessionUpdate":"subagent_state_update","subagentSessionId":"child","state":"` + state + `"}`
			update, accepted := c.routeSessionUpdate("root", json.RawMessage(raw))
			require.True(t, accepted)
			require.Equal(t, tt.want, update.BackgroundSubagent)
		}
	}
}
