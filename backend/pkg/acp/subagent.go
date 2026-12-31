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
	airEnded   bool
	state      json.RawMessage
	active     bool
	asyncTasks map[string]struct{}
}

// subagentTree holds connection-local ownership for all ACP dialects.
type subagentTree map[string]subagentSession

type subagentPatch struct {
	ID           string          `json:"sessionId"`
	Capabilities json.RawMessage `json:"capabilities"`
	State        json.RawMessage `json:"state"`
}

func (tree subagentTree) owns(root, id string) bool {
	_, child := tree[id]
	return id != "" && (id == root || child)
}

func (tree *subagentTree) announce(root, parent string, patch subagentPatch, current, air, ended bool) bool {
	if !tree.owns(root, parent) || patch.ID == "" || patch.ID == root || patch.ID == parent {
		return false
	}
	child, known := (*tree)[patch.ID]
	if known && child.parent != parent {
		return false
	}
	child.parent = parent
	if current && patch.State != nil {
		child.state = patch.State
	}
	if air {
		child.canCancel = false
		child.airEnded = ended
	} else if current && patch.Capabilities != nil {
		var capabilities struct {
			Cancel *struct{} `json:"cancel"`
		}
		child.canCancel = json.Unmarshal(patch.Capabilities, &capabilities) == nil && capabilities.Cancel != nil
	}
	if *tree == nil {
		*tree = make(subagentTree)
	}
	(*tree)[patch.ID] = child
	return true
}

func (tree subagentTree) acceptsMessage(root, source string, raw json.RawMessage, replaying bool) bool {
	var participants struct {
		Sender    string `json:"senderSessionId"`
		Recipient string `json:"recipientSessionId"`
	}
	if json.Unmarshal(raw, &participants) != nil {
		return false
	}
	if participants.Sender != "" && participants.Recipient != "" &&
		(participants.Sender == participants.Recipient ||
			(source != participants.Sender && source != participants.Recipient)) {
		return false
	}
	for _, id := range []string{participants.Sender, participants.Recipient} {
		if id != "" && !tree.owns(root, id) && !replaying {
			return false
		}
	}
	return true
}

func (tree subagentTree) canCancel(id string) bool {
	child := tree[id]
	return child.canCancel && !child.airEnded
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
	return c.children.owns(c.sessionId, id) || (id != "" && id == c.loadingRoot)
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
		if root == "" || !c.clientCapabilities.supportsAIR(nativeSubagentSessionsCapability) ||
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
	background := airUpdate && c.clientCapabilities.supportsAIR(backgroundSubagentsCapability) &&
		agentSupportsAIR(c.negotiated, backgroundSubagentsCapability)
	switch discriminator.Kind {
	case SessionUpdateKindSubagentEvent:
		return SessionUpdate{}, false
	case "subagent_update", "session_message", "session_message_chunk":
		if root == "" || (!airUpdate && c.clientCapabilities.Subagents == nil) {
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
		var patch subagentPatch
		var state struct {
			Status string `json:"state"`
		}
		replaying := c.loadingSession.Load()
		if json.Unmarshal(raw, &patch) != nil ||
			(patch.State != nil && json.Unmarshal(patch.State, &state) != nil) ||
			!c.children.announce(root, source, patch, !replaying, airUpdate, airTerminal || (background && replaying)) {
			return SessionUpdate{}, false
		}
		session := c.children[patch.ID]
		if replaying {
			raw, _ = SubagentHistoryEvent(raw)
		} else {
			switch state.Status {
			case "running", "requires_action":
				session.active = true
			case "idle":
				session.active = false
			}
		}
		if airTerminal {
			session.active = false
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
		if !c.children.acceptsMessage(root, source, raw, c.loadingSession.Load()) {
			return SessionUpdate{}, false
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
	canCancel := c.loadingRoot == "" && c.children.canCancel(id)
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
