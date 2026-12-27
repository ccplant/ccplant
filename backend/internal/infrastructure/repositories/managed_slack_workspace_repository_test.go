package repositories

import (
	"context"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"net/http/httptest"

	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
)

func TestManagedSlackWorkspaceRegistrationIsImmutableAndIdempotent(t *testing.T) {
	withWorkspaceRequest(t, func(ctx context.Context) {
		repo := NewKVStoreManagedSlackWorkspaceRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")

		workspaceID, found, err := getRegisteredWorkspace(ctx, repo)
		require.NoError(t, err)
		require.False(t, found)
		require.Empty(t, workspaceID)

		registered, err := registerWorkspace(ctx, repo, "T12345")
		require.NoError(t, err)
		require.Equal(t, "T12345", registered)

		registered, err = registerWorkspace(ctx, repo, "T12345")
		require.NoError(t, err)
		require.Equal(t, "T12345", registered)

		registered, err = registerWorkspace(ctx, repo, "T99999")
		require.NoError(t, err)
		require.Equal(t, "T12345", registered)

		workspaceID, found, err = getRegisteredWorkspace(ctx, repo)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, "T12345", workspaceID)
	})
}

func TestManagedSlackWorkspaceConcurrentFirstRegistrationConverges(t *testing.T) {
	withWorkspaceRequest(t, func(ctx context.Context) {
		repo := NewKVStoreManagedSlackWorkspaceRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
		const writers = 16
		results := make(chan string, writers)
		errors := make(chan error, writers)
		var wait sync.WaitGroup
		for i := range writers {
			wait.Add(1)
			go func() {
				defer wait.Done()
				workspaceID, err := registerWorkspace(ctx, repo, fmt.Sprintf("T%05d", i))
				results <- workspaceID
				errors <- err
			}()
		}
		wait.Wait()
		close(results)
		close(errors)

		for err := range errors {
			require.NoError(t, err)
		}
		registered, found, err := getRegisteredWorkspace(ctx, repo)
		require.NoError(t, err)
		require.True(t, found)
		for result := range results {
			require.Equal(t, registered, result)
		}
	})
}

func getRegisteredWorkspace(ctx context.Context, r *KVStoreManagedSlackWorkspaceRepository) (string, bool, error) {
	g, _ := auth.AuthorizeManagedWorkspace[auth.ManagedWorkspaceRead](ctx, auth.ManagedWorkspaceTarget{})
	return r.Get(ctx, g)
}
func registerWorkspace(ctx context.Context, r *KVStoreManagedSlackWorkspaceRepository, id string) (string, error) {
	g, _ := auth.AuthorizeManagedWorkspace[auth.ManagedWorkspaceRegister](ctx, auth.ManagedWorkspaceTarget{Workspace: id})
	return r.Register(ctx, id, g)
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

func TestManagedSlackWorkspaceRejectsUnboundRegistration(t *testing.T) {
	repo := NewKVStoreManagedSlackWorkspaceRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	withWorkspaceRequest(t, func(ctx context.Context) {
		grant, ok := auth.AuthorizeManagedWorkspace[auth.ManagedWorkspaceRegister](ctx, auth.ManagedWorkspaceTarget{Workspace: "T1"})
		require.True(t, ok)
		_, err := repo.Register(ctx, "T2", grant)
		require.Error(t, err)
		_, err = repo.Register(t.Context(), "T1", grant)
		require.Error(t, err)
		_, found, err := getRegisteredWorkspace(ctx, repo)
		require.NoError(t, err)
		require.False(t, found)
	})
}
