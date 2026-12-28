package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAgentProfileForCommand(t *testing.T) {
	tests := []struct {
		command string
		args    []string
		want    AgentProfile
	}{
		{command: "codex-acp", want: AgentProfileCodex},
		{command: "/usr/local/bin/claude-agent-acp", want: AgentProfileClaude},
		{command: "/opt/pi-acp", want: AgentProfilePi},
		{command: "custom-acp", want: AgentProfileGeneric},
		{command: "/usr/local/bin/node", args: []string{"/home/agentapi/.npm-global/bin/codex-acp"}, want: AgentProfileCodex},
		{command: "/usr/local/bin/node", args: []string{"custom-acp.js", "codex-acp"}, want: AgentProfileGeneric},
		{command: "bun", args: []string{"/opt/codex-acp"}, want: AgentProfileCodex},
		{command: "node", want: AgentProfileGeneric},
	}

	for _, tt := range tests {
		if got := AgentProfileForCommand(tt.command, tt.args...); got != tt.want {
			t.Errorf("AgentProfileForCommand(%q, %q) = %q, want %q", tt.command, tt.args, got, tt.want)
		}
	}
}

func TestInitializeRequestFixtures(t *testing.T) {
	tests := []struct {
		name    string
		profile AgentProfile
	}{
		{name: "codex", profile: AgentProfileCodex},
		{name: "claude", profile: AgentProfileClaude},
		{name: "pi", profile: AgentProfilePi},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.MarshalIndent(InitializeParams{
				ProtocolVersion:    ProtocolVersion,
				ClientCapabilities: ClientCapabilitiesForAgent(tt.profile),
			}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			assertJSONFixture(t, filepath.Join("testdata", "initialize-request-"+tt.name+".json"), got)
		})
	}
}

func TestInitializeResponseFixtures(t *testing.T) {
	tests := []struct {
		name                string
		wantLoadSession     bool
		wantImage           bool
		wantAudio           bool
		wantEmbeddedContext bool
		wantMCPHTTP         bool
		wantMCPSSE          bool
		wantProviders       bool
		wantFork            bool
	}{
		{name: "codex", wantLoadSession: true, wantImage: true, wantEmbeddedContext: true, wantMCPHTTP: true, wantProviders: true, wantFork: true},
		{name: "claude", wantLoadSession: true, wantImage: true, wantEmbeddedContext: true, wantMCPHTTP: true, wantMCPSSE: true, wantProviders: true, wantFork: true},
		{name: "pi", wantLoadSession: true, wantImage: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "initialize-response-"+tt.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var got InitializeResult
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.ProtocolVersion != ProtocolVersion {
				t.Errorf("protocolVersion = %d, want %d", got.ProtocolVersion, ProtocolVersion)
			}
			if got.AgentCapabilities.LoadSession != tt.wantLoadSession {
				t.Errorf("loadSession = %v, want %v", got.AgentCapabilities.LoadSession, tt.wantLoadSession)
			}
			prompt := got.AgentCapabilities.PromptCapabilities
			if prompt == nil {
				prompt = &PromptCapabilities{}
			}
			if prompt.Image != tt.wantImage || prompt.Audio != tt.wantAudio {
				t.Errorf("promptCapabilities = %+v, want image=%v audio=%v", prompt, tt.wantImage, tt.wantAudio)
			}
			if prompt.EmbeddedContext != tt.wantEmbeddedContext {
				t.Errorf("embeddedContext = %v, want %v", prompt.EmbeddedContext, tt.wantEmbeddedContext)
			}
			mcp := got.AgentCapabilities.McpCapabilities
			if mcp == nil {
				mcp = &McpCapabilities{}
			}
			if mcp.HTTP != tt.wantMCPHTTP || mcp.SSE != tt.wantMCPSSE {
				t.Errorf("mcpCapabilities = %+v, want http=%v sse=%v", mcp, tt.wantMCPHTTP, tt.wantMCPSSE)
			}
			if got.AgentCapabilities.SupportsExtension("providers") != tt.wantProviders {
				t.Errorf("providers support = %v, want %v", got.AgentCapabilities.SupportsExtension("providers"), tt.wantProviders)
			}
			session := got.AgentCapabilities.SessionCapabilities
			if session == nil || !session.Supports("list") || !session.Supports("close") || !session.Supports("delete") {
				t.Errorf("required session capabilities were lost: %+v", session)
			}
			if session.Supports("fork") != tt.wantFork {
				t.Errorf("unknown fork capability = %v, want %v", session.Supports("fork"), tt.wantFork)
			}
			if got.AgentInfo == nil || got.AgentInfo.Name == "" || got.AgentInfo.Version == "" {
				t.Errorf("agentInfo was not retained: %+v", got.AgentInfo)
			}
			if len(got.AuthMethods) == 0 || got.AuthMethods[0].Name == "" {
				t.Errorf("authMethods were not retained: %+v", got.AuthMethods)
			}

			roundTripped, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			assertJSONBytesEqual(t, raw, roundTripped)
		})
	}
}

func assertJSONFixture(t *testing.T, path string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONBytesEqual(t, want, got)
}

func assertJSONBytesEqual(t *testing.T, want, got []byte) {
	t.Helper()
	var gotValue, wantValue interface{}
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatal(err)
	}
	gotCanonical, _ := json.Marshal(gotValue)
	wantCanonical, _ := json.Marshal(wantValue)
	if string(gotCanonical) != string(wantCanonical) {
		t.Fatalf("fixture mismatch\n got: %s\nwant: %s", got, want)
	}
}

func TestSelectClientCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name     string
		agent    AgentProfile
		selected []string
		want     string
	}{
		{"empty", AgentProfileClaude, []string{}, `{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false}`},
		{"adapter intersection", AgentProfilePi, []string{"fs.readTextFile", "plan", "asyncTasks"}, `{"fs":{"readTextFile":true,"writeTextFile":false},"terminal":false}`},
		{"independent features", AgentProfileClaude, []string{"elicitation.form", "session.notices", "customInstructions"}, `{"elicitation":{"form":{}},"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false,"session":{"notices":{}},"_meta":{"jetbrains":{"air":{"version":1,"capabilities":["customInstructions"]}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, ValidateCapabilitySelection(tc.selected))
			data, err := json.Marshal(SelectClientCapabilities(tc.agent, tc.selected))
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(data))
		})
	}
	require.Error(t, ValidateCapabilitySelection([]string{"terminal"}))
	require.Equal(t, ClientCapabilitiesForAgent(AgentProfileCodex), SelectClientCapabilities(AgentProfileCodex, nil))
}
