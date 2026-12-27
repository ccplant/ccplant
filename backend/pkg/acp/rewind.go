package acp

import (
	"context"
	"encoding/json"
	"errors"
)

const sessionRewindCapability = "sessionRewind"

type RewindResult struct {
	Rewound bool   `json:"rewound"`
	Reason  string `json:"reason,omitempty"`
}

func (c *Client) SupportsRewind() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.negotiated.ProtocolVersion == 1 && c.clientCapabilities.Meta != nil && agentSupportsAIR(c.negotiated, sessionRewindCapability)
}

func (c *Client) Rewind(ctx context.Context, cursorID string) (RewindResult, error) {
	raw, err := c.rpc.Call(ctx, "_session/rewind", map[string]string{"sessionId": c.SessionID(), "cursorId": cursorID})
	if err != nil {
		return RewindResult{}, err
	}
	var wire struct {
		Rewound *bool  `json:"rewound"`
		Reason  string `json:"reason"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.Rewound == nil {
		return RewindResult{}, errors.New("invalid adapter rewind result")
	}
	result := RewindResult{Rewound: *wire.Rewound}
	if !result.Rewound {
		switch wire.Reason {
		case "busy", "backgroundWork", "beforeCompaction", "providerRefused", "persistFailed":
			result.Reason = wire.Reason
		default:
			result.Reason = "providerRefused"
		}
	}
	return result, nil
}

func (u SessionUpdate) HasRewindCapability() bool {
	var cursor struct {
		Capabilities map[string]*struct{} `json:"capabilities"`
	}
	return json.Unmarshal(u.sessionEvent, &cursor) == nil && cursor.Capabilities["rewind"] != nil
}

func (u SessionUpdate) RewindAnchorPosition() string {
	if u.Kind != SessionUpdateKindCursorUpdate || u.CursorID == "" || !u.HasRewindCapability() {
		return ""
	}
	var cursor struct {
		Anchor struct {
			Position string `json:"position"`
		} `json:"anchor"`
	}
	if json.Unmarshal(u.sessionEvent, &cursor) != nil {
		return ""
	}
	return cursor.Anchor.Position
}
