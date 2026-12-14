package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAgentProfileForCommand(t *testing.T) {
	tests := []struct {
		command string
		want    AgentProfile
	}{
		{command: "codex-acp", want: AgentProfileCodex},
		{command: "/usr/local/bin/claude-agent-acp", want: AgentProfileClaude},
		{command: "/opt/pi-acp", want: AgentProfilePi},
		{command: "custom-acp", want: AgentProfileGeneric},
	}

	for _, tt := range tests {
		if got := AgentProfileForCommand(tt.command); got != tt.want {
			t.Errorf("AgentProfileForCommand(%q) = %q, want %q", tt.command, got, tt.want)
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
		name            string
		wantLoadSession bool
		wantImage       bool
		wantAudio       bool
	}{
		{name: "codex", wantLoadSession: true, wantImage: true},
		{name: "claude", wantLoadSession: true, wantImage: true, wantAudio: true},
		{name: "pi"},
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
		})
	}
}

func assertJSONFixture(t *testing.T, path string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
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
