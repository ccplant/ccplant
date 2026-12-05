package notification

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestManagedSlackWorkspaceIDUsesTrustedWorkerWorkspace(t *testing.T) {
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Setenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID", "  T-E2E  ")

	service, err := NewService(t.TempDir())
	require.NoError(t, err)

	workspaceID, err := service.ManagedSlackWorkspaceID()
	require.NoError(t, err)
	require.Equal(t, "T-E2E", workspaceID)
}
