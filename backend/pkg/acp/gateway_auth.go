package acp

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// GatewayAuthBridgePath is reached by the owner-authorized ACP controller.
const GatewayAuthBridgePath = "/_ccplant/gateway-auth"

type ClientAuthCapabilities struct {
	Meta GatewayAuthCapability `json:"_meta"`
}

type GatewayAuthCapability struct {
	Gateway bool `json:"gateway"`
}

// GatewayAuthMethod contains only the public routing metadata needed by clients.
type GatewayAuthMethod struct {
	ID       string `json:"id"`
	Protocol string `json:"protocol"`
}

type GatewayAuthSettings struct {
	BaseURL      string            `json:"baseUrl"`
	Headers      map[string]string `json:"headers,omitempty"`
	ProviderName string            `json:"providerName,omitempty"`
}

func (s GatewayAuthSettings) Valid() bool {
	if !safeElicitationURL(s.BaseURL) || len(s.Headers) > 32 || len(s.ProviderName) > 128 ||
		strings.ContainsAny(s.ProviderName, "\r\n\x00") {
		return false
	}
	u, err := url.Parse(s.BaseURL)
	if err != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.Contains(s.BaseURL, "#") {
		return false
	}
	for name, value := range s.Headers {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) || len(name) > 128 || len(value) > 8192 {
			return false
		}
	}
	return true
}

func gatewayAuthMethods(caps *ClientAuthCapabilities, methods []AuthMethod) []GatewayAuthMethod {
	var available []GatewayAuthMethod
	if caps == nil || !caps.Meta.Gateway {
		return available
	}
	for _, method := range methods {
		var metadata struct {
			Protocol string `json:"protocol"`
		}
		if json.Unmarshal(method.Meta["gateway"], &metadata) != nil {
			continue
		}
		switch {
		case method.ID == "gateway" && (metadata.Protocol == "openai" || metadata.Protocol == "anthropic"),
			method.ID == "gateway-bedrock" && metadata.Protocol == "bedrock":
			available = append(available, GatewayAuthMethod{ID: method.ID, Protocol: metadata.Protocol})
		}
	}
	return available
}

func (c *Client) GatewayAuthMethods() []GatewayAuthMethod {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]GatewayAuthMethod(nil), c.gatewayMethods...)
}

func (c *Client) AuthenticateGateway(ctx context.Context, methodID string, settings GatewayAuthSettings) error {
	params := struct {
		MethodID string `json:"methodId"`
		Meta     struct {
			Gateway GatewayAuthSettings `json:"gateway"`
		} `json:"_meta"`
	}{MethodID: methodID}
	params.Meta.Gateway = settings
	if _, err := c.rpc.CallPrivate(ctx, "authenticate", params); err != nil {
		// Adapter errors can echo the authenticate request.
		return errors.New("gateway authentication failed")
	}
	return nil
}
