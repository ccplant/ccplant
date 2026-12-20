package modelprovider

import (
	"fmt"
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
	c.BaseURL = strings.TrimSpace(values["base_url"])
	c.APIKey = values["api_key"]
	// Use the agent-specific pair whenever either of its keys is present.
	// A partial override must never send the shared credential to another URL.
	url, overrideURL := values[agent+"_base_url"]
	key, overrideKey := values[agent+"_api_key"]
	if overrideURL || overrideKey {
		c.BaseURL, c.APIKey = strings.TrimSpace(url), key
	}
	c.EndpointPath = strings.TrimSpace(values[agent+"_endpoint_path"])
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
