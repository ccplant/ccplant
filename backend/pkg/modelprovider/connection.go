// Package modelprovider defines structured, agent-specific API connections.
package modelprovider

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

type Connection struct {
	EndpointPath               string            `json:"endpoint_path,omitempty"`
	WebSearchEnabled           *bool             `json:"web_search_enabled,omitempty"`
	Mode                       string            `json:"mode"`
	BaseURL                    string            `json:"base_url,omitempty"`
	Model                      string            `json:"model,omitempty"`
	DefaultModels              map[string]string `json:"default_models,omitempty"`
	Authentication             string            `json:"authentication,omitempty"`
	APIKey                     string            `json:"-" yaml:"-"`
	HasAPIKey                  bool              `json:"has_api_key"`
	MaxOutputTokens            *int64            `json:"max_output_tokens,omitempty"`
	ContextWindow              *int64            `json:"context_window,omitempty"`
	AutoCompactTokenLimit      *int64            `json:"auto_compact_token_limit,omitempty"`
	SupportsReasoningSummaries *bool             `json:"supports_reasoning_summaries,omitempty"`
	ModelAliases               map[string]string `json:"model_aliases,omitempty"`
}

func (c *Connection) Clone() *Connection {
	if c == nil {
		return nil
	}
	copy := *c
	if c.WebSearchEnabled != nil {
		value := *c.WebSearchEnabled
		copy.WebSearchEnabled = &value
	}
	if c.MaxOutputTokens != nil {
		value := *c.MaxOutputTokens
		copy.MaxOutputTokens = &value
	}
	if c.ContextWindow != nil {
		value := *c.ContextWindow
		copy.ContextWindow = &value
	}
	if c.AutoCompactTokenLimit != nil {
		value := *c.AutoCompactTokenLimit
		copy.AutoCompactTokenLimit = &value
	}
	if c.SupportsReasoningSummaries != nil {
		value := *c.SupportsReasoningSummaries
		copy.SupportsReasoningSummaries = &value
	}
	if c.ModelAliases != nil {
		copy.ModelAliases = map[string]string{}
		for k, v := range c.ModelAliases {
			copy.ModelAliases[k] = v
		}
	}
	if c.DefaultModels != nil {
		copy.DefaultModels = map[string]string{}
		for k, v := range c.DefaultModels {
			copy.DefaultModels[k] = v
		}
	}
	copy.HasAPIKey = c.APIKey != ""
	return &copy
}

// DefaultModel returns the model associated with an authentication mode. Model
// remains as a backward-compatible alias for the currently selected mode.
func (c *Connection) DefaultModel(mode string) string {
	if c == nil {
		return ""
	}
	if model := strings.TrimSpace(c.DefaultModels[mode]); model != "" {
		return model
	}
	if mode == c.Mode {
		return strings.TrimSpace(c.Model)
	}
	return ""
}

// NormalizeDefaultModels migrates the legacy model field and refreshes its
// active-mode alias.
func (c *Connection) NormalizeDefaultModels() {
	if c == nil {
		return
	}
	if c.DefaultModels == nil {
		c.DefaultModels = map[string]string{}
	}
	if model := strings.TrimSpace(c.Model); c.Mode != "" && model != "" && c.DefaultModels[c.Mode] == "" {
		c.DefaultModels[c.Mode] = model
	}
	c.Model = strings.TrimSpace(c.DefaultModels[c.Mode])
}

func (c *Connection) Compatible() bool {
	return c != nil && (c.Mode == "openai_compatible" || c.Mode == "anthropic_compatible")
}

func ValidateModel(model string) error {
	if strings.TrimSpace(model) == "" || strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return fmt.Errorf("model must be a non-empty model ID without control characters")
	}
	return nil
}

