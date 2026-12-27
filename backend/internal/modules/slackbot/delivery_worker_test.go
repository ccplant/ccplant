package slackbot

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type deliveryWorkerAPIFake struct {
	mu          sync.Mutex
	delivery    *entities.Delivery
	agent       entities.AgentDeliveryPayload
	completed   chan struct{}
	failed      chan struct{}
	deliverErr  error
	dispatchErr error
}

func (f *deliveryWorkerAPIFake) ClaimDelivery(ctx context.Context, _ string) (*entities.Delivery, error) {
	f.mu.Lock()
	if f.delivery != nil {
		delivery := f.delivery
		f.delivery = nil
		f.mu.Unlock()
		return delivery, nil
	}
	f.mu.Unlock()
	<-ctx.Done()
	return nil, ctx.Err()
}
func (f *deliveryWorkerAPIFake) CompleteDelivery(_ context.Context, _ *entities.Delivery, _ string) error {
	close(f.completed)
	return nil
}
func (*deliveryWorkerAPIFake) RetryDelivery(context.Context, *entities.Delivery, string, string, time.Duration) error {
	return nil
}
func (f *deliveryWorkerAPIFake) FailDelivery(context.Context, *entities.Delivery, string, string) error {
	close(f.failed)
	return nil
}
func (f *deliveryWorkerAPIFake) ExecuteAgentDelivery(_ context.Context, payload entities.AgentDeliveryPayload) error {
	f.agent = payload
	return f.deliverErr
}

func TestDeliveryWorkerTerminatesPermanentFailure(t *testing.T) {
	payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "bad"})
	require.NoError(t, err)
	api := &deliveryWorkerAPIFake{
		delivery:  &entities.Delivery{ID: "delivery-1", Destination: entities.DeliveryDestinationAgent, Payload: payload, Attempts: deliveryMaxAttempts},
		completed: make(chan struct{}), failed: make(chan struct{}), deliverErr: context.DeadlineExceeded,
	}
	ctx, cancel := context.WithCancel(context.Background())
	go NewDeliveryWorker(api, &deliverySlackFake{}, "worker-1").Run(ctx)
	select {
	case <-api.failed:
	case <-time.After(time.Second):
		t.Fatal("permanent delivery failure was not terminalized")
	}
	cancel()
}

type deliverySlackFake struct {
	message, channel, thread, token string
}

func (f *deliverySlackFake) DeliveryBotToken(context.Context, string) (string, error) {
	return "token", nil
}
func (f *deliverySlackFake) PostMessage(_ context.Context, channel, thread, message, token string) error {
	f.channel, f.thread, f.message, f.token = channel, thread, message, token
	return nil
}
func (f *deliverySlackFake) PostMessageBlocks(context.Context, string, string, string, []SlackMessageBlock, string) error {
	return nil
}

func TestDeliveryWorkerDispatchesPersistedAgentDelivery(t *testing.T) {
	payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: "session-1", Message: "follow up", StopFirst: true})
	require.NoError(t, err)
	api := &deliveryWorkerAPIFake{delivery: &entities.Delivery{ID: "delivery-1", Destination: entities.DeliveryDestinationAgent, Payload: payload}, completed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	worker := NewDeliveryWorker(api, &deliverySlackFake{}, "worker-1")
	go worker.Run(ctx)
	select {
	case <-api.completed:
	case <-time.After(time.Second):
		t.Fatal("delivery was not completed")
	}
	cancel()
	require.Equal(t, "session-1", api.agent.SessionID)
	require.Equal(t, "follow up", api.agent.Message)
	require.True(t, api.agent.StopFirst)
}

func TestDeliveryWorkerDispatchesPersistedSlackDelivery(t *testing.T) {
	payload, err := json.Marshal(entities.SlackDeliveryPayload{SlackBotID: "bot-1", Channel: "C1", ThreadTS: "1.2", Message: "done"})
	require.NoError(t, err)
	api := &deliveryWorkerAPIFake{delivery: &entities.Delivery{ID: "delivery-1", Destination: entities.DeliveryDestinationSlack, Payload: payload}, completed: make(chan struct{})}
	slack := &deliverySlackFake{}
	ctx, cancel := context.WithCancel(context.Background())
	go NewDeliveryWorker(api, slack, "worker-1").Run(ctx)
	select {
	case <-api.completed:
	case <-time.After(time.Second):
		t.Fatal("delivery was not completed")
	}
	cancel()
	require.Equal(t, "C1", slack.channel)
	require.Equal(t, "1.2", slack.thread)
	require.Equal(t, "done", slack.message)
	require.Equal(t, "token", slack.token)
}

func (f *deliveryWorkerAPIFake) DispatchDelivery(context.Context, *entities.Delivery, string) error {
	return f.dispatchErr
}

func TestDeliveryWorkerRevokedAfterClaim(t *testing.T) {
	api := &deliveryWorkerAPIFake{dispatchErr: context.Canceled}
	slack := &deliverySlackFake{}
	worker := NewDeliveryWorker(api, slack, "worker-1")
	for _, dest := range []entities.DeliveryDestination{entities.DeliveryDestinationAgent, entities.DeliveryDestinationSlack} {
		d := &entities.Delivery{Destination: dest, Payload: json.RawMessage(`{"session_id":"id","channel":"C1","slackbot_id":"bot","message":"blocked"}`)}
		require.ErrorIs(t, worker.deliver(t.Context(), d), context.Canceled)
	}
	require.Empty(t, slack.message)
	require.Empty(t, api.agent.Message)
}
