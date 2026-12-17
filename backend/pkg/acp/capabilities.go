package acp

import "path/filepath"

// AgentProfile identifies an ACP adapter whose supported negotiation surface
// is known. Unknown adapters receive only the callbacks implemented for every
// integration.
type AgentProfile string

const (
	AgentProfileGeneric AgentProfile = "generic"
	AgentProfileCodex   AgentProfile = "codex"
	AgentProfileClaude  AgentProfile = "claude"
	AgentProfilePi      AgentProfile = "pi"
)

// AgentProfileForCommand maps the executable used by acp-server to a stable
// negotiation profile. filepath.Base also handles absolute adapter paths.
func AgentProfileForCommand(command string) AgentProfile {
	switch filepath.Base(command) {
	case "codex-acp":
		return AgentProfileCodex
	case "claude-agent-acp":
		return AgentProfileClaude
	case "pi-acp":
		return AgentProfilePi
	default:
		return AgentProfileGeneric
	}
}

// ClientCapabilitiesForAgent returns a fresh ACP v1 capability payload.
// Filesystem callbacks are implemented by ccplant for every adapter. Codex
// and Claude additionally consume identified plans, compaction, notices and AIR async-task updates
// already handled by the bridge; Pi intentionally receives the v1 baseline.
func ClientCapabilitiesForAgent(profile AgentProfile) ClientCapabilities {
	capabilities := ClientCapabilities{
		Filesystem: FileSystemCapabilities{
			ReadTextFile:  true,
			WriteTextFile: true,
		},
		Terminal: false,
	}

	switch profile {
	case AgentProfileCodex, AgentProfileClaude:
		capabilities.Plan = &PlanCapabilities{}
		capabilities.Session = &ClientSessionCapabilities{
			Compaction:    &CompactionCapabilities{},
			Notices:       &NoticeCapabilities{},
			ConfigOptions: &ConfigOptionsCapabilities{Boolean: &struct{}{}},
		}
		capabilities.Meta = AIRCapabilitiesMeta()
	}

	return capabilities
}
