package repositories

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	da "github.com/takutakahashi/agentapi-proxy/internal/deliveryauth"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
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
	withDeliveryWorker(t, func(ctx context.Context) {
		repo := newDeliveryTestRepository(t)
		payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "hello", StopFirst: true})
		require.NoError(t, err)
		first, created, err := enqueueTestDelivery(ctx, repo, &entities.Delivery{SessionID: "session-1", IdempotencyKey: "slack-event-1", Destination: entities.DeliveryDestinationAgent, Payload: payload})
		require.NoError(t, err)
		require.True(t, created)
		second, created, err := enqueueTestDelivery(ctx, repo, &entities.Delivery{SessionID: "session-1", IdempotencyKey: "slack-event-1", Destination: entities.DeliveryDestinationAgent, Payload: payload})
		require.NoError(t, err)
		require.False(t, created)
		require.Equal(t, first.ID, second.ID)

		now := time.Now().UTC()
		claim, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.ClaimTarget("worker-a", []entities.DeliveryDestination{entities.DeliveryDestinationAgent}), validTestDelivery), "worker-a", []entities.DeliveryDestination{entities.DeliveryDestinationAgent}, now, time.Minute)
		require.NoError(t, err)
		require.Equal(t, entities.OutboxDeliveryLeased, claim.Status)
		require.Equal(t, int64(1), claim.LeaseGeneration)
		none, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-b"}, validTestDelivery), "worker-b", nil, now.Add(time.Second), time.Minute)
		require.NoError(t, err)
		require.Nil(t, none)
		require.ErrorIs(t, repo.Complete(da.Bind[da.Complete](ctx, leaseTarget(claim), validTestDelivery), claim.ID, "worker-b", claim.LeaseGeneration, now), portrepos.ErrDeliveryConflict)
		_, err = repo.Dispatch(da.Bind[da.Dispatch](ctx, leaseTarget(claim), validTestDelivery), claim.ID, now)
		require.NoError(t, err)
		require.NoError(t, repo.Complete(da.Bind[da.Complete](ctx, leaseTarget(claim), validTestDelivery), claim.ID, "worker-a", claim.LeaseGeneration, now.Add(time.Second)))
		stored, err := repo.Get(da.Bind[da.Read](ctx, da.Target{ID: claim.ID}, validTestDelivery), claim.ID)
		require.NoError(t, err)
		require.Equal(t, entities.OutboxDeliveryDelivered, stored.Status)
	})
}

func TestDeliveryRepositoryExpiredLeaseCanBeRetriedAndReclaimed(t *testing.T) {
	withDeliveryWorker(t, func(ctx context.Context) {
		repo := newDeliveryTestRepository(t)
		payload, err := json.Marshal(entities.SlackDeliveryPayload{SessionID: "session-1", SlackBotID: "bot-1", Channel: "C1", ThreadTS: "1.2", Cursor: "7", Message: "done"})
		require.NoError(t, err)
		delivery, _, err := enqueueTestDelivery(ctx, repo, &entities.Delivery{SessionID: "session-1", IdempotencyKey: "session-1:7", Destination: entities.DeliveryDestinationSlack, Payload: payload})
		require.NoError(t, err)
		now := time.Now().UTC()
		first, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-a"}, validTestDelivery), "worker-a", nil, now, time.Second)
		require.NoError(t, err)
		second, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-b"}, validTestDelivery), "worker-b", nil, now.Add(2*time.Second), time.Minute)
		require.NoError(t, err)
		require.Equal(t, delivery.ID, second.ID)
		require.Equal(t, int64(2), second.LeaseGeneration)
		require.ErrorIs(t, repo.Complete(da.Bind[da.Complete](ctx, leaseTarget(first), validTestDelivery), delivery.ID, "worker-a", first.LeaseGeneration, now.Add(2*time.Second)), portrepos.ErrDeliveryConflict)

		retryAt := now.Add(10 * time.Second)
		require.NoError(t, repo.Retry(da.Bind[da.Retry](ctx, leaseTarget(second), validTestDelivery), delivery.ID, "worker-b", second.LeaseGeneration, "temporary", retryAt, now.Add(3*time.Second)))
		none, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-c"}, validTestDelivery), "worker-c", nil, now.Add(9*time.Second), time.Minute)
		require.NoError(t, err)
		require.Nil(t, none)
		third, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-c"}, validTestDelivery), "worker-c", nil, retryAt, time.Minute)
		require.NoError(t, err)
		require.Equal(t, int64(3), third.LeaseGeneration)
	})
}

