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

func TestDeliveryRepositoryTracePreservesEveryAcceptedTransition(t *testing.T) {
	repo := newDeliveryTestRepository(t)
	payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "hello"})
	require.NoError(t, err)
	delivery, _, err := repo.Enqueue(context.Background(), &entities.Delivery{
		TraceID: "trace-observable", SessionID: "session-1", IdempotencyKey: "trace-event-1",
		Destination: entities.DeliveryDestinationAgent, Payload: payload,
	})
	require.NoError(t, err)
	now := time.Now().UTC()
	first, err := repo.ClaimNext(context.Background(), "worker-a", nil, now, time.Minute)
	require.NoError(t, err)
	require.NoError(t, repo.Retry(context.Background(), delivery.ID, "worker-a", first.LeaseGeneration, "temporary", now, now.Add(time.Second)))
	second, err := repo.ClaimNext(context.Background(), "worker-b", nil, now.Add(2*time.Second), time.Minute)
	require.NoError(t, err)
	require.NoError(t, repo.Complete(context.Background(), delivery.ID, "worker-b", second.LeaseGeneration, now.Add(3*time.Second)))

	trace, err := repo.Trace(context.Background(), "trace-observable")
	require.NoError(t, err)
	require.Len(t, trace.Deliveries, 1)
	require.Equal(t, entities.OutboxDeliveryDelivered, trace.Deliveries[0].Status)
	require.Equal(t, []entities.DeliveryEventType{
		entities.DeliveryEventQueued, entities.DeliveryEventClaimed, entities.DeliveryEventRetryScheduled,
		entities.DeliveryEventClaimed, entities.DeliveryEventDelivered,
	}, eventTypes(trace.Events))
	require.Equal(t, len(trace.Events), trace.JournalEventCount)
	require.Equal(t, len(trace.Events), trace.ProjectedEventCount)
	require.True(t, trace.ProjectionComplete)
	for i, event := range trace.Events {
		require.Equal(t, int64(i+1), event.Sequence)
		require.Equal(t, delivery.ID, event.DeliveryID)
		require.Equal(t, "trace-observable", event.TraceID)
	}
	records, err := repo.store.List(context.Background(), kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: "test",
		LabelSelector: deliveryEventLabelResource + "=true," + deliveryEventLabelTrace + "=" + deliveryLabelHash("trace-observable")})
	require.NoError(t, err)
	require.Len(t, records, len(trace.Events), "each journal event must also exist in the dedicated event table")
	require.NoError(t, repo.store.Delete(context.Background(), records[0].Kind, records[0].Namespace, records[0].Key, records[0].Version))

	incomplete, err := repo.Trace(context.Background(), "trace-observable")
	require.NoError(t, err)
	require.Equal(t, trace.Events, incomplete.Events, "the authoritative journal remains observable")
	require.Equal(t, len(trace.Events), incomplete.JournalEventCount)
	require.Equal(t, len(trace.Events)-1, incomplete.ProjectedEventCount)
	require.False(t, incomplete.ProjectionComplete, "a missing event-table row must be explicit")
}

func TestDeliveryRepositoryEventConflictRollsBackStateTransition(t *testing.T) {
	repo := newDeliveryTestRepository(t)
	payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "hello"})
	require.NoError(t, err)
	delivery, _, err := repo.Enqueue(context.Background(), &entities.Delivery{
		TraceID: "trace-atomic", SessionID: "session-1", IdempotencyKey: "trace-atomic-1",
		Destination: entities.DeliveryDestinationAgent, Payload: payload,
	})
	require.NoError(t, err)
	conflicting := entities.DeliveryEvent{ID: delivery.ID + "-00000000000000000002", DeliveryID: delivery.ID,
		TraceID: delivery.TraceID, Sequence: 2, Type: entities.DeliveryEventClaimed, Status: entities.OutboxDeliveryLeased, CreatedAt: time.Now().UTC()}
	record, err := repo.encodeEvent(conflicting)
	require.NoError(t, err)
	_, err = repo.store.Create(context.Background(), record)
	require.NoError(t, err)

	_, err = repo.ClaimNext(context.Background(), "worker-a", nil, time.Now().UTC(), time.Minute)
	require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
	stored, err := repo.Get(context.Background(), delivery.ID)
	require.NoError(t, err)
	require.Equal(t, entities.OutboxDeliveryPending, stored.Status)
	require.Zero(t, stored.Attempts)
	require.Len(t, stored.EventJournal, 1)
}

func eventTypes(events []entities.DeliveryEvent) []entities.DeliveryEventType {
	result := make([]entities.DeliveryEventType, 0, len(events))
	for _, event := range events {
		result = append(result, event.Type)
	}
	return result
}
