package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/internal/terminaltext"
)

type displayTerminal struct {
	metadata TerminalOutput
	size     *terminalSize
	retained int
	revision int
	escape   terminaltext.Sanitizer
	pending  []byte
	disposed bool
}

type terminalSize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// displayTerminalEvent is the browser projection of an agent-owned terminal.
// Metadata is complete, while data appends unless reset is set.
type displayTerminalEvent struct {
	TerminalOutput
	Size     *terminalSize `json:"size,omitempty"`
	Revision int           `json:"revision"`
	Reset    bool          `json:"reset,omitempty"`
	Disposed bool          `json:"disposed,omitempty"`
}

// DisplayTerminalMethod is a server-generated browser notification method.
// Agent notifications never use this namespace.
const DisplayTerminalMethod = "_ccplant/display_terminal"

// DisplayTerminalUpdate is the payload for DisplayTerminalMethod.
type DisplayTerminalUpdate struct {
	SessionID   string                `json:"sessionId"`
	Terminal    *displayTerminalEvent `json:"displayTerminal,omitempty"`
	ToolCallID  string                `json:"toolCallId,omitempty"`
	TerminalIDs *[]string             `json:"displayTerminalIds,omitempty"`
}

type terminalReference struct {
	Type string `json:"type"`
	ID   string `json:"terminalId"`
}

type displayTerminalFields struct {
	Kind       string          `json:"sessionUpdate"`
	ID         string          `json:"terminalId"`
	ToolCallID string          `json:"toolCallId"`
	Content    json.RawMessage `json:"content"`
	Data       json.RawMessage `json:"data"`
	Command    json.RawMessage `json:"command"`
	Cwd        json.RawMessage `json:"cwd"`
	Size       json.RawMessage `json:"size"`
	Output     json.RawMessage `json:"output"`
	Exit       json.RawMessage `json:"exitStatus"`
}

// DisplayTerminalProjection converts ordered ACP v2 notifications into the
// sanitized events consumed by the chat. One projection belongs to one ACP
// session. Its caller serializes access and supplies accepted journal events in
// sequence order, including on replay. The raw journal remains authoritative.
type DisplayTerminalProjection struct {
	sessionID string
	terminals map[string]*displayTerminal
	refs      map[string][]string
	disposed  bool
}

func NewDisplayTerminalProjection(sessionID string) *DisplayTerminalProjection {
	return &DisplayTerminalProjection{sessionID: sessionID}
}

// Apply returns a browser update for the established session. Wire events
// and the projection should be kept separate: raw output belongs in the
// native journal, while the browser uses only the sanitized projection.
func (state *DisplayTerminalProjection) Apply(update SessionUpdateV2Params) *DisplayTerminalUpdate {
	if state.sessionID == "" || update.SessionID != state.sessionID || state.disposed {
		return nil
	}
	raw, err := update.Update.MarshalJSON()
	var fields displayTerminalFields
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	event := state.apply(fields)
	if event != nil {
		event.SessionID = state.sessionID
	}
	return event
}

