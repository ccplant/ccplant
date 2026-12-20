package modelprovider

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompatibleAPISecretReusesConnectionAcrossAgents(t *testing.T) {
	for _, values := range []map[string]string{
		{"base_url": "https://gateway.example/v1", "api_key": "fixture"},
		{"codex_base_url": "https://gateway.example/v1", "codex_api_key": "fixture"},
	} {
		for agent, expectedURL := range map[string]string{
			"codex":  "https://gateway.example/v1",
			"claude": "https://gateway.example",
			"pi":     "https://gateway.example/v1",
		} {
			connection, err := ApplyCompatibleAPISecret(values, agent, nil)
			require.NoError(t, err)
			require.Equal(t, expectedURL, connection.BaseURL)
			require.Equal(t, "fixture", connection.APIKey)
		}
	}
}

func TestCompatibleAPISecretRejectsAmbiguousOrIncompleteCredentials(t *testing.T) {
	for _, values := range []map[string]string{
		{"codex_base_url": "https://codex.example", "codex_api_key": "codex", "pi_base_url": "https://pi.example", "pi_api_key": "pi"},
		{"base_url": "https://shared.example", "api_key": "shared", "claude_base_url": "https://claude.example"},
		{"base_url": "https://shared.example", "codex_base_url": "https://codex.example", "codex_api_key": "codex"},
	} {
		_, err := ApplyCompatibleAPISecret(values, "claude", nil)
		require.Error(t, err)
	}
}
