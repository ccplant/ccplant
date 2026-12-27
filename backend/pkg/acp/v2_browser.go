package acp

import (
	"encoding/json"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

const V2BrowserViewQuery = "view=browser"

// v2BrowserJournal is rebuilt from committed native events. Its cursor counts
// browser notifications, since a native event can yield zero or several.
type v2BrowserJournal struct {
	terminal *DisplayTerminalProjection
	tools    map[string]struct{}
	events   []v2Event
	cursor   uint64
}

func (b *v2BrowserJournal) reset(sessionID string, cursor uint64) {
	*b = v2BrowserJournal{
		terminal: NewDisplayTerminalProjection(sessionID),
		cursor:   cursor,
		tools:    make(map[string]struct{}),
	}
}

func (b *v2BrowserJournal) append(message jsonrpc.Message) {
	b.cursor++
	b.events = append(b.events, v2Event{Sequence: b.cursor, Message: message})
}

func (b *v2BrowserJournal) display(update DisplayTerminalUpdate) {
	params, err := json.Marshal(update)
	if err == nil {
		b.append(jsonrpc.Message{JSONRPC: "2.0", Method: DisplayTerminalMethod, Params: params})
	}
}

func (b *v2BrowserJournal) project(events []v2Event) {
	for _, event := range events {
		first := len(b.events)
		b.projectMessage(event.Message)
		if len(event.Work) == 0 {
			continue
		}
		if first == len(b.events) {
			b.append(jsonrpc.Message{JSONRPC: "2.0", Method: "_ccplant/background_work"})
		}
		b.events[first].Work = event.Work
	}
}

func (b *v2BrowserJournal) projectMessage(message jsonrpc.Message) {
	switch message.Method {
	case "session/baseline":
		b.terminal.Reopen(b.terminal.sessionID)
		b.append(message)
	case "session/closed":
		b.append(message)
		for _, update := range b.terminal.Dispose(b.terminal.sessionID) {
			b.display(update)
		}
	case "session/update":
		var update SessionUpdateV2Params
		var kind struct {
			Name string `json:"sessionUpdate"`
		}
		if json.Unmarshal(message.Params, &update) != nil || update.SessionID != b.terminal.sessionID ||
			json.Unmarshal(update.Update.data, &kind) != nil {
			return
		}
		switch kind.Name {
		case "tool_call", "tool_call_update":
			b.tool(message, update, kind.Name)
		case "terminal_update", "terminal_output_chunk":
			// The browser consumes sanitized text and metadata.
		default:
			b.append(message)
		}
		if projected := b.terminal.Apply(update); projected != nil {
			b.display(*projected)
		}
	}
}

// v2 reports new tools as upserts. The chat creates a tool card from tool_call
// and uses subsequent updates for progress, input and results.
func (b *v2BrowserJournal) tool(message jsonrpc.Message, update SessionUpdateV2Params, kind string) {
	var fields struct {
		ID     string `json:"toolCallId"`
		Status string `json:"status"`
	}
	if json.Unmarshal(update.Update.data, &fields) != nil || fields.ID == "" {
		return
	}
	_, exists := b.tools[fields.ID]
	b.tools[fields.ID] = struct{}{}
	if kind == "tool_call" || exists {
		b.append(message)
		return
	}

	var tool, params map[string]json.RawMessage
	if json.Unmarshal(update.Update.data, &tool) != nil || json.Unmarshal(message.Params, &params) != nil {
		return
	}
	tool["sessionUpdate"] = json.RawMessage(`"tool_call"`)
	params["update"], _ = json.Marshal(tool)
	created := message
	created.Params, _ = json.Marshal(params)
	b.append(created)
	if fields.Status != "" && fields.Status != "pending" {
		b.append(message)
	}
}