// Dispose handles an accepted session/close. It releases display buffers
// while preserving the browser transcript and reserving IDs already seen.
func (state *DisplayTerminalProjection) Dispose(sessionID string) []DisplayTerminalUpdate {
	if sessionID == "" || sessionID != state.sessionID || state.disposed {
		return nil
	}
	state.disposed = true
	ids := make([]string, 0, len(state.terminals))
	for id, terminal := range state.terminals {
		if !terminal.disposed {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	events := make([]DisplayTerminalUpdate, 0, len(ids))
	for _, id := range ids {
		terminal := state.terminals[id]
		terminal.disposed = true
		terminal.escape = 0
		terminal.pending = nil
		event := terminal.event("", false)
		event.SessionID = state.sessionID
		events = append(events, *event)
	}
	return events
}

// Reopen allows new terminals after that same ACP session resumes.
// Previously disposed IDs remain reserved.
func (state *DisplayTerminalProjection) Reopen(sessionID string) {
	if sessionID == state.sessionID {
		state.disposed = false
	}
}

func validDisplayTerminalID(id string) bool {
	return id != "" && len(id) <= 256
}

func (state *DisplayTerminalProjection) apply(fields displayTerminalFields) *DisplayTerminalUpdate {
	switch fields.Kind {
	case "tool_call", "tool_call_update", "tool_call_content_chunk":
		return state.applyReferences(fields)
	case "terminal_update", "terminal_output_chunk":
	default:
		return nil
	}
	if !validDisplayTerminalID(fields.ID) {
		return nil
	}
	if fields.Kind == "terminal_output_chunk" {
		chunk, ok := decodeDisplayTerminalBytes(fields.Data)
		if !ok {
			return nil
		}
		terminal := state.get(fields.ID)
		if terminal.disposed {
			return nil
		}
		wasTruncated := terminal.metadata.Truncated
		data := terminal.appendOutput(chunk)
		if data == "" && wasTruncated == terminal.metadata.Truncated {
			return nil
		}
		return terminal.event(data, false)
	}

	terminal := state.get(fields.ID)
	if terminal.disposed {
		return nil
	}
	patchTerminalLabel(fields.Command, &terminal.metadata.Command)
	patchTerminalLabel(fields.Cwd, &terminal.metadata.Cwd)
	if len(fields.Size) != 0 {
		var size *terminalSize
		if json.Unmarshal(fields.Size, &size) == nil && (size == nil || (size.Cols > 0 && size.Rows > 0)) {
			terminal.size = size
		}
	}
	if len(fields.Exit) != 0 {
		var exit *struct {
			Code   *int    `json:"exitCode"`
			Signal *string `json:"signal"`
		}
		if json.Unmarshal(fields.Exit, &exit) == nil {
			terminal.metadata.Exited = exit != nil
			terminal.metadata.ExitCode = nil
			terminal.metadata.Signal = nil
			if exit != nil {
				terminal.metadata.ExitCode = exit.Code
				if exit.Signal != nil {
					signal := terminaltext.CleanLabel(*exit.Signal)
					terminal.metadata.Signal = &signal
				}
			}
		}
	}

	var output *struct {
		Data json.RawMessage `json:"data"`
	}
	var snapshot []byte
	reset := len(fields.Output) != 0 && json.Unmarshal(fields.Output, &output) == nil
	if reset && output != nil {
		snapshot, reset = decodeDisplayTerminalBytes(output.Data)
	}
	var data string
	if reset {
		terminal.pending = nil
		terminal.escape = 0
		terminal.retained = 0
		terminal.metadata.Truncated = false
		data = terminal.appendOutput(snapshot)
	}
	return terminal.event(data, reset)
}

func (state *DisplayTerminalProjection) get(id string) *displayTerminal {
	if terminal := state.terminals[id]; terminal != nil {
		return terminal
	}
	if state.terminals == nil {
		state.terminals = make(map[string]*displayTerminal)
	}
	terminal := &displayTerminal{metadata: TerminalOutput{ID: id}}
	state.terminals[id] = terminal
	return terminal
}

func (state *DisplayTerminalProjection) applyReferences(fields displayTerminalFields) *DisplayTerminalUpdate {
	if !validDisplayTerminalID(fields.ToolCallID) || len(fields.Content) == 0 {
		return nil
	}
	var refs []terminalReference
	previous := state.refs[fields.ToolCallID]
	var ids []string
	if fields.Kind == "tool_call_content_chunk" {
		var ref terminalReference
		if json.Unmarshal(fields.Content, &ref) != nil {
			return nil
		}
		refs = []terminalReference{ref}
		ids = slices.Clone(previous)
	} else if json.Unmarshal(fields.Content, &refs) != nil {
		return nil
	}
	for _, ref := range refs {
		if ref.Type == "terminal" && validDisplayTerminalID(ref.ID) && !slices.Contains(ids, ref.ID) {
			state.get(ref.ID)
			ids = append(ids, ref.ID)
		}
	}
	if slices.Equal(previous, ids) {
		return nil
	}
	if state.refs == nil {
		state.refs = make(map[string][]string)
	}
	if len(ids) == 0 {
		delete(state.refs, fields.ToolCallID)
		ids = []string{}
	} else {
		state.refs[fields.ToolCallID] = ids
	}
	return &DisplayTerminalUpdate{ToolCallID: fields.ToolCallID, TerminalIDs: &ids}
}

func (terminal *displayTerminal) event(data string, reset bool) *DisplayTerminalUpdate {
	terminal.revision++
	event := displayTerminalEvent{
		TerminalOutput: terminal.metadata, Size: terminal.size, Reset: reset,
		Disposed: terminal.disposed, Revision: terminal.revision,
	}
	event.Data = data
	return &DisplayTerminalUpdate{Terminal: &event}
}

func (terminal *displayTerminal) appendOutput(chunk []byte) string {
	if terminal.metadata.Truncated {
		return ""
	}
	if len(terminal.pending) != 0 {
		chunk = append(terminal.pending, chunk...)
		terminal.pending = nil
	}
	// A valid but incomplete UTF-8 sequence can only occupy the last 3 bytes.
	if len(chunk) > 0 {
		for tail := len(chunk) - 1; tail >= 0 && len(chunk)-tail < utf8.UTFMax; tail-- {
			if utf8.RuneStart(chunk[tail]) {
				if !utf8.FullRune(chunk[tail:]) {
					terminal.pending = bytes.Clone(chunk[tail:])
					chunk = chunk[:tail]
				}
				break
			}
		}
	}
	data, truncated := terminal.escape.Clean(displayTerminalUTF8(chunk), terminaltext.MaxOutputBytes-terminal.retained)
	terminal.metadata.Truncated = truncated
	terminal.retained += len(data)
	return data
}

func decodeDisplayTerminalBytes(raw json.RawMessage) ([]byte, bool) {
	var encoded *string
	if json.Unmarshal(raw, &encoded) != nil || encoded == nil {
		return nil, false
	}
	data, err := base64.StdEncoding.DecodeString(*encoded)
	return data, err == nil
}

func patchTerminalLabel(raw json.RawMessage, label *string) {
	var value string
	if len(raw) != 0 && json.Unmarshal(raw, &value) == nil {
		*label = terminaltext.CleanLabel(value)
	}
}

// Recognize raw C1 controls in a byte stream as well as UTF-8-encoded ones.
// Other invalid bytes are displayed as replacement characters.
func displayTerminalUTF8(chunk []byte) string {
	if utf8.Valid(chunk) {
		return string(chunk)
	}
	var text strings.Builder
	for len(chunk) > 0 {
		r, width := utf8.DecodeRune(chunk)
		if r == utf8.RuneError && width == 1 && chunk[0] >= 0x80 && chunk[0] <= 0x9f {
			r = rune(chunk[0])
		}
		text.WriteRune(r)
		chunk = chunk[width:]
	}
	return text.String()
}
