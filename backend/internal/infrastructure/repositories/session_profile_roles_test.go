package repositories

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestSessionProfileAPITokenRolesPersist(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "test profile", "alice")
	config := profile.Config()
	config.SetAPITokenRoles([]string{"session-viewer", "custom-role"})
	profile.SetConfig(config)

	repo := &KubernetesSessionProfileRepository{}
	raw, err := json.Marshal(repo.entityToJSON(profile))
	require.NoError(t, err)
	var stored sessionProfileJSON
	require.NoError(t, json.Unmarshal(raw, &stored))
	restored := repo.jsonToEntity(&stored)
	result := restored.Config()
	require.Equal(t, []string{"session-viewer", "custom-role"}, result.APITokenRoles())
}
