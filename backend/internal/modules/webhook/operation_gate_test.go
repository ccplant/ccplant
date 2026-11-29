package webhook

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWebhookOperationGatePauseWaitsForAdmittedDelivery(t *testing.T) {
	gate := newWebhookOperationGate()
	deliveryStarted := make(chan struct{})
	releaseDelivery := make(chan struct{})
	deliveryDone := make(chan struct{})
	updateDone := make(chan struct{})
	var sessionCreated atomic.Bool
	var paused atomic.Bool

	go func() {
		require.NoError(t, gate.delivery("webhook-1", func() error {
			close(deliveryStarted)
			<-releaseDelivery
			require.False(t, paused.Load(), "an admitted delivery must finish before pause commits")
			sessionCreated.Store(true)
			return nil
		}))
		close(deliveryDone)
	}()
	<-deliveryStarted

	go func() {
		require.NoError(t, gate.update("webhook-1", func() error {
			paused.Store(true)
			return nil
		}))
		close(updateDone)
	}()

	select {
	case <-updateDone:
		t.Fatal("pause committed while an admitted delivery was still running")
	case <-time.After(25 * time.Millisecond):
	}

	close(releaseDelivery)
	<-deliveryDone
	<-updateDone
	require.True(t, sessionCreated.Load())
	require.True(t, paused.Load())
}

func TestWebhookOperationGatePausedDeliveryCannotOvertakeResume(t *testing.T) {
	gate := newWebhookOperationGate()
	updateStarted := make(chan struct{})
	releaseUpdate := make(chan struct{})
	deliveryDone := make(chan struct{})
	var active atomic.Bool

	go func() {
		require.NoError(t, gate.update("webhook-1", func() error {
			close(updateStarted)
			<-releaseUpdate
			active.Store(true)
			return nil
		}))
	}()
	<-updateStarted

	go func() {
		require.NoError(t, gate.delivery("webhook-1", func() error {
			require.True(t, active.Load(), "delivery must observe the completed resume")
			return nil
		}))
		close(deliveryDone)
	}()

	select {
	case <-deliveryDone:
		t.Fatal("delivery overtook the in-progress resume")
	case <-time.After(25 * time.Millisecond):
	}
	close(releaseUpdate)
	<-deliveryDone
}
