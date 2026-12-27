package notification

import (
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"net/http/httptest"

	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestManagedSlackWorkspaceIDUsesTrustedWorkerWorkspace(t *testing.T) {
	withWorkspaceRequest(t, func(ctx context.Context) {
		t.Setenv("SLACK_BOT_TOKEN", "")
		t.Setenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID", "  T-E2E  ")

		service, err := NewService(t.TempDir())
		require.NoError(t, err)

		workspaceID, err := service.ManagedSlackWorkspaceID(ctx)
		require.NoError(t, err)
		require.Equal(t, "T-E2E", workspaceID)
	})
}

type managedWorkspaceRepositoryStub struct {
	workspaceID string
	found       bool
	err         error
}

func (r *managedWorkspaceRepositoryStub) Get(context.Context, auth.ManagedWorkspaceGrant[auth.ManagedWorkspaceRead]) (string, bool, error) {
	return r.workspaceID, r.found, r.err
}

func (r *managedWorkspaceRepositoryStub) Register(_ context.Context, workspaceID string, _ auth.ManagedWorkspaceGrant[auth.ManagedWorkspaceRegister]) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	if !r.found {
		r.workspaceID, r.found = workspaceID, true
	}
	return r.workspaceID, nil
}

func TestManagedSlackWorkspaceUsesWorkerRegistrationWithoutBotToken(t *testing.T) {
	withWorkspaceRequest(t, func(ctx context.Context) {
		t.Setenv("SLACK_BOT_TOKEN", "")
		t.Setenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID", "")
		service, err := NewService(t.TempDir())
		require.NoError(t, err)
		repo := &managedWorkspaceRepositoryStub{}
		service.SetManagedSlackWorkspaceRepository(repo)

		require.NoError(t, service.RegisterManagedSlackWorkspace(ctx, "T12345"))
		workspaceID, err := service.ManagedSlackWorkspaceID(ctx)
		require.NoError(t, err)
		require.Equal(t, "T12345", workspaceID)
		require.NoError(t, service.RegisterManagedSlackWorkspace(ctx, "T12345"))
		require.ErrorIs(t, service.RegisterManagedSlackWorkspace(ctx, "T99999"), ErrManagedSlackWorkspaceConflict)
		require.Error(t, service.RegisterManagedSlackWorkspace(ctx, ""))
	})
}

func TestManagedSlackWorkspaceDoesNotHidePersistenceFailure(t *testing.T) {
	withWorkspaceRequest(t, func(ctx context.Context) {
		t.Setenv("SLACK_BOT_TOKEN", "")
		t.Setenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID", "")
		service, err := NewService(t.TempDir())
		require.NoError(t, err)
		service.SetManagedSlackWorkspaceRepository(&managedWorkspaceRepositoryStub{err: errors.New("storage unavailable")})

		_, err = service.ManagedSlackWorkspaceID(ctx)
		require.ErrorContains(t, err, "storage unavailable")
	})
}

func withWorkspaceRequest(t *testing.T, fn func(context.Context)) {
	t.Helper()
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer workspace-fixture")
	called := false
	err := serviceauth.NewWorkers("control-fixture", "workspace-fixture").Slack(func(c echo.Context) error { called = true; fn(c.Request().Context()); return nil })(echo.New().NewContext(req, httptest.NewRecorder()))
	require.NoError(t, err)
	require.True(t, called)
}
