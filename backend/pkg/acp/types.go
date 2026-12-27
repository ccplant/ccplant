// Package acp provides types and a client for the Agent Client Protocol (ACP).
// Spec: https://github.com/agentclientprotocol/agent-client-protocol
package acp

import (
	"encoding/json"
	"time"
)

// ----------------------------------------------------------------------------
// Capabilities
// ----------------------------------------------------------------------------

// ClientCapabilities describes what the client supports.
type ClientCapabilities struct {
	Auth        *ClientAuthCapabilities  `json:"auth,omitempty"`
	Subagents   *struct{}                `json:"subagents,omitempty"`
	Elicitation *ElicitationCapabilities `json:"elicitation,omitempty"`
	// Filesystem access (fs/read_text_file, fs/write_text_file)
	Filesystem FileSystemCapabilities `json:"fs"`
	// Terminal management
	Terminal bool `json:"terminal"`
	// Plan advertises support for identified plan updates and removals.
	Plan *PlanCapabilities `json:"plan,omitempty"`
	// Session-scoped protocol features.
	Session *ClientSessionCapabilities `json:"session,omitempty"`
	// Meta is ACP's standard extension point. Values are namespaced by the
	// extension owner; clients and agents must ignore namespaces they do not
	// understand.
	Meta map[string]interface{} `json:"_meta,omitempty"`
}

// ClientSessionCapabilities describes the session updates understood by the
// client. Compaction is capability-negotiated so agents can avoid representing
// a context summary as ordinary conversation content.
type ClientSessionCapabilities struct {
	Cursors       *struct{}                  `json:"cursors,omitempty"`
	Compaction    *CompactionCapabilities    `json:"compaction,omitempty"`
	Notices       *NoticeCapabilities        `json:"notices,omitempty"`
	ConfigOptions *ConfigOptionsCapabilities `json:"configOptions,omitempty"`
}

type ConfigOptionsCapabilities struct {
	Boolean *struct{} `json:"boolean,omitempty"`
}

// PlanCapabilities is the ACP v1 marker for plan operations.
type PlanCapabilities struct{}

// CompactionCapabilities advertises support for the standard ID-addressed
// compaction lifecycle. The ACP capability currently has no options.
type CompactionCapabilities struct{}

// NoticeCapabilities advertises support for user-facing notices.
type NoticeCapabilities struct{}

// AIRCapabilitiesMeta advertises the supported JetBrains AIR extensions.
func AIRCapabilitiesMeta() map[string]interface{} {
	return airCapabilitiesMeta()
}

func airCapabilitiesMeta(extra ...string) map[string]interface{} {
	return map[string]interface{}{
		"terminal_output_delta": true,
		"jetbrains": map[string]interface{}{
			"air": map[string]interface{}{
				"version":      1,
				"capabilities": append([]string{"asyncTasks", workspaceRewindCapability, "recommendedValue", "sessionFailure", "diffPatch", fileChangeReportCapability, customInstructionsCapability, nativeSubagentSessionsCapability}, extra...),
			},
		},
	}
}

// FileSystemCapabilities describes the individual filesystem callbacks the
// client implements. ACP v1 negotiates these operations independently.
type FileSystemCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

// ----------------------------------------------------------------------------
// Initialization
// ----------------------------------------------------------------------------

// InitializeParams is the params for the "initialize" request (client→agent).
type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

// AuthenticateParams is the params for the "authenticate" request (client→agent, ACP v1).
type AuthenticateParams struct {
	MethodID string `json:"methodId"`
}

// AuthenticateResult is the response to "authenticate".
type AuthenticateResult struct{}

// ----------------------------------------------------------------------------
// Session management
// ----------------------------------------------------------------------------

// McpServer describes an MCP server to connect to.
type McpServer struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

// SessionNewParams is the params for "session/new" (client→agent).
type SessionNewParams struct {
	Meta       map[string]any `json:"_meta,omitempty"`
	Cwd        string         `json:"cwd"`
	McpServers []McpServer    `json:"mcpServers"`
}

