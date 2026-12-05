package notification

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestManagedSlackWorkspaceIDUsesTrustedWorkerWorkspace(t *testing.T) {
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Setenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID", "  T-E2E  ")

	service, err := NewService(t.TempDir())
	require.NoError(t, err)

	workspaceID, err := service.ManagedSlackWorkspaceID(t.Context())
	require.NoError(t, err)
	require.Equal(t, "T-E2E", workspaceID)
}

type managedWorkspaceRepositoryStub struct {
	workspaceID string
	found       bool
	err         error
}

func (r *managedWorkspaceRepositoryStub) Get(context.Context) (string, bool, error) {
	return r.workspaceID, r.found, r.err
}

func (r *managedWorkspaceRepositoryStub) Register(_ context.Context, workspaceID string) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	if !r.found {
		r.workspaceID, r.found = workspaceID, true
	}
	return r.workspaceID, nil
}

func TestManagedSlackWorkspaceUsesWorkerRegistrationWithoutBotToken(t *testing.T) {
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Setenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID", "")
	service, err := NewService(t.TempDir())
	require.NoError(t, err)
	repo := &managedWorkspaceRepositoryStub{}
	service.SetManagedSlackWorkspaceRepository(repo)

	require.NoError(t, service.RegisterManagedSlackWorkspace(t.Context(), "T12345"))
	workspaceID, err := service.ManagedSlackWorkspaceID(t.Context())
	require.NoError(t, err)
	require.Equal(t, "T12345", workspaceID)
	require.NoError(t, service.RegisterManagedSlackWorkspace(t.Context(), "T12345"))
	require.ErrorIs(t, service.RegisterManagedSlackWorkspace(t.Context(), "T99999"), ErrManagedSlackWorkspaceConflict)
	require.Error(t, service.RegisterManagedSlackWorkspace(t.Context(), ""))
}

func TestManagedSlackWorkspaceDoesNotHidePersistenceFailure(t *testing.T) {
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Setenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID", "")
	service, err := NewService(t.TempDir())
	require.NoError(t, err)
	service.SetManagedSlackWorkspaceRepository(&managedWorkspaceRepositoryStub{err: errors.New("storage unavailable")})

	_, err = service.ManagedSlackWorkspaceID(t.Context())
	require.ErrorContains(t, err, "storage unavailable")
}
