package bridge

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

// lifecycleGuard protects the persisted transcript from delayed, duplicate, or
// foreign lifecycle updates. ACP tool calls have an explicit toolCallId. Plan
// entries do not have an ID in the protocol, so their ownership is the stable
// pair (snapshot position, content).
type lifecycleGuard struct {
	mu              sync.Mutex
	tools           map[string]lifecycleRecord
	plans           map[string]string
	planFingerprint string
}

type lifecycleRecord struct {
	status         string
	fingerprint    string
	terminal       *terminalState
	terminalClosed bool
}

func newLifecycleGuard() *lifecycleGuard {
	return &lifecycleGuard{
		tools: make(map[string]lifecycleRecord),
		plans: make(map[string]string),
	}
}

func (g *lifecycleGuard) runningToolCallIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	ids := make([]string, 0, len(g.tools))
	for id, record := range g.tools {
		if record.status == "running" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (g *lifecycleGuard) accept(update acp.SessionUpdate) bool {
	return g.acceptUpdate(&update)
}

func (g *lifecycleGuard) acceptUpdate(update *acp.SessionUpdate) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch update.Kind {
	case acp.SessionUpdateKindToolCall:
		return g.acceptToolCall(update, takeTerminalMetadata(update))
	case acp.SessionUpdateKindToolCallUpdate:
		return g.acceptToolCallUpdate(update, takeTerminalMetadata(update))
	case acp.SessionUpdateKindPlan:
		return g.acceptPlan(*update)
	default:
		return true
	}
}

func (g *lifecycleGuard) acceptToolCall(update *acp.SessionUpdate, metadata terminalMetadata) bool {
	if update.ToolCallId == "" {
		return false
	}
	fingerprint := lifecycleFingerprint(*update)
	if _, exists := g.tools[update.ToolCallId]; exists {
		return false
	}
	status := normalizeToolStatus(string(update.Status))
	if status == "" {
		status = "running"
	}
	if status != "running" {
		return false
	}
	record := lifecycleRecord{status: status, fingerprint: fingerprint}
	record.applyTerminal(update, metadata)
	g.tools[update.ToolCallId] = record
	return true
}

func (g *lifecycleGuard) acceptToolCallUpdate(update *acp.SessionUpdate, metadata terminalMetadata) bool {
	if update.ToolCallId == "" {
		return false
	}
	previous, exists := g.tools[update.ToolCallId]
	if !exists {
		return false
	}
	fingerprint := lifecycleFingerprint(*update)
	if previous.fingerprint == fingerprint && metadata == (terminalMetadata{}) {
		return false
	}
	next := normalizeToolStatus(string(update.Status))
	if next != "" {
		if isTerminalToolStatus(previous.status) && next != previous.status {
			return false
		}
		if previous.status == "running" && next != "running" && !isTerminalToolStatus(next) {
			return false
		}
		previous.status = next
	}
	previous.fingerprint = fingerprint
	previous.applyTerminal(update, metadata)
	g.tools[update.ToolCallId] = previous
	return true
}

func (record *lifecycleRecord) applyTerminal(update *acp.SessionUpdate, metadata terminalMetadata) {
	if record.terminalClosed {
		update.Terminal = nil
		return
	}
	// Rebuild a running terminal from its validated events after a restart.
	if event := update.Terminal; event != nil {
		if isTerminalToolStatus(record.status) {
			record.terminal = nil
			record.terminalClosed = true
			return
		}
		if record.terminal == nil {
			record.terminal = &terminalState{id: event.ID}
		}
		state := record.terminal
		state.command, state.cwd = event.Command, event.Cwd
		state.exited, state.exitCode, state.signal = event.Exited, event.ExitCode, event.Signal
		state.truncated = event.Truncated
		if state.output.Len()+len(event.Data) <= maxTerminalOutput {
			state.output.WriteString(event.Data)
		}
		return
	}
	if record.terminal == nil {
		var id string
		switch {
		case metadata.Info != nil:
			id = metadata.Info.ID
		case metadata.Delta != nil && metadata.Delta.ID == update.ToolCallId:
			id = update.ToolCallId
		case metadata.Output != nil && metadata.Output.ID == update.ToolCallId:
			id = update.ToolCallId
		default:
			return
		}
		record.terminal = &terminalState{id: id}
	}
	finished := isTerminalToolStatus(record.status)
	record.terminal.apply(update, metadata, finished)
	if finished {
		// Release the accumulated transcript once it is in persisted history.
		record.terminal = nil
		record.terminalClosed = true
	}
}

func (g *lifecycleGuard) acceptPlan(update acp.SessionUpdate) bool {
	fingerprint := lifecycleFingerprint(update)
	if fingerprint == g.planFingerprint {
		return false
	}
	next := make(map[string]string, len(update.Entries))
	for index, entry := range update.Entries {
		status := normalizePlanStatus(entry.Status)
		if status == "" {
			return false
		}
		key := fmt.Sprintf("%d\x00%s", index, entry.Content)
		if previous, exists := g.plans[key]; exists && !validPlanTransition(previous, status) {
			return false
		}
		next[key] = status
	}
	for key, status := range next {
		g.plans[key] = status
	}
	g.planFingerprint = fingerprint
	return true
}

func normalizeToolStatus(status string) string {
	switch status {
	case "", "pending", "in_progress", "running":
		if status == "" {
			return ""
		}
		return "running"
	case "completed", "success":
		return "success"
	case "failed", "error":
		return "error"
	case "cancelled", "canceled":
		return "cancelled"
	default:
		return "invalid"
	}
}

func isTerminalToolStatus(status string) bool {
	return status == "success" || status == "error" || status == "cancelled"
}

func normalizePlanStatus(status string) string {
	switch status {
	case "pending", "in_progress", "completed", "cancelled":
		return status
	default:
		return ""
	}
}

func validPlanTransition(previous, next string) bool {
	if previous == next {
		return true
	}
	switch previous {
	case "pending":
		return next == "in_progress" || next == "cancelled"
	case "in_progress":
		return next == "completed" || next == "cancelled"
	default:
		return false
	}
}

func lifecycleFingerprint(update acp.SessionUpdate) string {
	if update.Kind == acp.SessionUpdateKindToolCall || update.Kind == acp.SessionUpdateKindToolCallUpdate {
		if status := normalizeToolStatus(string(update.Status)); status != "" {
			update.Status = acp.ToolCallStatus(status)
		}
	}
	if rawInput, ok := update.RawInput.(json.RawMessage); ok && len(rawInput) > 0 && json.Valid(rawInput) {
		var input any
		if err := json.Unmarshal(rawInput, &input); err == nil {
			if canonical, err := json.Marshal(input); err == nil {
				update.RawInput = canonical
			}
		}
	}
	raw, _ := json.Marshal(update)
	return string(raw)
}
