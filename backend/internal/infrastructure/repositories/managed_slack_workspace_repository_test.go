package repositories

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
)

func TestManagedSlackWorkspaceRegistrationIsImmutableAndIdempotent(t *testing.T) {
	repo := NewKVStoreManagedSlackWorkspaceRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")

	workspaceID, found, err := repo.Get(t.Context())
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, workspaceID)

	registered, err := repo.Register(t.Context(), "T12345")
	require.NoError(t, err)
	require.Equal(t, "T12345", registered)

	registered, err = repo.Register(t.Context(), "T12345")
	require.NoError(t, err)
	require.Equal(t, "T12345", registered)

	registered, err = repo.Register(t.Context(), "T99999")
	require.NoError(t, err)
	require.Equal(t, "T12345", registered)

	workspaceID, found, err = repo.Get(t.Context())
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "T12345", workspaceID)
}

func TestManagedSlackWorkspaceConcurrentFirstRegistrationConverges(t *testing.T) {
	repo := NewKVStoreManagedSlackWorkspaceRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	const writers = 16
	results := make(chan string, writers)
	errors := make(chan error, writers)
	var wait sync.WaitGroup
	for i := range writers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			workspaceID, err := repo.Register(t.Context(), fmt.Sprintf("T%05d", i))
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
	registered, found, err := repo.Get(t.Context())
	require.NoError(t, err)
	require.True(t, found)
	for result := range results {
		require.Equal(t, registered, result)
	}
}