// SessionMode is a single mode available in a session.
type SessionMode struct {
	Id          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
}

// SessionModeState is the modes object returned in session/new response.
// Per spec: modes is an object with currentModeId and availableModes, not a flat array.
type SessionModeState struct {
	CurrentModeId  string        `json:"currentModeId"`
	AvailableModes []SessionMode `json:"availableModes"`
}

// ConfigOption is a runtime config option offered by the agent.
type ConfigOption struct {
	ID               string          `json:"id,omitempty"`
	Key              string          `json:"key,omitempty"`
	Name             string          `json:"name,omitempty"`
	Description      string          `json:"description,omitempty"`
	Category         string          `json:"category,omitempty"`
	Type             string          `json:"type,omitempty"`
	Value            interface{}     `json:"value,omitempty"`
	CurrentValue     interface{}     `json:"currentValue,omitempty"`
	Default          interface{}     `json:"default,omitempty"`
	Options          interface{}     `json:"options,omitempty"`
	Meta             json.RawMessage `json:"_meta,omitempty"`
	RecommendedValue json.RawMessage `json:"recommendedValue,omitempty"`
}

// SessionRuntimeInfo is the session metadata reported by ACP session/new or session/load.
type SessionRuntimeInfo struct {
	SessionId              string                  `json:"sessionId"`
	Modes                  *SessionModeState       `json:"modes,omitempty"`
	ConfigOptions          []ConfigOption          `json:"configOptions,omitempty"`
	KnownModels            []KnownModel            `json:"knownModels,omitempty"`
	Model                  string                  `json:"model,omitempty"`
	NegotiatedCapabilities *NegotiatedCapabilities `json:"negotiatedCapabilities,omitempty"`
}

// SessionNewResult is the response to "session/new".
type SessionNewResult struct {
	SessionId     string            `json:"sessionId"`
	Modes         *SessionModeState `json:"modes,omitempty"`
	ConfigOptions []ConfigOption    `json:"configOptions,omitempty"`
}

// SessionInfo describes a session returned by "session/list".
type SessionInfo struct {
	SessionId string    `json:"sessionId"`
	Cwd       string    `json:"cwd"`
	Title     string    `json:"title,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// SessionListResult is the response to "session/list".
type SessionListResult struct {
	Sessions []SessionInfo `json:"sessions"`
}

// SessionLoadParams contains the shared ACP load, resume, and fork arguments.
type SessionLoadParams struct {
	CursorID   string         `json:"cursorId,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
	SessionId  string         `json:"sessionId"`
	Cwd        string         `json:"cwd"`
	McpServers []McpServer    `json:"mcpServers"`
}

// SessionLoadResult is the response to "session/load".
type SessionLoadResult struct {
	SessionId     string            `json:"sessionId"`
	Modes         *SessionModeState `json:"modes,omitempty"`
	ConfigOptions []ConfigOption    `json:"configOptions,omitempty"`
}

// SessionSetModeParams is the params for "session/set_mode".
type SessionSetModeParams struct {
	SessionId string `json:"sessionId"`
	Mode      string `json:"mode"`
}

// SessionSetConfigOptionParams is the params for "session/set_config_option".
type SessionSetConfigOptionParams struct {
	SessionId string `json:"sessionId"`
	ConfigId  string `json:"configId"`
	Type      string `json:"type,omitempty"`
	Value     any    `json:"value"`
}

// HasValidValue validates the tagged boolean or legacy selector value.
func (p SessionSetConfigOptionParams) HasValidValue() bool {
	if p.Type == "boolean" {
		_, ok := p.Value.(bool)
		return ok
	}
	value, ok := p.Value.(string)
	return ok && value != ""
}

// SessionSetConfigOptionResult is the response to "session/set_config_option".
type SessionSetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// ----------------------------------------------------------------------------
// Prompt
// ----------------------------------------------------------------------------

// ContentBlockType distinguishes prompt content blocks.
type ContentBlockType string

