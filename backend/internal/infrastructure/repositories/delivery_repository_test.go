package repositories

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

func newDeliveryTestRepository(t *testing.T) *DeliveryRepository {
	t.Helper()
	store, err := kvstore.NewLibSQLStore(context.Background(), "file://"+filepath.Join(t.TempDir(), "deliveries.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return NewDeliveryRepository(store, "test")
}

func TestDeliveryRepositoryEnqueueIsIdempotentAndClaimIsExclusive(t *testing.T) {
	repo := newDeliveryTestRepository(t)
	payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "hello", StopFirst: true})
	require.NoError(t, err)
	first, created, err := repo.Enqueue(context.Background(), &entities.Delivery{IdempotencyKey: "slack-event-1", Destination: entities.DeliveryDestinationAgent, Payload: payload})
	require.NoError(t, err)
	require.True(t, created)
	second, created, err := repo.Enqueue(context.Background(), &entities.Delivery{IdempotencyKey: "slack-event-1", Destination: entities.DeliveryDestinationAgent, Payload: payload})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, first.ID, second.ID)

	now := time.Now().UTC()
	claim, err := repo.ClaimNext(context.Background(), "worker-a", []entities.DeliveryDestination{entities.DeliveryDestinationAgent}, now, time.Minute)
	require.NoError(t, err)
	require.Equal(t, entities.OutboxDeliveryLeased, claim.Status)
	require.Equal(t, int64(1), claim.LeaseGeneration)
	none, err := repo.ClaimNext(context.Background(), "worker-b", nil, now.Add(time.Second), time.Minute)
	require.NoError(t, err)
	require.Nil(t, none)
	require.ErrorIs(t, repo.Complete(context.Background(), claim.ID, "worker-b", claim.LeaseGeneration, now), portrepos.ErrDeliveryConflict)
	require.NoError(t, repo.Complete(context.Background(), claim.ID, "worker-a", claim.LeaseGeneration, now.Add(time.Second)))
	stored, err := repo.Get(context.Background(), claim.ID)
	require.NoError(t, err)
	require.Equal(t, entities.OutboxDeliveryDelivered, stored.Status)
}

func TestDeliveryRepositoryExpiredLeaseCanBeRetriedAndReclaimed(t *testing.T) {
	repo := newDeliveryTestRepository(t)
	payload, err := json.Marshal(entities.SlackDeliveryPayload{SessionID: "session-1", SlackBotID: "bot-1", Channel: "C1", ThreadTS: "1.2", Cursor: "7", Message: "done"})
	require.NoError(t, err)
	delivery, _, err := repo.Enqueue(context.Background(), &entities.Delivery{IdempotencyKey: "session-1:7", Destination: entities.DeliveryDestinationSlack, Payload: payload})
	require.NoError(t, err)
	now := time.Now().UTC()
	first, err := repo.ClaimNext(context.Background(), "worker-a", nil, now, time.Second)
	require.NoError(t, err)
	second, err := repo.ClaimNext(context.Background(), "worker-b", nil, now.Add(2*time.Second), time.Minute)
	require.NoError(t, err)
	require.Equal(t, delivery.ID, second.ID)
	require.Equal(t, int64(2), second.LeaseGeneration)
	require.ErrorIs(t, repo.Complete(context.Background(), delivery.ID, "worker-a", first.LeaseGeneration, now.Add(2*time.Second)), portrepos.ErrDeliveryConflict)

	retryAt := now.Add(10 * time.Second)
	require.NoError(t, repo.Retry(context.Background(), delivery.ID, "worker-b", second.LeaseGeneration, "temporary", retryAt, now.Add(3*time.Second)))
	none, err := repo.ClaimNext(context.Background(), "worker-c", nil, now.Add(9*time.Second), time.Minute)
	require.NoError(t, err)
	require.Nil(t, none)
	third, err := repo.ClaimNext(context.Background(), "worker-c", nil, retryAt, time.Minute)
	require.NoError(t, err)
	require.Equal(t, int64(3), third.LeaseGeneration)
}

func TestDeliveryRepositoryFailedDeliveryIsTerminal(t *testing.T) {
	repo := newDeliveryTestRepository(t)
	payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "bad"})
	require.NoError(t, err)
	delivery, _, err := repo.Enqueue(context.Background(), &entities.Delivery{IdempotencyKey: "bad-1", Destination: entities.DeliveryDestinationAgent, Payload: payload})
	require.NoError(t, err)
	now := time.Now().UTC()
	claim, err := repo.ClaimNext(context.Background(), "worker-a", nil, now, time.Minute)
	require.NoError(t, err)
	require.NoError(t, repo.Fail(context.Background(), delivery.ID, "worker-a", claim.LeaseGeneration, "permanent", now.Add(time.Second)))
	stored, err := repo.Get(context.Background(), delivery.ID)
	require.NoError(t, err)
	require.Equal(t, entities.OutboxDeliveryFailed, stored.Status)
	require.Equal(t, "permanent", stored.LastError)
	none, err := repo.ClaimNext(context.Background(), "worker-b", nil, now.Add(2*time.Minute), time.Minute)
	require.NoError(t, err)
	require.Nil(t, none)
}
