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
	// session/fork opens the child in this adapter. Release its writer lock
	// before the dedicated fork adapter calls session/load.
	if caps := c.AgentCaps().SessionCapabilities; caps != nil && caps.Supports("close") {
		if _, err := c.rpc.Call(ctx, "session/close", map[string]string{"sessionId": result.SessionId}); err != nil {
			return "", fmt.Errorf("release forked session for loading: %v", err)
		}
	}
	return result.SessionId, nil
}