const (
	ContentBlockTypeText         ContentBlockType = "text"
	ContentBlockTypeImage        ContentBlockType = "image"
	ContentBlockTypeAudio        ContentBlockType = "audio"
	ContentBlockTypeResource     ContentBlockType = "resource"
	ContentBlockTypeResourceLink ContentBlockType = "resource_link"
)

// ContentBlock is a single element of a prompt.
type ContentBlock struct {
	Type ContentBlockType `json:"type"`

	// type=text
	Text string `json:"text,omitempty"`

	// type=image
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"` // base64

	// type=resource_link
	URI   string `json:"uri,omitempty"`
	Title string `json:"title,omitempty"`
}

// PromptParams is the params for "session/prompt" (client→agent).
type PromptParams struct {
	SessionId string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

// StopReason describes why an agent turn ended.
type StopReason string

const (
	StopReasonEndTurn         StopReason = "end_turn"
	StopReasonMaxTokens       StopReason = "max_tokens"
	StopReasonRefusal         StopReason = "refusal"
	StopReasonCancelled       StopReason = "cancelled"
	StopReasonMaxTurnRequests StopReason = "max_turn_requests"
)

// PromptResult is the response to "session/prompt".
type PromptResult struct {
	StopReason StopReason      `json:"stopReason"`
	Meta       json.RawMessage `json:"_meta,omitempty"`
}

// SessionCancelParams is the params for "session/cancel" notification.
type SessionCancelParams struct {
	SessionId string `json:"sessionId"`
}

// ----------------------------------------------------------------------------
// Session updates (notifications: session/update)
// ----------------------------------------------------------------------------

// SessionUpdateKind is the discriminant for SessionUpdate.
type SessionUpdateKind string

const (
	SessionUpdateKindUserMessageChunk        SessionUpdateKind = "user_message_chunk"
	SessionUpdateKindAgentMessageChunk       SessionUpdateKind = "agent_message_chunk"
	SessionUpdateKindAgentThoughtChunk       SessionUpdateKind = "agent_thought_chunk"
	SessionUpdateKindToolCall                SessionUpdateKind = "tool_call"
	SessionUpdateKindToolCallUpdate          SessionUpdateKind = "tool_call_update"
	SessionUpdateKindPlan                    SessionUpdateKind = "plan"
	SessionUpdateKindPlanUpdate              SessionUpdateKind = "plan_update"
	SessionUpdateKindPlanRemoved             SessionUpdateKind = "plan_removed"
	SessionUpdateKindAvailableCommandsUpdate SessionUpdateKind = "available_commands_update"
	SessionUpdateKindSessionInfoUpdate       SessionUpdateKind = "session_info_update"
	SessionUpdateKindCurrentModeUpdate       SessionUpdateKind = "current_mode_update"
	SessionUpdateKindConfigOptionUpdate      SessionUpdateKind = "config_option_update"
	SessionUpdateKindCompactionUpdate        SessionUpdateKind = "compaction_update"
	SessionUpdateKindCompactionSummaryChunk  SessionUpdateKind = "compaction_summary_chunk"
	SessionUpdateKindNotice                  SessionUpdateKind = "notice"

	// Claude ACP AIR extension updates. These are carried over ACP's standard
	// session/update notification but are not part of the core ACP union.
	SessionUpdateKindCursorUpdate         SessionUpdateKind = "cursor_update"
	SessionUpdateKindAsyncTaskSpawned     SessionUpdateKind = "async_task_spawned"
	SessionUpdateKindAsyncTaskProgress    SessionUpdateKind = "async_task_progress"
	SessionUpdateKindAsyncTaskStateUpdate SessionUpdateKind = "async_task_state_update"
)

// ToolCallStatus describes the lifecycle state of a tool call.
type ToolCallStatus string

const (
	ToolCallStatusRunning   ToolCallStatus = "running"
	ToolCallStatusSuccess   ToolCallStatus = "success"
	ToolCallStatusError     ToolCallStatus = "error"
	ToolCallStatusCancelled ToolCallStatus = "cancelled"
)

// PlanEntry is a single entry in an ACP plan update.
// See ACP spec: sessionUpdate="plan" entries field.
type PlanEntry struct {
	Content  string `json:"content"`
	Status   string `json:"status"`   // "pending", "in_progress", "completed", "cancelled"
	Priority string `json:"priority"` // "high", "medium", "low"
}

// Plan is a complete, identified list of items or Markdown document.
type Plan struct {
	Type    string       `json:"type"`
	ID      string       `json:"planId"`
	Entries *[]PlanEntry `json:"entries,omitempty"`
	Content *string      `json:"content,omitempty"`
	Path    string       `json:"path,omitempty"`
}

// SessionUpdate is a discriminated union; Kind determines which fields apply.
type SessionUpdate struct {
	// Discriminant field
	Kind     SessionUpdateKind `json:"sessionUpdate"`
	Subagent *SubagentEvent    `json:"subagent,omitempty"`

	// agent_message_chunk / user_message_chunk / agent_thought_chunk
	// Content is a ContentBlock object (not a string) per ACP spec.
	Content json.RawMessage `json:"content,omitempty"`

	// tool_call
	ToolCallId string      `json:"toolCallId,omitempty"`
	ToolKind   string      `json:"kind,omitempty"` // e.g. "bash", "edit", ...
	RawInput   interface{} `json:"rawInput,omitempty"`

	// tool_call_update
	Status    ToolCallStatus  `json:"status,omitempty"`
	RawOutput interface{}     `json:"rawOutput,omitempty"`
	Terminal  *TerminalOutput `json:"terminalOutput,omitempty"`

	// plan – ACP sends entries (structured list), not a plain string.
	Entries []PlanEntry `json:"entries,omitempty"`

	// plan_update / plan_removed
	Plan   *Plan  `json:"plan,omitempty"`
	PlanID string `json:"planId,omitempty"`

	// session_info_update
	Meta        json.RawMessage   `json:"_meta,omitempty"`
	Title       string            `json:"title,omitempty"`
	FileChanges *FileChangeReport `json:"fileChanges,omitempty"`

	// current_mode_update
	Mode string `json:"mode,omitempty"`

	// config_option_update
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`

	// ACP AIR asyncTasks extension.
	AsyncCanStop *bool  `json:"canStop,omitempty"`
	AsyncTaskId  string `json:"asyncTaskId,omitempty"`
	AsyncState   string `json:"state,omitempty"`

	// cursor_update
	CursorID           string                       `json:"cursorId,omitempty"`
	CursorCapabilities map[string]*CapabilityMarker `json:"capabilities,omitempty"`

	// Keep the complete compaction or notice payload so optional fields retain
	// their patch semantics and newer agents can send additional fields.
	sessionEvent json.RawMessage
	CompactionID string `json:"-"`

	Replayed bool `json:"-"`
	// BackgroundSubagent marks a negotiated AIR native child lifecycle update.
	BackgroundSubagent bool `json:"-"`
	// SourceSessionId is the owner carried by the inbound ACP notification. It
	// is not forwarded on the wire; the bridge uses it to reject cross-session
	// updates even while session/new or session/load is still completing.
	SourceSessionId string `json:"-"`
}

func (kind SessionUpdateKind) IsAsyncTask() bool {
	switch kind {
	case SessionUpdateKindAsyncTaskSpawned, SessionUpdateKindAsyncTaskProgress, SessionUpdateKindAsyncTaskStateUpdate:
		return true
	default:
		return false
	}
}

func (u *SessionUpdate) UnmarshalJSON(data []byte) error {
	var discriminant struct {
		Kind         SessionUpdateKind `json:"sessionUpdate"`
		CompactionID json.RawMessage   `json:"compactionId"`
	}
	if err := json.Unmarshal(data, &discriminant); err != nil {
		return err
	}
	switch discriminant.Kind {
	case SessionUpdateKindCompactionUpdate, SessionUpdateKindCompactionSummaryChunk, SessionUpdateKindNotice:
		*u = SessionUpdate{Kind: discriminant.Kind, sessionEvent: append(json.RawMessage(nil), data...)}
		if u.Kind != SessionUpdateKindNotice && len(discriminant.CompactionID) > 0 {
			_ = json.Unmarshal(discriminant.CompactionID, &u.CompactionID)
		}
		return nil
	default:
		type wireUpdate SessionUpdate
		var update wireUpdate
		if err := json.Unmarshal(data, &update); err != nil {
			return err
		}
		*u = SessionUpdate(update)
		if u.Kind.IsAsyncTask() || u.Kind == SessionUpdateKindCursorUpdate {
			u.sessionEvent = append(json.RawMessage(nil), data...)
		}
		return nil
	}
}

func (u SessionUpdate) MarshalJSON() ([]byte, error) {
	if u.sessionEvent != nil {
		return u.sessionEvent, nil
	}
	type wireUpdate SessionUpdate
	return json.Marshal(wireUpdate(u))
}

// SessionUpdateNotification is the params for the "session/update" notification
// sent from agent→client.
type SessionUpdateNotification struct {
	SessionId string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

// ContentBlockText is the text variant of a ContentBlock (type="text").
type ContentBlockText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ExtractTextContent extracts the text string from a raw ContentBlock JSON value.
// If the block is not a text block or is invalid, returns an empty string.
func ExtractTextContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var block ContentBlockText
	if err := json.Unmarshal(raw, &block); err != nil {
		return ""
	}
	if block.Type != "text" {
		return ""
	}
	return block.Text
}

// ----------------------------------------------------------------------------
// Permission request (agent→client bidirectional RPC)
// ----------------------------------------------------------------------------

// PermissionOption is one choice the user can make.
// Field names match the ACP spec: optionId (identifier) and name (display label).
type PermissionOption struct {
	Kind     string `json:"kind,omitempty"` // "allow_always", "allow_once", "reject_once"
	Name     string `json:"name"`           // human-readable display label
	OptionId string `json:"optionId"`       // machine identifier sent back in the response
}

// RequestPermissionToolCall contains the tool call details nested in RequestPermissionParams.
type RequestPermissionToolCall struct {
	ToolCallId string          `json:"toolCallId"`
	Kind       string          `json:"kind,omitempty"`     // e.g. "switch_mode" for ExitPlanMode
	RawInput   json.RawMessage `json:"rawInput,omitempty"` // raw tool input JSON
}

// RequestPermissionParams is the params for "session/request_permission"
// (agent→client request).
type RequestPermissionParams struct {
	SessionId string                    `json:"sessionId"`
	Options   []PermissionOption        `json:"options"`
	ToolCall  RequestPermissionToolCall `json:"toolCall"`
}

// RequestPermissionOutcome is the inner outcome object of RequestPermissionResult.
type RequestPermissionOutcome struct {
	Outcome  string `json:"outcome"`            // "selected" or "cancelled"
	OptionId string `json:"optionId,omitempty"` // set when outcome="selected"
}

// RequestPermissionResult is the response to "session/request_permission".
// The ACP spec requires: {outcome: {outcome: "selected", optionId: "<id>"}}
type RequestPermissionResult struct {
	Outcome RequestPermissionOutcome `json:"outcome"`
}

// ----------------------------------------------------------------------------
// Filesystem requests (agent→client bidirectional RPC)
// ----------------------------------------------------------------------------

// FsReadTextFileParams is the params for "fs/read_text_file".
type FsReadTextFileParams struct {
	SessionId string  `json:"sessionId"`
	Path      string  `json:"path"`
	Line      *uint32 `json:"line,omitempty"`
	Limit     *uint32 `json:"limit,omitempty"`
}

// FsReadTextFileResult is the result of "fs/read_text_file".
type FsReadTextFileResult struct {
	Content string `json:"content"`
}

// FsWriteTextFileParams is the params for "fs/write_text_file".
type FsWriteTextFileParams struct {
	SessionId string `json:"sessionId"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}

// FsWriteTextFileResult is the result of "fs/write_text_file".
type FsWriteTextFileResult struct{}
