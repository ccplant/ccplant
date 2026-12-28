package acp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func roundTripV2[T any](t *testing.T, fixture string) T {
	t.Helper()
	var payload WireV2[T]
	require.NoError(t, json.Unmarshal([]byte(fixture), &payload))
	fields, err := payload.Decode()
	require.NoError(t, err)
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	require.JSONEq(t, fixture, string(raw))
	return fields
}

func TestV2WirePayloads(t *testing.T) {
	initialized := roundTripV2[InitializeV2Result](t, `{
		"protocolVersion": 2,
		"info": {"name": "adapter", "version": "1.0.0", "vendor": {"enabled": true}},
		"capabilities": {"session": {"prompt": {}, "future": {"level": 1}}},
		"future": null
	}`)
	require.Equal(t, ProtocolVersionV2, initialized.ProtocolVersion)
	require.Equal(t, "adapter", initialized.Info.Name)
	require.JSONEq(t, `{"prompt":{},"future":{"level":1}}`, string(initialized.Capabilities["session"]))

	request := roundTripV2[PromptV2Params](t, `{
		"sessionId": "s1", "idempotencyKey": "p1",
		"prompt": [{"type": "future_content", "arguments": {"mode": "example"}}],
		"vendor": {"flag": null}
	}`)
	require.Equal(t, "s1", request.SessionID)
	require.Equal(t, "p1", request.IdempotencyKey)
	require.Len(t, request.Prompt, 1)

	response := roundTripV2[PromptV2Result](t, `{"messageId":"m1","_meta":{"example":true}}`)
	require.Equal(t, "m1", response.MessageID)

	notification := roundTripV2[SessionUpdateV2Params](t, `{
		"sessionId": "s1", "sequence": 7,
		"update": {"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn","futureField":[1]}
	}`)
	require.Equal(t, "s1", notification.SessionID)
	update, err := notification.Update.Decode()
	require.NoError(t, err)
	require.Equal(t, SessionUpdateV2Fields{Kind: "state_update", State: "idle", StopReason: "end_turn"}, update)
	raw, err := json.Marshal(notification.Update)
	require.NoError(t, err)
	require.JSONEq(t, `{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn","futureField":[1]}`, string(raw))

	unknown := roundTripV2[SessionUpdateV2Fields](t, `{"sessionUpdate":"future_update","extra":{"enabled":true}}`)
	require.Equal(t, "future_update", unknown.Kind)
}
