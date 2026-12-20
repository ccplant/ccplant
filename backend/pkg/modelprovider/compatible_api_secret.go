package modelprovider

import (
	"fmt"
	"net/url"
	"strings"
)

// CompatibleAPISecretTag identifies secrets available to compatible API connections.
const CompatibleAPISecretTag = "compatible-api-settings"

// ApplyCompatibleAPISecret replaces routing and credentials as a pair while
// retaining model options configured on the profile connection.
func ApplyCompatibleAPISecret(values map[string]string, agent string, existing *Connection) (*Connection, error) {
	c := existing.Clone()
	if c == nil {
		c = &Connection{}
	}
	c.Mode = "openai_compatible"
	if agent == "claude" {
		c.Mode = "anthropic_compatible"
	}
	c.Authentication = "api_key"
	base, sharedURL := values["base_url"]
	apiKey, sharedKey := values["api_key"]
	// Use the agent-specific pair whenever either of its keys is present.
	// A partial override must never send the shared credential to another URL.
	override, overrideURL := values[agent+"_base_url"]
	key, overrideKey := values[agent+"_api_key"]
	if overrideURL || overrideKey {
		base, apiKey = override, key
	} else if !sharedURL && !sharedKey {
		base, apiKey = soleCompatibleAPISecretPair(values)
	}
	c.BaseURL, c.APIKey = strings.TrimSpace(base), apiKey
	c.EndpointPath = strings.TrimSpace(values[agent+"_endpoint_path"])
	if agent == "claude" && !overrideURL && !overrideKey && c.EndpointPath == "" {
		// Claude's default endpoint already includes /v1. Keep the common
		// base intact for clients that append an endpoint without /v1.
		if u, err := url.Parse(c.BaseURL); err == nil && strings.HasSuffix(strings.TrimRight(u.EscapedPath(), "/"), "/v1") {
			c.BaseURL = strings.TrimSuffix(strings.TrimRight(c.BaseURL, "/"), "/v1")
		}
	}
	c.HasAPIKey = c.APIKey != ""

	validation := c.Clone()
	if validation.Model == "" {
		validation.Model = "configured-at-launch"
	}
	if err := validation.Validate(agent); err != nil {
		return nil, fmt.Errorf("invalid %s compatible API secret: %w", agent, err)
	}
	return c, nil
}

// Earlier versions stored a single provider's URL and key under its prefix.
// Reuse that pair only when the secret supplies no other routing credentials.
func soleCompatibleAPISecretPair(values map[string]string) (string, string) {
	var baseURL, apiKey string
	found := false
	for _, agent := range []string{"codex", "claude", "pi"} {
		base, hasURL := values[agent+"_base_url"]
		key, hasKey := values[agent+"_api_key"]
		if !hasURL && !hasKey {
			continue
		}
		if found || !hasURL || !hasKey {
			return "", ""
		}
		baseURL, apiKey, found = base, key, true
	}
	return baseURL, apiKey
}
