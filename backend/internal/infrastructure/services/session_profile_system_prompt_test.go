package services

import "testing"

func TestProfileSystemPromptFile(t *testing.T) {
	tests := []struct {
		agentType       string
		wantPath        string
		wantPermissions string
	}{
		{agentType: "claude-acp", wantPath: "/tmp/check/acp-profile-instructions", wantPermissions: "0600"},
		{agentType: "codex-acp", wantPath: "/tmp/check/acp-profile-instructions", wantPermissions: "0600"},
		{agentType: "pi", wantPath: "/home/agentapi/.pi/agent/AGENTS.md"},
		{agentType: "cursor", wantPath: "/home/agentapi/workdir/repo/AGENTS.md"},
		{agentType: "antigravity", wantPath: "/home/agentapi/workdir/repo/AGENTS.md"},
	}
	for _, tt := range tests {
		t.Run(tt.agentType, func(t *testing.T) {
			file := profileSystemPromptFile(tt.agentType, "follow profile instructions")
			if file == nil {
				t.Fatal("profileSystemPromptFile() = nil")
			}
			if file.Path != tt.wantPath {
				t.Fatalf("Path = %q, want %q", file.Path, tt.wantPath)
			}
			wantPermissions := tt.wantPermissions
			if wantPermissions == "" {
				wantPermissions = "0644"
			}
			if file.Content != "follow profile instructions" || file.Permissions != wantPermissions {
				t.Fatalf("file = %#v", file)
			}
		})
	}
}

func TestProfileSystemPromptFileSkipsEmptyAndUnsupported(t *testing.T) {
	if file := profileSystemPromptFile("codex-acp", "  "); file != nil {
		t.Fatalf("empty prompt file = %#v", file)
	}
	if file := profileSystemPromptFile("unknown", "instructions"); file != nil {
		t.Fatalf("unsupported agent prompt file = %#v", file)
	}
}