func TestDeliveryRepositoryFailedDeliveryIsTerminal(t *testing.T) {
	withDeliveryWorker(t, func(ctx context.Context) {
		repo := newDeliveryTestRepository(t)
		payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "bad"})
		require.NoError(t, err)
		delivery, _, err := enqueueTestDelivery(ctx, repo, &entities.Delivery{SessionID: "session-1", IdempotencyKey: "bad-1", Destination: entities.DeliveryDestinationAgent, Payload: payload})
		require.NoError(t, err)
		now := time.Now().UTC()
		claim, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-a"}, validTestDelivery), "worker-a", nil, now, time.Minute)
		require.NoError(t, err)
		require.NoError(t, repo.Fail(da.Bind[da.Fail](ctx, leaseTarget(claim), validTestDelivery), delivery.ID, "worker-a", claim.LeaseGeneration, "permanent", now.Add(time.Second)))
		stored, err := repo.Get(da.Bind[da.Read](ctx, da.Target{ID: delivery.ID}, validTestDelivery), delivery.ID)
		require.NoError(t, err)
		require.Equal(t, entities.OutboxDeliveryFailed, stored.Status)
		require.Equal(t, "permanent", stored.LastError)
		none, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-b"}, validTestDelivery), "worker-b", nil, now.Add(2*time.Minute), time.Minute)
		require.NoError(t, err)
		require.Nil(t, none)
	})
}

func TestDeliveryRepositoryTracePreservesEveryAcceptedTransition(t *testing.T) {
	withDeliveryWorker(t, func(ctx context.Context) {
		repo := newDeliveryTestRepository(t)
		payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "hello"})
		require.NoError(t, err)
		delivery, _, err := enqueueTestDelivery(ctx, repo, &entities.Delivery{
			TraceID: "trace-observable", SessionID: "session-1", IdempotencyKey: "trace-event-1",
			Destination: entities.DeliveryDestinationAgent, Payload: payload,
		})
		require.NoError(t, err)
		now := time.Now().UTC()
		first, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-a"}, validTestDelivery), "worker-a", nil, now, time.Minute)
		require.NoError(t, err)
		require.NoError(t, repo.Retry(da.Bind[da.Retry](ctx, leaseTarget(first), validTestDelivery), delivery.ID, "worker-a", first.LeaseGeneration, "temporary", now, now.Add(time.Second)))
		second, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-b"}, validTestDelivery), "worker-b", nil, now.Add(2*time.Second), time.Minute)
		require.NoError(t, err)
		_, err = repo.Dispatch(da.Bind[da.Dispatch](ctx, leaseTarget(second), validTestDelivery), second.ID, now.Add(3*time.Second))
		require.NoError(t, err)
		require.NoError(t, repo.Complete(da.Bind[da.Complete](ctx, leaseTarget(second), validTestDelivery), delivery.ID, "worker-b", second.LeaseGeneration, now.Add(3*time.Second)))

		trace, err := repo.Trace(da.Bind[da.Trace](ctx, da.Target{ID: "trace-observable"}, validTestDelivery), "trace-observable")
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

		incomplete, err := repo.Trace(da.Bind[da.Trace](ctx, da.Target{ID: "trace-observable"}, validTestDelivery), "trace-observable")
		require.NoError(t, err)
		require.Equal(t, trace.Events, incomplete.Events, "the authoritative journal remains observable")
		require.Equal(t, len(trace.Events), incomplete.JournalEventCount)
		require.Equal(t, len(trace.Events)-1, incomplete.ProjectedEventCount)
		require.False(t, incomplete.ProjectionComplete, "a missing event-table row must be explicit")
	})
}

func TestDeliveryRepositoryEventConflictRollsBackStateTransition(t *testing.T) {
	withDeliveryWorker(t, func(ctx context.Context) {
		repo := newDeliveryTestRepository(t)
		payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "hello"})
		require.NoError(t, err)
		delivery, _, err := enqueueTestDelivery(ctx, repo, &entities.Delivery{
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

		_, err = repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "worker-a"}, validTestDelivery), "worker-a", nil, time.Now().UTC(), time.Minute)
		require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
		stored, err := repo.Get(da.Bind[da.Read](ctx, da.Target{ID: delivery.ID}, validTestDelivery), delivery.ID)
		require.NoError(t, err)
		require.Equal(t, entities.OutboxDeliveryPending, stored.Status)
		require.Zero(t, stored.Attempts)
		require.Len(t, stored.EventJournal, 1)
	})
}

func eventTypes(events []entities.DeliveryEvent) []entities.DeliveryEventType {
	result := make([]entities.DeliveryEventType, 0, len(events))
	for _, event := range events {
		result = append(result, event.Type)
	}
	return result
}

