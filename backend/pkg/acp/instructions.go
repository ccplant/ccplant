package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

const (
	customInstructionsCapability = "customInstructions"
	MaxCustomInstructionsBytes   = 32 * 1024
	ProfileInstructionsPath      = "/tmp/check/acp-profile-instructions"
)

func (c *Client) customInstructionsMeta(text string) (map[string]any, error) {
	if len(text) > MaxCustomInstructionsBytes || !utf8.ValidString(text) {
		return nil, fmt.Errorf("ACP instructions must be UTF-8 and at most %d bytes", MaxCustomInstructionsBytes)
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if strings.TrimSpace(text) == "" || c.clientCapabilities.Meta == nil ||
		!agentSupportsAIR(c.negotiated, customInstructionsCapability) {
		return nil, nil
	}
	return map[string]any{"jetbrains": map[string]any{"air": map[string]any{
		"version": 1, customInstructionsCapability: text,
	}}}, nil
}

func (c *Client) callSessionSetup(ctx context.Context, method string, params any, private bool) (json.RawMessage, error) {
	if !private {
		return c.rpc.Call(ctx, method, params)
	}
	raw, err := c.rpc.CallPrivate(ctx, method, params)
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		return nil, fmt.Errorf("adapter rejected session setup (JSON-RPC code %d)", rpcErr.Code)
	}
	return raw, err
}
