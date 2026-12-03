package sessionttl

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
)

func newTestRepository() *KVRepository {
	return NewKVRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
}

func TestKVRepositorySchedulesListsAndDeletesDueRequests(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepository()
	now := time.Now().UTC()

	require.NoError(t, repo.Schedule(ctx, "later", now.Add(time.Hour)))
	require.NoError(t, repo.Schedule(ctx, "due", now.Add(-time.Minute)))
	due, err := repo.ListDue(ctx, now)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, "due", due[0].SessionID)

	require.NoError(t, repo.Delete(ctx, due[0]))
	due, err = repo.ListDue(ctx, now.Add(2*time.Hour))
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, "later", due[0].SessionID)
	require.Equal(t, now.Add(time.Hour), due[0].DeleteAt)
}

func TestKVRepositoryUpdateFencesStaleDeletion(t *testing.T) {
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+t.TempDir()+"/ttl.db", "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	repo := NewKVRepository(store, "test")
	now := time.Now().UTC()
	require.NoError(t, repo.Schedule(ctx, "session", now.Add(-time.Minute)))
	stale, err := repo.ListDue(ctx, now)
	require.NoError(t, err)
	require.NoError(t, repo.Schedule(ctx, "session", now.Add(time.Hour)))

	require.ErrorIs(t, repo.Delete(ctx, stale[0]), kvstore.ErrConflict)
	current, err := repo.ListDue(ctx, now.Add(2*time.Hour))
	require.NoError(t, err)
	require.Len(t, current, 1)
	require.Equal(t, now.Add(time.Hour), current[0].DeleteAt)
}

func TestKVRepositoryRejectsIncompleteRequest(t *testing.T) {
	repo := newTestRepository()
	require.Error(t, repo.Schedule(context.Background(), "", time.Now()))
	require.Error(t, repo.Schedule(context.Background(), "session", time.Time{}))
}
