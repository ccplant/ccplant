package entities

import (
	"errors"
	"slices"
	"strings"
)

// SecretKeyRef always belongs to the scope that owns the consumer.
type SecretKeyRef struct {
	SecretID string `json:"secret_id"`
	Key      string `json:"key"`
}

type SecretTarget struct {
	Kind   string `json:"kind"`
	Server string `json:"server,omitempty"`
	Name   string `json:"name"`
}

type SecretBinding struct {
	SecretTarget
	SecretKeyRef
}

func (s *Settings) SecretValue(ref SecretKeyRef) (string, bool) {
	for _, secret := range s.secretSettings {
		if secret.ID == ref.SecretID {
			v, ok := secret.Values[ref.Key]
			return v, ok
		}
	}
	return "", false
}

var ErrInvalidBinding = errors.New("invalid settings secret binding")

// ApplyBinding materializes a single key. It never adds the Secret to the
// session's list of readable Secret IDs.
func (s *Settings) ApplyBinding(b SecretBinding) error {
	v, ok := s.SecretValue(b.SecretKeyRef)
	if !ok || b.Name == "" || strings.ContainsAny(b.Name, "\r\n\x00") || (b.Server != "" && b.Kind != "mcp_env" && b.Kind != "mcp_header") {
		return ErrInvalidBinding
	}
	switch b.Kind {
	case "env":
		if s.envVars == nil {
			s.envVars = make(map[string]string)
		}
		s.envVars[b.Name] = v
	case "mcp_env", "mcp_header":
		if s.mcpServers == nil {
			return ErrInvalidBinding
		}
		server := s.mcpServers.GetServer(b.Server)
		if server == nil {
			return ErrInvalidBinding
		}
		if b.Kind == "mcp_env" {
			server.Env()[b.Name] = v
		} else {
			if strings.ContainsAny(v, "\r\n") {
				return ErrInvalidBinding
			}
			server.Headers()[b.Name] = v
		}
	case "credential":
		switch {
		case b.Name == "claude_oauth":
			s.claudeCodeOAuthToken = v
		case b.Name == "aws_access_key_id" && s.bedrock != nil:
			s.bedrock.SetAccessKeyID(v)
		case b.Name == "aws_secret_access_key" && s.bedrock != nil:
			s.bedrock.SetSecretAccessKey(v)
		case b.Name == "codex_api_key" && s.codexConnection != nil:
			s.codexConnection.APIKey = v
			s.codexConnection.HasAPIKey = v != ""
		case b.Name == "claude_api_key" && s.claudeConnection != nil:
			s.claudeConnection.APIKey = v
			s.claudeConnection.HasAPIKey = v != ""
		default:
			return ErrInvalidBinding
		}
	default:
		return ErrInvalidBinding
	}
	return nil
}

func (s *Settings) ResolveBindings() error {
	for _, b := range s.SecretBindings {
		if err := s.ApplyBinding(b); err != nil {
			return err
		}
	}
	return nil
}

// ResolveProfileBindings keeps the profile's own key mappings separate from
// SecretIDs, which grant runtime access to every key in a selected Secret.
func (c *SessionProfileConfig) ResolveProfileBindings(settings *Settings) error {
	files := c.ProfileFiles()
	view := NewSettings(settings.Name())
	view.secretSettings = settings.secretSettings
	view.envVars = c.Environment()
	view.mcpServers = c.MCPServers()
	for _, b := range c.SecretBindings {
		if b.Kind == "file" {
			value, ok := settings.SecretValue(b.SecretKeyRef)
			index := slices.IndexFunc(files, func(f ProfileFile) bool { return f.Path == b.Name })
			if !ok || index < 0 || b.Server != "" {
				return ErrInvalidBinding
			}
			f := &files[index]
			if f.Permissions != "" && f.Permissions != "0400" && f.Permissions != "0600" {
				return ErrInvalidBinding
			}
			f.Content = value
			continue
		}
		if b.Kind == "credential" {
			value, ok := settings.SecretValue(b.SecretKeyRef)
			if !ok || b.Server != "" {
				return ErrInvalidBinding
			}
			switch {
			case b.Name == "codex_api_key" && c.codexConnection != nil:
				c.codexConnection.APIKey = value
				c.codexConnection.HasAPIKey = true
			case b.Name == "claude_api_key" && c.claudeConnection != nil:
				c.claudeConnection.APIKey = value
				c.claudeConnection.HasAPIKey = true
			case b.Name == "pi_api_key" && c.piConnection != nil:
				c.piConnection.APIKey = value
				c.piConnection.HasAPIKey = true
			default:
				return ErrInvalidBinding
			}
			continue
		}
		if view.ApplyBinding(b) != nil {
			return ErrInvalidBinding
		}
	}
	c.SetEnvironment(view.EnvVars())
	c.SetProfileFiles(files)
	return nil
}
