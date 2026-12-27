package acp

import (
	"context"
	"encoding/json"
	"fmt"
)

// ForkSession leaves the active session attached to this client.
func (c *Client) ForkSession(ctx context.Context, cursorID string) (string, error) {
	c.mu.RLock()
	sessionID, cwd := c.sessionId, c.workspaceRoot
	c.mu.RUnlock()
	if c.clientCapabilities.Session == nil || c.clientCapabilities.Session.Cursors == nil {
		return "", fmt.Errorf("adapter does not support session cursors")
	}
	raw, err := c.rpc.Call(ctx, "session/fork", SessionLoadParams{
		SessionId: sessionID, Cwd: cwd, McpServers: []McpServer{}, CursorID: cursorID,
	})
	if err != nil {
		return "", err
	}
	var result SessionNewResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	if result.SessionId == "" || c.OwnsSession(result.SessionId) {
		return "", fmt.Errorf("adapter returned an invalid fork session ID")
	}
	return result.SessionId, nil
}
