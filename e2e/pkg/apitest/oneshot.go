package apitest

import (
	"encoding/json"
	"strings"
)

// OneshotHistory holds the message fields needed for reply verification.
// The user's prompt contains the marker too. Only count agent text
// from AgentAPI messages or adjacent ACP assistant chunks.
type OneshotHistory struct {
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Method  string          `json:"method"`
		Params  struct {
			Update struct {
				Kind    string          `json:"sessionUpdate"`
				Content json.RawMessage `json:"content"`
			} `json:"update"`
		} `json:"params"`
	} `json:"messages"`
}

func (h OneshotHistory) HasReply(expected string) bool {
	var chunks strings.Builder
	for _, m := range h.Messages {
		if m.Method == "session/update" && m.Params.Update.Kind == "agent_message_chunk" {
			var block struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Params.Update.Content, &block) != nil {
				chunks.Reset()
				continue
			}
			chunks.WriteString(block.Text)
			if strings.Contains(chunks.String(), expected) {
				return true
			}
			continue
		}
		chunks.Reset()
		if m.Role == "agent" || m.Role == "assistant" {
			var text string
			if json.Unmarshal(m.Content, &text) == nil && strings.Contains(text, expected) {
				return true
			}
		}
	}
	return false
}
