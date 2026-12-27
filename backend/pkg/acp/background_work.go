package acp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

type workRef struct {
	Type       string `json:"type"`
	ToolCallID string `json:"toolCallId,omitempty"`
	TerminalID string `json:"terminalId,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	ID         string `json:"id,omitempty"`
}

func (r workRef) id() string {
	switch r.Type {
	case "tool_call":
		return r.ToolCallID
	case "terminal":
		return r.TerminalID
	case "subagent":
		return r.SessionID
	default:
		return r.ID
	}
}

func (r workRef) canonical() workRef {
	switch r.Type {
	case "tool_call":
		return workRef{Type: r.Type, ToolCallID: r.ToolCallID}
	case "terminal":
		return workRef{Type: r.Type, TerminalID: r.TerminalID}
	case "subagent":
		return workRef{Type: r.Type, SessionID: r.SessionID}
	default:
		return workRef{Type: r.Type, ID: r.ID}
	}
}

type v2WorkUpdate struct {
	Kind string `json:"sessionUpdate"`
	workRef
	State      json.RawMessage `json:"state"`
	StopReason string          `json:"stopReason"`
	Error      *struct {
		Message string `json:"message"`
	} `json:"error"`
	Background   json.RawMessage `json:"background"`
	Status       string          `json:"status"`
	Title        string          `json:"title"`
	Command      string          `json:"command"`
	Description  string          `json:"description"`
	Capabilities json.RawMessage `json:"capabilities"`
	Content      json.RawMessage `json:"content"`
	Output       json.RawMessage `json:"output"`
	Data         json.RawMessage `json:"data"`
	ExitStatus   *struct {
		Code   *int64 `json:"exitCode"`
		Signal string `json:"signal"`
	} `json:"exitStatus"`
}

// backgroundWork tracks a v2 entity independently of foreground state.
type backgroundWork struct {
	state        string
	canStop      bool
	stopping     bool
	name         string
	detail       string
	outcome      string
	output       string
	listedBefore bool
}

// V2Background projects one session's ordered wire updates. The runtime
// serializes calls alongside its journal and persists emitted updates in that
// same transaction. The zero value is ready for a new session.
type V2Background struct {
	SessionID  string
	events     []BackgroundWorkEvent
	foreground string
	generation uint64
	entities   map[workRef]backgroundWork
	listed     map[workRef]struct{}
}

// BackgroundWorkEvent is a ccplant UI projection alongside the native event.
type BackgroundWorkEvent struct {
	Kind       string  `json:"sessionUpdate"`
	ID         string  `json:"asyncTaskId,omitempty"`
	Type       string  `json:"workType,omitempty"`
	State      string  `json:"state"`
	Name       string  `json:"name,omitempty"`
	Summary    *string `json:"summary,omitempty"`
	Error      string  `json:"error,omitempty"`
	CanStop    bool    `json:"canStop"`
	Stopping   bool    `json:"stopping,omitempty"`
	StopReason string  `json:"stopReason,omitempty"`
}

func (v2 *V2Background) publishWork(ref workRef, work backgroundWork, confirmed bool) {
	state := work.state
	if !confirmed && !terminalWorkState(state) {
		state = "unconfirmed"
	}
	if state == "" {
		state = "running"
	}
	v2.events = append(v2.events, BackgroundWorkEvent{
		Kind: "background_work_update", Type: ref.Type, ID: ref.id(), State: state,
		Name: work.name, Summary: &work.detail, Error: work.outcome,
		CanStop:  confirmed && work.canStop && !work.stopping && !terminalWorkState(state),
		Stopping: confirmed && work.stopping && !terminalWorkState(state),
	})
}

// Observe applies an accepted root-session update after transport ordering and
// deduplication. Historical replay may build the timeline; call Suspend at the
// replay boundary before applying the current entity observations and state.
func (v2 *V2Background) Observe(params SessionUpdateV2Params) []BackgroundWorkEvent {
	if params.SessionID == "" || params.SessionID != v2.SessionID {
		return nil
	}
	return v2.observe(params.Update.data)
}

func (v2 *V2Background) observe(raw json.RawMessage) []BackgroundWorkEvent {
	v2.events = nil
	var header struct {
		Kind string `json:"sessionUpdate"`
	}
	if json.Unmarshal(raw, &header) != nil {
		return nil
	}
	switch header.Kind {
	case "state_update", "tool_call_update", "tool_call", "terminal_update", "terminal_output_chunk", "subagent_update":
	default:
		return nil
	}
	var update v2WorkUpdate
	if json.Unmarshal(raw, &update) != nil {
		return nil
	}
	switch header.Kind {
	case "state_update":
		v2.applyState(update)
		return v2.events
	case "tool_call_update", "tool_call":
		update.Type = "tool_call"
	case "terminal_update", "terminal_output_chunk":
		update.Type = "terminal"
	case "subagent_update":
		update.Type = "subagent"
	default:
		return nil
	}
	v2.applyEntity(update)
	return v2.events
}

func stateName(raw json.RawMessage) string {
	var state string
	_ = json.Unmarshal(raw, &state)
	if state == "" {
		return "unknown"
	}
	return state
}

func (v2 *V2Background) applyState(update v2WorkUpdate) {
	state := stateName(update.State)
	var refs []workRef
	if len(update.Background) > 0 {
		_ = json.Unmarshal(update.Background, &refs)
	}
	completed := state == "idle" && (v2.foreground == "running" || v2.foreground == "requires_action")
	reason := ""
	if completed {
		reason = update.StopReason
	}
	if v2.foreground != state || completed {
		v2.events = append(v2.events, BackgroundWorkEvent{Kind: "background_foreground_state", State: state, StopReason: reason})
	}
	v2.foreground = state
	next := make(map[workRef]struct{})
	for i, ref := range refs {
		switch ref.Type {
		case "tool_call", "terminal", "subagent":
			if ref.id() == "" {
				continue
			}
			ref = ref.canonical()
		default:
			if ref.Type == "" {
				ref.Type = "unknown"
			}
			if ref.id() == "" {
				ref.ID = fmt.Sprintf("%s %d", ref.Type, i+1)
			}
		}
		if _, duplicate := next[ref]; duplicate {
			continue
		}
		next[ref] = struct{}{}
		// Publish a full observation on first appearance or re-listing.
		if _, present := v2.listed[ref]; !present {
			work := v2.entities[ref]
			work.listedBefore = true
			if v2.entities == nil {
				v2.entities = make(map[workRef]backgroundWork)
			}
			v2.entities[ref] = work
			v2.publishWork(ref, work, true)
		}
	}
	for _, ref := range sortedWorkRefs(v2.listed) {
		if _, stays := next[ref]; !stays && !terminalWorkState(v2.entities[ref].state) {
			v2.publishWork(ref, v2.entities[ref], false)
		}
	}
	v2.listed = next
}

func (v2 *V2Background) applyEntity(update v2WorkUpdate) {
	ref := update.canonical()
	if ref.id() == "" {
		return
	}
	if v2.entities == nil {
		v2.entities = make(map[workRef]backgroundWork)
	}
	work := v2.entities[ref]
	if terminalWorkState(work.state) && ref.Type == "tool_call" {
		return
	}
	if update.Title != "" {
		work.name = update.Title
	}
	if update.Command != "" {
		work.name = update.Command
	}
	if update.Description != "" {
		work.detail = update.Description
	}
	if update.Capabilities != nil {
		var capabilities struct {
			Cancel json.RawMessage `json:"cancel"`
		}
		_ = json.Unmarshal(update.Capabilities, &capabilities)
		work.canStop = bytes.HasPrefix(bytes.TrimSpace(capabilities.Cancel), []byte("{"))
	}
	switch ref.Type {
	case "tool_call":
		switch update.Status {
		case "pending":
			work.state = "queued"
		case "paused", "completed", "cancelled", "failed":
			work.state = update.Status
		case "":
		default:
			work.state = "running"
		}
		if update.Content != nil {
			work.detail = workText(update.Content)
		}
	case "terminal":
		var output *struct {
			Data []byte `json:"data"`
		}
		if json.Unmarshal(update.Output, &output) == nil && output != nil {
			work.output = boundedOutput(string(output.Data))
		}
		var chunk []byte
		if json.Unmarshal(update.Data, &chunk) == nil {
			work.output = boundedOutput(work.output + string(chunk))
		}
		work.detail = strings.ToValidUTF8(work.output, "�")
		if exit := update.ExitStatus; exit != nil && !terminalWorkState(work.state) {
			work.state = "exited"
			switch {
			case exit.Signal != "":
				work.state = "failed"
				work.outcome = "Terminated by " + exit.Signal
			case exit.Code != nil && *exit.Code != 0:
				work.state = "failed"
				work.outcome = fmt.Sprintf("Exited with code %d", *exit.Code)
			case exit.Code != nil:
				work.state = "completed"
			}
		}
	case "subagent":
		if update.State != nil {
			var child v2WorkUpdate
			work.state = "unconfirmed"
			work.outcome = ""
			if json.Unmarshal(update.State, &child) == nil {
				switch stateName(child.State) {
				case "running", "requires_action":
					work.state = stateName(child.State)
				case "idle":
					work.state = "running"
					var workList []json.RawMessage
					if json.Unmarshal(child.Background, &workList) == nil && workList != nil && len(workList) == 0 {
						work.state = "completed"
						switch child.StopReason {
						case "error":
							work.state = "failed"
							if child.Error != nil {
								work.outcome = child.Error.Message
							}
						case "cancelled":
							work.state = "cancelled"
						}
					}
				}
			}
		}
	}
	previous := v2.entities[ref]
	v2.entities[ref] = work
	_, listed := v2.listed[ref]
	if work != previous && (listed || (work.listedBefore && terminalWorkState(work.state))) {
		v2.publishWork(ref, work, listed)
	}
}

func workText(raw json.RawMessage) string {
	var blocks []struct {
		Type    string `json:"type"`
		Content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var text strings.Builder
	for _, block := range blocks {
		if block.Type == "content" && block.Content.Type == "text" {
			text.WriteString(block.Content.Text)
		}
	}
	return tailText(text.String())
}

func boundedOutput(output string) string {
	const limit = 4096
	if len(output) > limit {
		return output[len(output)-limit:]
	}
	return output
}

func tailText(text string) string {
	const limit = 4096
	runes := []rune(text)
	if len(runes) > limit {
		return "…" + string(runes[len(runes)-limit:])
	}
	return text
}

// Suspend clears live ownership at a resume, disconnect, or replay boundary.
// Apply fresh entity observations and a state snapshot to confirm survivors.
func (v2 *V2Background) Suspend() []BackgroundWorkEvent {
	v2.events = nil
	if v2.foreground != "suspended" {
		v2.events = append(v2.events, BackgroundWorkEvent{Kind: "background_foreground_state", State: "suspended"})
	}
	v2.generation++
	v2.foreground = "suspended"
	v2.entities = nil
	v2.listed = nil
	return v2.events
}

// Clone isolates a staged journal transaction from the committed projection.
func (v2 V2Background) Clone() V2Background {
	v2.entities = maps.Clone(v2.entities)
	v2.listed = maps.Clone(v2.listed)
	v2.events = nil
	return v2
}

func sortedWorkRefs(refs map[workRef]struct{}) []workRef {
	return slices.SortedFunc(maps.Keys(refs), func(a, b workRef) int {
		return cmp.Or(strings.Compare(a.Type, b.Type), strings.Compare(a.id(), b.id()))
	})
}

// Busy reports confirmed work that should keep the runtime active. Pending
// and paused tasks remain listed and can still be cancelled.
func (v2 *V2Background) Busy() bool {
	if v2.foreground != "" && v2.foreground != "idle" && v2.foreground != "suspended" {
		return true
	}
	for ref := range v2.listed {
		switch v2.entities[ref].state {
		case "queued", "paused":
		default:
			return true
		}
	}
	return false
}

// PrepareCancel reserves one listed entity's cancellation under the state
// lock. Send the request outside that lock and invoke finish under the lock.
// Acceptance records the pending request. The entity update owns the outcome.
func (v2 *V2Background) PrepareCancel(kind, id string) (call V2WorkCancellation, finish func(*V2Background, bool) []BackgroundWorkEvent, err error) {
	ref := workRef{Type: kind}
	call = V2WorkCancellation{params: map[string]string{"sessionId": v2.SessionID}}
	switch kind {
	case "tool_call":
		ref.ToolCallID = id
		call.method = "tool_call/cancel"
		call.params["toolCallId"] = id
	case "terminal":
		ref.TerminalID = id
		call.method = "terminal/cancel"
		call.params["terminalId"] = id
	case "subagent":
		ref.SessionID = id
		call.method = "session/cancel"
		call.params["sessionId"] = id
	default:
		return V2WorkCancellation{}, nil, errWorkNotCancellable
	}
	work := v2.entities[ref]
	_, listed := v2.listed[ref]
	if id == "" || !listed || !work.canStop || work.stopping || terminalWorkState(work.state) {
		return V2WorkCancellation{}, nil, errWorkNotCancellable
	}
	work.stopping = true
	v2.entities[ref] = work
	generation, sessionID := v2.generation, v2.SessionID
	return call, func(current *V2Background, accepted bool) []BackgroundWorkEvent {
		if current.generation != generation || current.SessionID != sessionID {
			return nil
		}
		work, present := current.entities[ref]
		if !present {
			return nil
		}
		if !accepted {
			work.stopping = false
			current.entities[ref] = work
			return nil
		}
		_, listed := current.listed[ref]
		if !listed || terminalWorkState(work.state) {
			return nil
		}
		current.events = nil
		current.publishWork(ref, work, true)
		return current.events
	}, nil
}

type V2WorkCancellation struct {
	method string
	params map[string]string
}

func (c V2WorkCancellation) Send(ctx context.Context, rpc *jsonrpc.Client) (json.RawMessage, error) {
	if c.method == "session/cancel" {
		return json.RawMessage("{}"), rpc.Notify(c.method, c.params)
	}
	return rpc.Call(ctx, c.method, c.params)
}

var errWorkNotCancellable = &jsonrpc.RPCError{Code: -32602, Message: "background work cannot be cancelled"}

func terminalWorkState(state string) bool {
	return state == "completed" || state == "failed" || state == "cancelled" || state == "exited"
}
