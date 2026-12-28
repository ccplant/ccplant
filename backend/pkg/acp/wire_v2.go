package acp

import (
	"bytes"
	"encoding/json"
	"errors"
)

// WireV2 keeps a received payload intact while allowing callers to decode
// the fields they understand. Nested extensions and unknown enum values can
// be forwarded without rebuilding the payload from a typed projection.
type WireV2[T any] struct {
	data json.RawMessage
}

func (w *WireV2[T]) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || data[0] != '{' {
		return errors.New("ACP v2 payload must be a JSON object")
	}
	w.data = bytes.Clone(data)
	return nil
}

func (w WireV2[T]) MarshalJSON() ([]byte, error) {
	return w.data.MarshalJSON()
}

// Decode returns a typed view of the payload. Changes to the view do not
// change the wire payload.
func (w WireV2[T]) Decode() (T, error) {
	var value T
	err := json.Unmarshal(w.data, &value)
	return value, err
}

// InitializeV2Params advertises v2 capability markers.
type InitializeV2Params struct {
	ProtocolVersion int                        `json:"protocolVersion"`
	Capabilities    map[string]json.RawMessage `json:"capabilities"`
	Info            AgentInfo                  `json:"info"`
}

type InitializeV2Result struct {
	ProtocolVersion int                        `json:"protocolVersion"`
	Capabilities    map[string]json.RawMessage `json:"capabilities,omitempty"`
	Info            *AgentInfo                 `json:"info"`
	AuthMethods     []json.RawMessage          `json:"authMethods,omitempty"`
}

// PromptV2Params is the request payload for session/prompt. Content blocks
// are open variants, so their wire objects are available to the caller.
type PromptV2Params struct {
	SessionID      string            `json:"sessionId"`
	Prompt         []json.RawMessage `json:"prompt"`
	IdempotencyKey string            `json:"idempotencyKey,omitempty"`
}

// PromptV2Result acknowledges insertion of the user message.
type PromptV2Result struct {
	MessageID string `json:"messageId"`
}

// SessionUpdateV2Params is the notification payload for session/update.
type SessionUpdateV2Params struct {
	SessionID string                        `json:"sessionId"`
	Update    WireV2[SessionUpdateV2Fields] `json:"update"`
}

// SessionUpdateV2Fields exposes the update discriminator and the fields used
// by state_update. Other fields are available in the wire payload.
type SessionUpdateV2Fields struct {
	Kind       string `json:"sessionUpdate"`
	State      string `json:"state,omitempty"`
	StopReason string `json:"stopReason,omitempty"`
}

// UnmarshalJSON reads foreground fields only for state_update. Other update
// kinds can use state for their own shape, including the nested snapshot in
// subagent_update. WireV2 retains those payloads verbatim.
func (f *SessionUpdateV2Fields) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Kind       string          `json:"sessionUpdate"`
		State      json.RawMessage `json:"state"`
		StopReason json.RawMessage `json:"stopReason"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	*f = SessionUpdateV2Fields{Kind: fields.Kind}
	if fields.Kind == "state_update" {
		if len(fields.State) != 0 {
			if err := json.Unmarshal(fields.State, &f.State); err != nil {
				return err
			}
		}
		if len(fields.StopReason) != 0 {
			return json.Unmarshal(fields.StopReason, &f.StopReason)
		}
	}
	return nil
}
