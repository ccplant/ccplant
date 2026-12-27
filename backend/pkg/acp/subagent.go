package acp

import "encoding/json"

const SessionUpdateKindSubagentEvent SessionUpdateKind = "_ccplant_subagent_event"

// SubagentEvent preserves the source and wire payload inside the root's
// history stream, without running child events through root state reducers.
type SubagentEvent struct {
	SessionID string          `json:"sessionId"`
	Update    json.RawMessage `json:"update"`
}

type subagentSession struct {
	parent     string
	canCancel  bool
	active     bool
	airEnded   bool
	asyncTasks map[string]struct{}
}

// HasActiveSubagentWork reports live work for children owned by this root.
func (c *Client) HasActiveSubagentWork() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, child := range c.children {
		if child.active || len(child.asyncTasks) > 0 {
			return true
		}
	}
	return false
}

// RetainSubagents drops ownership of children removed by a conversation cut.
func (c *Client) RetainSubagents(retained map[string]struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.children {
		if _, keep := retained[id]; !keep {
			delete(c.children, id)
		}
	}
}

func (c *Client) OwnsSession(id string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ownsSessionLocked(id)
}

func (c *Client) ownsSessionLocked(id string) bool {
	_, child := c.children[id]
	return id != "" && (id == c.sessionId || id == c.loadingRoot || child)
}

// CanInteractWithSession also checks whether a native AIR child has ended.
func (c *Client) CanInteractWithSession(id string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ownsSessionLocked(id) && !c.children[id].airEnded
}

func (c *Client) routeSessionUpdate(source string, raw json.RawMessage) (SessionUpdate, bool) {
	var discriminator struct {
		Kind SessionUpdateKind `json:"sessionUpdate"`
	}
	if json.Unmarshal(raw, &discriminator) != nil || discriminator.Kind == "" {
		return SessionUpdate{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	root := c.sessionId
	if c.loadingRoot != "" {
		root = c.loadingRoot
	}
	_, child := c.children[source]
	if root != "" && source != root && !child {
		return SessionUpdate{}, false
	}
	airUpdate, airTerminal := false, false
	switch discriminator.Kind {
	case "subagent_spawned", "subagent_state_update":
		if root == "" || c.clientCapabilities.Meta == nil ||
			!agentSupportsAIR(c.negotiated, nativeSubagentSessionsCapability) {
			return SessionUpdate{}, false
		}
		airTerminal = discriminator.Kind == "subagent_state_update"
		raw = c.normalizeAIRSubagentLocked(source, raw, airTerminal)
		if raw == nil {
			return SessionUpdate{}, false
		}
		airUpdate = true
		discriminator.Kind = "subagent_update"
	}
	background := airUpdate && c.agentProfile == AgentProfileClaude &&
		agentSupportsAIR(c.negotiated, backgroundSubagentsCapability)
	switch discriminator.Kind {
	case SessionUpdateKindSubagentEvent:
		return SessionUpdate{}, false
	case "subagent_update", "session_message", "session_message_chunk":
		if root == "" || c.clientCapabilities.Subagents == nil {
			return SessionUpdate{}, false
		}
	default:
		if !child {
			var update SessionUpdate
			if json.Unmarshal(raw, &update) != nil {
				return SessionUpdate{}, false
			}
			update.Subagent = nil
			// Only the bridge may populate the normalized terminal transcript.
			update.Terminal = nil
			update.SourceSessionId = source
			return update, true
		}
	}
	switch discriminator.Kind {
	case "subagent_update":
		var patch struct {
			ID           string          `json:"sessionId"`
			Capabilities json.RawMessage `json:"capabilities"`
			State        *struct {
				Status string `json:"state"`
			} `json:"state"`
		}
		if json.Unmarshal(raw, &patch) != nil || patch.ID == "" || patch.ID == source || patch.ID == root {
			return SessionUpdate{}, false
		}
		session, known := c.children[patch.ID]
		if known && session.parent != source {
			return SessionUpdate{}, false
		}
		session.parent = source
		replaying := c.loadingSession.Load()
		if replaying {
			raw, _ = SubagentHistoryEvent(raw)
		} else {
			if patch.State != nil {
				switch patch.State.Status {
				case "running", "requires_action":
					session.active = true
				case "idle":
					session.active = false
				}
			}
		}
		if airUpdate {
			session.canCancel = false
			session.airEnded = airTerminal || (background && replaying)
			if airTerminal {
				session.active = false
			}
		} else if !replaying && patch.Capabilities != nil {
			var capabilities struct {
				Cancel *struct{} `json:"cancel"`
			}
			session.canCancel = json.Unmarshal(patch.Capabilities, &capabilities) == nil && capabilities.Cancel != nil
		}
		if c.children == nil {
			c.children = make(map[string]subagentSession)
		}
		c.children[patch.ID] = session
	case SessionUpdateKindAsyncTaskSpawned, SessionUpdateKindAsyncTaskStateUpdate, SessionUpdateKindAsyncTaskProgress:
		if child && !c.loadingSession.Load() {
			var update SessionUpdate
			if json.Unmarshal(raw, &update) == nil && update.AsyncTaskId != "" {
				session := c.children[source]
				switch update.AsyncState {
				case "completed", "failed", "stopped", "cancelled":
					delete(session.asyncTasks, update.AsyncTaskId)
				default:
					if update.Kind == SessionUpdateKindAsyncTaskSpawned || update.AsyncState == "queued" ||
						update.AsyncState == "running" || update.AsyncState == "paused" {
						if session.asyncTasks == nil {
							session.asyncTasks = make(map[string]struct{})
						}
						session.asyncTasks[update.AsyncTaskId] = struct{}{}
					}
				}
				c.children[source] = session
			}
		}
	case "session_message":
		var participants struct {
			Sender    string `json:"senderSessionId"`
			Recipient string `json:"recipientSessionId"`
		}
		if json.Unmarshal(raw, &participants) != nil {
			return SessionUpdate{}, false
		}
		if participants.Sender != "" && participants.Recipient != "" &&
			(participants.Sender == participants.Recipient ||
				(source != participants.Sender && source != participants.Recipient)) {
			return SessionUpdate{}, false
		}
		for _, id := range []string{participants.Sender, participants.Recipient} {
			if _, known := c.children[id]; id != "" && id != root && !known && !c.loadingSession.Load() {
				return SessionUpdate{}, false
			}
		}
	}
	return SessionUpdate{
		Kind:               SessionUpdateKindSubagentEvent,
		SourceSessionId:    root,
		Subagent:           &SubagentEvent{SessionID: source, Update: raw},
		BackgroundSubagent: background,
	}, true
}

func (c *Client) CancelSubagent(id string) error {
	c.mu.RLock()
	child, ok := c.children[id]
	canCancel := c.loadingRoot == "" && ok && child.canCancel && !child.airEnded
	c.mu.RUnlock()
	if !canCancel {
		return invalidParamsError("subagent cannot be cancelled")
	}
	return c.rpc.Notify("session/cancel", SessionCancelParams{SessionId: id})
}

// SubagentHistoryEvent clears active state and capabilities from a historical
// announcement while retaining the child's recorded outcome and labels.
func SubagentHistoryEvent(raw json.RawMessage) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || string(fields["sessionUpdate"]) != `"subagent_update"` {
		return raw, false
	}
	fields["capabilities"] = json.RawMessage("null")
	var state struct {
		Status string `json:"state"`
	}
	if json.Unmarshal(fields["state"], &state) == nil && (state.Status == "running" || state.Status == "requires_action") {
		fields["state"] = json.RawMessage("null")
	}
	history, _ := json.Marshal(fields)
	return history, true
}
