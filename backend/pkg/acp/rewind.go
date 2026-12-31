package acp

import (
	"context"
	"encoding/json"
	"errors"
)

// AIR sessionRewind only cuts conversation history. This capability requires
// the adapter to own a transaction that also restores the cursor's workspace.
//
// An adapter advertises the capability on an eligible cursor with the ID of
// its durable pre-prompt checkpoint. The workspace rewind RPC must bind the
// checkpoint to the requested session and cursor, verify the current state
// under isolation from concurrent writers, and reject if it cannot account
// for changes since the checkpoint. Its transaction must cover the relevant
// workspace state (including tracked, staged and untracked changes), preserve
// user changes, and durably commit the workspace and provider conversation
// together before acknowledging the checkpoint. Refusals guarantee that
// neither state was cut. An ambiguous outcome must be returned as an error.
const workspaceRewindCapability = "ccplantWorkspaceRewindV1"

type RewindResult struct {
	Rewound bool   `json:"rewound"`
	Reason  string `json:"reason,omitempty"`
}

func (c *Client) SupportsRewind() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.negotiated.ProtocolVersion == 1 && c.clientCapabilities.Meta != nil && agentSupportsAIR(c.negotiated, workspaceRewindCapability)
}

func (c *Client) Rewind(ctx context.Context, cursorID, checkpointID string) (RewindResult, error) {
	if checkpointID == "" || !c.SupportsRewind() {
		return RewindResult{}, errors.New("workspace rewind capability or checkpoint is unavailable")
	}
	raw, err := c.rpc.Call(ctx, "_ccplant/workspace_rewind", map[string]string{
		"sessionId": c.SessionID(), "cursorId": cursorID, "checkpointId": checkpointID,
	})
	if err != nil {
		return RewindResult{}, err
	}
	var wire struct {
		Rewound              *bool  `json:"rewound"`
		RestoredCheckpointID string `json:"restoredCheckpointId"`
		Reason               string `json:"reason"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.Rewound == nil {
		return RewindResult{}, errors.New("invalid adapter rewind result")
	}
	if *wire.Rewound && wire.RestoredCheckpointID != checkpointID {
		return RewindResult{}, errors.New("adapter did not verify workspace rewind checkpoint")
	}
	if !*wire.Rewound && wire.RestoredCheckpointID != "" {
		return RewindResult{}, errors.New("adapter returned a contradictory workspace rewind refusal")
	}
	result := RewindResult{Rewound: *wire.Rewound}
	if !result.Rewound {
		switch wire.Reason {
		case "busy", "backgroundWork", "beforeCompaction", "providerRefused", "persistFailed", "workspaceConflict", "workspaceUnverifiable":
			result.Reason = wire.Reason
		default:
			result.Reason = "providerRefused"
		}
	}
	return result, nil
}

func (u SessionUpdate) WorkspaceRewindCheckpoint() string {
	if u.Kind != SessionUpdateKindCursorUpdate || u.CursorID == "" {
		return ""
	}
	var cursor struct {
		Capabilities struct {
			WorkspaceRewind struct {
				CheckpointID string `json:"checkpointId"`
			} `json:"ccplantWorkspaceRewindV1"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(u.sessionEvent, &cursor) != nil {
		return ""
	}
	return cursor.Capabilities.WorkspaceRewind.CheckpointID
}

func (u SessionUpdate) RewindAnchorPosition() string {
	if u.WorkspaceRewindCheckpoint() == "" {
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
