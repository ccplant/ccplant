package acp

import (
	"context"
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
	if strings.TrimSpace(text) == "" || !c.clientCapabilities.supportsAIR(customInstructionsCapability) ||
		!agentSupportsAIR(c.negotiated, customInstructionsCapability) {
		return nil, nil
	}
	return map[string]any{"jetbrains": map[string]any{"air": map[string]any{
		"version": 1, customInstructionsCapability: text,
	}}}, nil
}

func (c *Client) callSessionSetup(ctx context.Context, method string, params any, private bool, hook func(*jsonrpc.Message)) error {
	_, err := c.rpc.CallWithResponseHook(ctx, method, params, private, hook)
	var rpcErr *jsonrpc.RPCError
	if private && errors.As(err, &rpcErr) {
		return fmt.Errorf("adapter rejected session setup (JSON-RPC code %d)", rpcErr.Code)
	}
	return err
}
