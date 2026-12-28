package sessionttl

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func newTestRepository() *KVRepository {
	return NewKVRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
}

func TestKVRepositoryListsV1RequestsDuringRollingUpgrade(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	repo := NewKVRepository(kvstore.NewKubernetesStore(client), "test")
	deleteAt := time.Now().UTC().Add(-time.Minute)
	legacy, err := json.Marshal(Deletion{SessionID: "legacy", DeleteAt: deleteAt})
	require.NoError(t, err)
	_, err = client.CoreV1().ConfigMaps("test").Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      keyPrefix + "legacy",
			Namespace: "test",
			Labels:    map[string]string{deletionLabel: deletionLabelV1},
		},
		Data: map[string]string{"deletion.json": string(legacy)},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	due, err := repo.ListDue(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, "legacy", due[0].SessionID)
	require.Zero(t, due[0].TTL)
}

func TestKVRepositorySchedulesListsAndDeletesDueRequests(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepository()
	now := time.Now().UTC()

	require.NoError(t, repo.Schedule(ctx, "later", now.Add(time.Hour), time.Minute))
	require.NoError(t, repo.Schedule(ctx, "due", now.Add(-time.Minute), time.Minute))
	due, err := repo.ListDue(ctx, now)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, "due", due[0].SessionID)
	require.Equal(t, time.Minute, due[0].TTL)
	require.Empty(t, due[0].Phase)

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
	require.NoError(t, repo.Schedule(ctx, "session", now.Add(-time.Minute), time.Minute))
	stale, err := repo.ListDue(ctx, now)
	require.NoError(t, err)
	require.True(t, repo.Current(ctx, stale[0], now))
	require.NoError(t, repo.Schedule(ctx, "session", now.Add(time.Hour), time.Minute))

	require.False(t, repo.Current(ctx, stale[0], now))
	require.ErrorIs(t, repo.Delete(ctx, stale[0]), kvstore.ErrConflict)
	require.ErrorIs(t, repo.Reschedule(ctx, stale[0], now.Add(2*time.Hour), PhaseScheduled), kvstore.ErrConflict)
	current, err := repo.ListDue(ctx, now.Add(2*time.Hour))
	require.NoError(t, err)
	require.Len(t, current, 1)
	require.Equal(t, now.Add(time.Hour), current[0].DeleteAt)
}

func TestKVRepositoryReschedulesActiveDeadline(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepository()
	now := time.Now().UTC()
	require.NoError(t, repo.Schedule(ctx, "session", now.Add(-time.Minute), time.Minute))
	due, err := repo.ListDue(ctx, now)
	require.NoError(t, err)
	require.Len(t, due, 1)

	deadline := now.Add(time.Minute)
	require.NoError(t, repo.Reschedule(ctx, due[0], deadline, PhaseScheduled))
	due, err = repo.ListDue(ctx, now)
	require.NoError(t, err)
	require.Empty(t, due)
	due, err = repo.ListDue(ctx, deadline)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, PhaseScheduled, due[0].Phase)
	require.Equal(t, time.Minute, due[0].TTL)
}

func TestKVRepositoryRejectsIncompleteRequest(t *testing.T) {
	repo := newTestRepository()
	require.Error(t, repo.Schedule(context.Background(), "", time.Now(), time.Minute))
	require.Error(t, repo.Schedule(context.Background(), "session", time.Time{}, time.Minute))
	require.Error(t, repo.Schedule(context.Background(), "session", time.Now(), 0))
}
