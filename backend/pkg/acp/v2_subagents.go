package acp

import "encoding/json"

// v2Subagents projects active ownership and foreground state from native
// session/update notifications. The lifecycle journal keeps the original
// notification, including its enclosing session ID and unknown fields.
type v2Subagents struct {
	children  subagentTree
	replaying bool
	live      map[string]bool
}

func (s *v2Subagents) accept(root, source, kind string, raw json.RawMessage) bool {
	if !s.children.owns(root, source) {
		return false
	}
	historical := s.replaying && !s.live[source]
	switch kind {
	case "subagent_update":
		var patch subagentPatch
		if json.Unmarshal(raw, &patch) != nil {
			return false
		}
		_, known := s.children[patch.ID]
		if !s.children.announce(root, source, patch, !historical, false, false) {
			return false
		}
		if s.replaying && !historical && !known {
			s.live[patch.ID] = true
		}
	case "state_update":
		if !historical && source != root {
			var state SessionUpdateV2Fields
			if json.Unmarshal(raw, &state) == nil && state.State != "" {
				child := s.children[source]
				child.state = raw
				s.children[source] = child
			}
		}
	case "session_message", "session_message_chunk":
		return s.children.acceptsMessage(root, source, raw, historical)
	case "replay_complete":
		if !historical {
			return false
		}
		if s.live == nil {
			s.live = make(map[string]bool)
		}
		s.live[source] = true
	}
	return true
}

type v2SubagentStatus struct {
	ParentSessionID string          `json:"parentSessionId"`
	State           json.RawMessage `json:"state"`
	CanCancel       bool            `json:"canCancel"`
}

func (s *v2Subagents) snapshot() map[string]v2SubagentStatus {
	result := make(map[string]v2SubagentStatus, len(s.children))
	for id, child := range s.children {
		result[id] = v2SubagentStatus{ParentSessionID: child.parent, State: child.state, CanCancel: s.children.canCancel(id)}
	}
	return result
}
