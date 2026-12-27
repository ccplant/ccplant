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

// AgentProfileForCommand maps the adapter invocation used by acp-server to a stable
// negotiation profile. filepath.Base also handles absolute adapter paths.
func AgentProfileForCommand(command string, args ...string) AgentProfile {
	// Managed sessions can run the Codex adapter script through a JavaScript runtime.
	base := filepath.Base(command)
	if (base == "node" || base == "bun") && len(args) > 0 && filepath.Base(args[0]) == "codex-acp" {
		return AgentProfileCodex
	}
	switch base {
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
// and Claude additionally consume identified plans, compaction, notices,
// elicitation and AIR updates. Pi receives the v1 baseline.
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
		capabilities.Auth = &ClientAuthCapabilities{Meta: GatewayAuthCapability{Gateway: true}}
		capabilities.Subagents = &struct{}{}
		capabilities.Elicitation = &ElicitationCapabilities{Form: &struct{}{}, URL: &struct{}{}}
		capabilities.Plan = &PlanCapabilities{}
		capabilities.Session = &ClientSessionCapabilities{
			Cursors:       &struct{}{},
			Compaction:    &CompactionCapabilities{},
			Notices:       &NoticeCapabilities{},
			ConfigOptions: &ConfigOptionsCapabilities{Boolean: &struct{}{}},
		}
		capabilities.Meta = AIRCapabilitiesMeta()
	}
	if profile == AgentProfileClaude {
		capabilities.Meta = airCapabilitiesMeta(backgroundSubagentsCapability)
	}

	return capabilities
}