func withDeliveryWorker(t *testing.T, fn func(context.Context)) {
	t.Helper()
	c := echo.New().NewContext(httptest.NewRequest("POST", "/internal/slack-worker/deliveries", nil), httptest.NewRecorder())
	c.Request().Header.Set("Authorization", "Bearer slack")
	require.NoError(t, serviceauth.NewWorkers("control", "slack").Slack(func(c echo.Context) error { fn(c.Request().Context()); return nil })(c))
}
func validTestDelivery(context.Context, *entities.Delivery) bool { return true }
func leaseTarget(d *entities.Delivery) da.Target {
	return da.Target{ID: d.ID, Owner: d.LeaseOwner, Proof: d.LeaseProof, Generation: d.LeaseGeneration}
}

func TestDeliveryRequestBindingAndReplay(t *testing.T) {
	repo := newDeliveryTestRepository(t)
	d := &entities.Delivery{TraceID: "trace", SessionID: "session", IdempotencyKey: "k", Destination: entities.DeliveryDestinationAgent, Payload: json.RawMessage(`{"message":"hello"}`)}
	_, _, err := repo.Enqueue(context.Background(), d)
	require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
	var detached context.Context
	withDeliveryWorker(t, func(ctx context.Context) {
		target := da.EnqueueTarget(d)
		enqueue := da.Bind[da.Enqueue](ctx, target, validTestDelivery)
		detached = context.WithoutCancel(enqueue)
		row, created, err := repo.Enqueue(enqueue, d)
		require.NoError(t, err)
		require.True(t, created)
		_, err = repo.Get(enqueue, row.ID)
		require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
		changed := *d
		changed.Payload = json.RawMessage(`{"message":"other"}`)
		_, _, err = repo.Enqueue(enqueue, &changed)
		require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
		now := time.Now().UTC()
		claim, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "a"}, validTestDelivery), "a", nil, now, time.Minute)
		require.NoError(t, err)
		require.NotNil(t, claim)
		proof := leaseTarget(claim)
		require.ErrorIs(t, repo.Complete(da.Bind[da.Complete](ctx, proof, validTestDelivery), row.ID, "a", 1, now), portrepos.ErrDeliveryConflict)
		forged := proof
		forged.Proof = "other"
		_, err = repo.Dispatch(da.Bind[da.Dispatch](ctx, forged, validTestDelivery), row.ID, now)
		require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
		dispatch := da.Bind[da.Dispatch](ctx, proof, validTestDelivery)
		_, err = repo.Dispatch(dispatch, row.ID, now.Add(time.Minute))
		require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
		_, err = repo.Dispatch(dispatch, row.ID, now)
		require.NoError(t, err)
		_, err = repo.Dispatch(dispatch, row.ID, now)
		require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
		require.ErrorIs(t, repo.Fail(dispatch, row.ID, "a", 1, "", now), portrepos.ErrDeliveryConflict)
		require.ErrorIs(t, repo.Retry(da.Bind[da.Retry](ctx, proof, validTestDelivery), row.ID, "a", 1, "", now, now.Add(time.Minute)), portrepos.ErrDeliveryConflict)
	})
	_, _, err = repo.Enqueue(detached, d)
	require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
}

func TestDeliveryRevocationRetiresOnlyStaleRow(t *testing.T) {
	repo := newDeliveryTestRepository(t)
	withDeliveryWorker(t, func(ctx context.Context) {
		var ids []string
		for _, session := range []string{"revoked", "live"} {
			d := &entities.Delivery{TraceID: "same", SessionID: session, IdempotencyKey: session, Destination: entities.DeliveryDestinationAgent, Payload: json.RawMessage(`{}`)}
			stored, _, err := enqueueTestDelivery(ctx, repo, d)
			require.NoError(t, err)
			ids = append(ids, stored.ID)
		}
		current := func(_ context.Context, d *entities.Delivery) bool { return d.SessionID == "live" }
		claim, err := repo.ClaimNext(da.Bind[da.Claim](ctx, da.Target{Owner: "w"}, current), "w", nil, time.Now().UTC(), time.Minute)
		require.NoError(t, err)
		require.NotNil(t, claim)
		require.Equal(t, ids[1], claim.ID)
		_, err = repo.Get(da.Bind[da.Read](ctx, da.Target{ID: ids[0]}, current), ids[0])
		require.ErrorIs(t, err, portrepos.ErrDeliveryConflict)
		trace, err := repo.Trace(da.Bind[da.Trace](ctx, da.Target{ID: "same"}, current), "same")
		require.NoError(t, err)
		require.Len(t, trace.Deliveries, 1)
		require.Len(t, trace.Events, 2)
		require.True(t, trace.ProjectionComplete)
		for _, e := range trace.Events {
			require.Equal(t, ids[1], e.DeliveryID)
		}
	})
}

func enqueueTestDelivery(ctx context.Context, repo *DeliveryRepository, d *entities.Delivery) (*entities.Delivery, bool, error) {
	return repo.Enqueue(da.Bind[da.Enqueue](ctx, da.EnqueueTarget(d), validTestDelivery), d)
}
