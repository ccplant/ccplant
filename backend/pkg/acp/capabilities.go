package acp

import (
	"fmt"
	"path/filepath"
	"slices"
)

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

// ValidateCapabilitySelection checks the client capability names accepted by
// session profiles and acp-server.
func ValidateCapabilitySelection(selected []string) error {
	for _, name := range selected {
		switch name {
		case "fs.readTextFile", "fs.writeTextFile", "auth.gateway", "subagents",
			"elicitation.form", "elicitation.url", "plan", "session.cursors",
			"session.compaction", "session.notices", "session.configOptions.boolean",
			"terminal_output_delta", "asyncTasks", "recommendedValue", "sessionFailure",
			"diffPatch", fileChangeReportCapability, customInstructionsCapability,
			nativeSubagentSessionsCapability, backgroundSubagentsCapability:
		default:
			return fmt.Errorf("unknown ACP client capability %q", name)
		}
	}
	return nil
}

// SelectClientCapabilities intersects the allowlist with the capabilities
// implemented for the adapter.
func SelectClientCapabilities(profile AgentProfile, selected []string) ClientCapabilities {
	caps := ClientCapabilitiesForAgent(profile)
	if selected == nil {
		return caps
	}
	has := func(name string) bool { return slices.Contains(selected, name) }

	caps.Filesystem.ReadTextFile = caps.Filesystem.ReadTextFile && has("fs.readTextFile")
	caps.Filesystem.WriteTextFile = caps.Filesystem.WriteTextFile && has("fs.writeTextFile")
	if !has("auth.gateway") {
		caps.Auth = nil
	}
	if !has("subagents") {
		caps.Subagents = nil
	}
	if caps.Elicitation != nil {
		if !has("elicitation.form") {
			caps.Elicitation.Form = nil
		}
		if !has("elicitation.url") {
			caps.Elicitation.URL = nil
		}
		if caps.Elicitation.Form == nil && caps.Elicitation.URL == nil {
			caps.Elicitation = nil
		}
	}
	if !has("plan") {
		caps.Plan = nil
	}
	if caps.Session != nil {
		if !has("session.cursors") {
			caps.Session.Cursors = nil
		}
		if !has("session.compaction") {
			caps.Session.Compaction = nil
		}
		if !has("session.notices") {
			caps.Session.Notices = nil
		}
		if !has("session.configOptions.boolean") {
			caps.Session.ConfigOptions = nil
		}
		if *caps.Session == (ClientSessionCapabilities{}) {
			caps.Session = nil
		}
	}
	if caps.Meta != nil {
		if !has("terminal_output_delta") {
			delete(caps.Meta, "terminal_output_delta")
		}
		air := caps.Meta["jetbrains"].(map[string]interface{})["air"].(map[string]interface{})
		enabled := slices.DeleteFunc(air["capabilities"].([]string), func(name string) bool { return !has(name) })
		if len(enabled) == 0 {
			delete(caps.Meta, "jetbrains")
		} else {
			air["capabilities"] = enabled
		}
	}
	return caps
}

func (c ClientCapabilities) supportsAIR(name string) bool {
	jetbrains, _ := c.Meta["jetbrains"].(map[string]interface{})
	air, _ := jetbrains["air"].(map[string]interface{})
	enabled, _ := air["capabilities"].([]string)
	return slices.Contains(enabled, name)
}