func (c *Connection) Validate(agent string) error {
	if c == nil {
		return nil
	}
	if c.MaxOutputTokens != nil {
		if agent != "pi" {
			return fmt.Errorf("max_output_tokens is only supported for Pi")
		}
		window := int64(128000)
		if c.ContextWindow != nil {
			window = *c.ContextWindow
		}
		if *c.MaxOutputTokens <= 0 || *c.MaxOutputTokens > window {
			return fmt.Errorf("max_output_tokens must be positive and must not exceed context_window")
		}
	}
	switch agent {
	case "codex":
		if c.Mode != "auth_json" && c.Mode != "openai_compatible" {
			return fmt.Errorf("invalid Codex connection mode")
		}
		if len(c.ModelAliases) > 0 {
			return fmt.Errorf("model_aliases is only supported for Claude Code")
		}
	case "claude":
		if c.WebSearchEnabled != nil {
			return fmt.Errorf("web_search_enabled is only supported for Codex")
		}
		if c.Mode != "oauth" && c.Mode != "bedrock" && c.Mode != "anthropic_compatible" {
			return fmt.Errorf("invalid Claude connection mode")
		}
		if c.ContextWindow != nil || c.AutoCompactTokenLimit != nil || c.SupportsReasoningSummaries != nil {
			return fmt.Errorf("Codex model metadata is not supported for Claude Code")
		}
	case "pi":
		if c.Mode != "openai_compatible" {
			return fmt.Errorf("invalid Pi connection mode")
		}
		if c.WebSearchEnabled != nil || len(c.ModelAliases) > 0 {
			return fmt.Errorf("unsupported Pi connection option")
		}
	default:
		return fmt.Errorf("invalid agent")
	}
	if strings.TrimSpace(c.Model) != "" {
		if err := ValidateModel(c.Model); err != nil {
			return err
		}
	}
	if err := ValidateDefaultModels(agent, c.DefaultModels); err != nil {
		return err
	}
	if !c.Compatible() {
		return nil
	}
	if err := ValidateEndpointPath(c.EndpointPath); err != nil {
		return err
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("base_url must be an absolute HTTP(S) URL without credentials, query or fragment")
	}
	path := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/responses", "/chat/completions", "/messages", "/messages/count_tokens"} {
		if strings.HasSuffix(path, suffix) {
			return fmt.Errorf("base_url must be an API base, not an endpoint")
		}
	}
	if agent == "claude" && c.EndpointPath == "" && strings.HasSuffix(path, "/v1") {
		return fmt.Errorf("Claude base_url must omit the trailing /v1")
	}
	if err := ValidateModel(c.Model); err != nil {
		return err
	}
	validAuthentication := c.Authentication == "api_key" || ((agent == "codex" || agent == "pi") && c.Authentication == "none")
	if !validAuthentication {
		return fmt.Errorf("invalid connection authentication")
	}
	if c.Authentication != "none" && strings.TrimSpace(c.APIKey) == "" {
		return fmt.Errorf("API key is required")
	}
	if strings.IndexFunc(c.APIKey, unicode.IsControl) >= 0 {
		return fmt.Errorf("API key must not contain control characters")
	}
	if c.ContextWindow != nil && (*c.ContextWindow <= 0 || *c.ContextWindow > 1000000000) {
		return fmt.Errorf("invalid context_window")
	}
	if c.AutoCompactTokenLimit != nil && (c.ContextWindow == nil || *c.AutoCompactTokenLimit <= 0 || *c.AutoCompactTokenLimit >= *c.ContextWindow) {
		return fmt.Errorf("auto_compact_token_limit must be positive and below context_window")
	}
	for k, v := range c.ModelAliases {
		if k != "sonnet" && k != "opus" && k != "haiku" {
			return fmt.Errorf("invalid model alias")
		}
		if err := ValidateModel(v); err != nil {
			return err
		}
	}
	return nil
}

// ValidateDefaultModels validates an authentication-mode keyed model map.
func ValidateDefaultModels(agent string, models map[string]string) error {
	for mode, model := range models {
		validMode := (agent == "codex" && (mode == "auth_json" || mode == "openai_compatible")) ||
			(agent == "claude" && (mode == "oauth" || mode == "bedrock" || mode == "anthropic_compatible")) ||
			(agent == "pi" && mode == "openai_compatible")
		if !validMode {
			return fmt.Errorf("invalid default model authentication mode")
		}
		if strings.TrimSpace(model) != "" {
			if err := ValidateModel(model); err != nil {
				return err
			}
		}
	}
	return nil
}

// EndpointPath is appended to BaseURL without replacing its existing prefix.
// Reject ambiguous/escaping paths so the persisted route has one interpretation.
func ValidateEndpointPath(path string) error {
	if path == "" {
		return nil
	}
	u, err := url.Parse(path)
	if err != nil || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || u.IsAbs() || u.Host != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(path, "\\%?#") || strings.IndexFunc(path, unicode.IsSpace) >= 0 || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return fmt.Errorf("endpoint_path must be an absolute URL path without query, fragment or escapes")
	}
	if path == "/" {
		return nil
	}
	for _, part := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/"), "/") {
		if part == "." || part == ".." || part == "" {
			return fmt.Errorf("endpoint_path must not contain empty or dot segments")
		}
	}
	return nil
}

// ModelForLayers resolves model-only overrides without mixing connection credentials.
func ModelForLayers(agent, fallback string, layers ...map[string]string) string {
	model := fallback
	for _, env := range layers {
		if agent == "codex" {
			if v := strings.TrimSpace(env["OPENAI_MODEL"]); v != "" {
				model = v
			}
			if v := strings.TrimSpace(env["CODEX_MODEL"]); v != "" {
				model = v
			}
		} else if v := strings.TrimSpace(env["ANTHROPIC_MODEL"]); v != "" {
			model = v
		}
	}
	return model
}

// ValidateAuthModes validates optional per-session authentication selections.
func ValidateAuthModes(codex, claude string) error {
	if codex != "" && codex != "auth_json" && codex != "openai_compatible" {
		return fmt.Errorf("invalid Codex authentication method")
	}
	if claude != "" && claude != "oauth" && claude != "bedrock" && claude != "anthropic_compatible" {
		return fmt.Errorf("invalid Claude authentication method")
	}
	return nil
}

// SelectAuthMode changes only this session's authentication method. Compatible
// modes require an existing connection, never falling back to account auth.
func SelectAuthMode(c *Connection, mode string) (*Connection, error) {
	if mode == "" {
		return c.Clone(), nil
	}
	if mode == "openai_compatible" || mode == "anthropic_compatible" {
		if c == nil {
			return nil, fmt.Errorf("%s connection must be configured in authentication settings", mode)
		}
		if strings.TrimSpace(c.BaseURL) == "" {
			return nil, fmt.Errorf("%s connection must be configured in authentication settings (base_url is empty)", mode)
		}
		result := c.Clone()
		result.Mode = mode
		result.Model = result.DefaultModel(mode)
		return result, nil
	}
	result := &Connection{Mode: mode}
	if c != nil && c.DefaultModels != nil {
		result.DefaultModels = map[string]string{}
		for key, value := range c.DefaultModels {
			result.DefaultModels[key] = value
		}
	}
	result.Model = c.DefaultModel(mode)
	return result, nil
}
