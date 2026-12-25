package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

const ProtocolVersionV2 = 2

// InitializeV2Params is the v2 initialize request. V2 uses capability
// markers rather than the v1 profile's boolean capability fields.
type InitializeV2Params struct {
	ProtocolVersion int                        `json:"protocolVersion"`
	Capabilities    map[string]json.RawMessage `json:"capabilities"`
	Info            AgentInfo                  `json:"info"`
}

type InitializeV2Result struct {
	ProtocolVersion int                        `json:"protocolVersion"`
	Capabilities    map[string]json.RawMessage `json:"capabilities"`
	Info            *AgentInfo                 `json:"info"`
	AuthMethods     []json.RawMessage          `json:"authMethods,omitempty"`
}

type initializeConnection func(context.Context, any) (json.RawMessage, error)

// NegotiateInitialize negotiates an initialization-only connection. Each
// exchange must use a fresh process, and the caller must close it after the
// exchange. The response is returned intact to preserve unknown wire fields.
func NegotiateInitialize(ctx context.Context, profile AgentProfile, info AgentInfo, exchange initializeConnection) (json.RawMessage, error) {
	if profile != AgentProfilePi {
		raw, err := exchange(ctx, InitializeV2Params{
			ProtocolVersion: ProtocolVersionV2,
			Capabilities:    map[string]json.RawMessage{},
			Info:            info,
		})
		if err == nil {
			var selected struct {
				ProtocolVersion int `json:"protocolVersion"`
			}
			if err := json.Unmarshal(raw, &selected); err != nil {
				return nil, fmt.Errorf("decode negotiated protocol: %w", err)
			}
			switch selected.ProtocolVersion {
			case ProtocolVersionV2:
				var result InitializeV2Result
				if err := json.Unmarshal(raw, &result); err != nil {
					return nil, fmt.Errorf("decode ACP v2 initialize result: %w", err)
				}
				if result.Info == nil || result.Info.Name == "" || result.Capabilities == nil {
					return nil, errors.New("ACP v2 initialize result is missing info or capabilities")
				}
				return raw, nil
			case ProtocolVersion:
				// The lower version may have ignored the v2 capabilities.
			default:
				return nil, fmt.Errorf("agent selected unsupported ACP protocol %d", selected.ProtocolVersion)
			}
		} else if !allowsV1Retry(err) {
			return nil, fmt.Errorf("ACP v2 initialize: %w", err)
		}
	}

	raw, err := exchange(ctx, InitializeParams{
		ProtocolVersion:    ProtocolVersion,
		ClientCapabilities: ClientCapabilitiesForAgent(profile),
	})
	if err != nil {
		return nil, fmt.Errorf("ACP v1 initialize: %w", err)
	}
	if _, err := decodeInitializeV1(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func decodeInitializeV1(raw json.RawMessage) (InitializeResult, error) {
	var result InitializeResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return result, fmt.Errorf("decode ACP v1 initialize result: %w", err)
	}
	if result.ProtocolVersion != ProtocolVersion {
		return result, fmt.Errorf("agent selected ACP protocol %d, expected %d", result.ProtocolVersion, ProtocolVersion)
	}
	return result, nil
}

func allowsV1Retry(err error) bool {
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) {
		return false
	}
	// Some v1 implementations validate the v1 payload before negotiating.
	if rpcErr.Code == -32602 {
		return true
	}
	if rpcErr.Code != -32022 {
		return false
	}
	var versionError struct {
		Requested int   `json:"requested"`
		Supported []int `json:"supported"`
	}
	if json.Unmarshal(rpcErr.Data, &versionError) != nil || versionError.Requested != ProtocolVersionV2 {
		return false
	}
	for _, version := range versionError.Supported {
		if version == ProtocolVersion {
			return true
		}
	}
	return false
}
