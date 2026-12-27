package acp

import "encoding/json"

// AIR v1 sends lifecycle records from the immediate parent. Normalize them
// before ownership and replay handling so both dialects share the session tree.
func (c *Client) normalizeAIRSubagentLocked(parent string, raw json.RawMessage, terminal bool) json.RawMessage {
	var wire struct {
		ID     string  `json:"subagentSessionId"`
		Name   *string `json:"name"`
		Task   *string `json:"task"`
		Prompt *string `json:"prompt"`
		State  string  `json:"state"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.ID == "" {
		return nil
	}

	state := map[string]string{"state": "running"}
	patch := map[string]any{
		"sessionUpdate": "subagent_update",
		"sessionId":     wire.ID,
		"capabilities":  nil,
		"state":         state,
	}
	if terminal {
		child, known := c.children[wire.ID]
		if !known || child.parent != parent {
			return nil
		}
		state["state"] = "idle"
		switch wire.State {
		case "completed":
			state["stopReason"] = "end_turn"
		case "failed":
			state["stopReason"] = "error"
		case "cancelled":
			state["stopReason"] = "cancelled"
		case "disconnected":
			state["state"] = "unknown"
		default:
			return nil
		}
	} else {
		if wire.Name != nil {
			patch["title"] = wire.Name
		}
		if wire.Prompt != nil {
			patch["description"] = wire.Prompt
		} else if wire.Task != nil {
			patch["description"] = wire.Task
		}
	}
	normalized, _ := json.Marshal(patch)
	return normalized
}
