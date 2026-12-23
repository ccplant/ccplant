package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

func TestHeartbeatWatchdogKeepsStandbyHealthy(t *testing.T) {
	w := &managerHeartbeatWatchdog{}
	if !w.healthy(time.Now().Add(time.Hour), time.Second) || w.lastProgressTimestamp() != 0 {
		t.Fatal("standby should be live without recording heartbeat progress")
	}
}

func TestHeartbeatWatchdogTracksUnsuccessfulAttempts(t *testing.T) {
	w := &managerHeartbeatWatchdog{}
	w.run(context.Background(), func(ctx context.Context) {
		attempts := 0
		runManagerHeartbeatLoop(ctx, time.Millisecond, 2*time.Millisecond, func(attemptCtx context.Context) {
			w.progress("send parent heartbeat")
			<-attemptCtx.Done() // Every attempt fails.
			w.progress("waiting for next iteration")
			attempts++
			if !w.healthy(time.Now(), managerHeartbeatStallTimeout) {
				t.Fatal("completed attempts must keep the watchdog healthy")
			}
			if attempts == 3 {
				w.cancelWork()
			}
		})
		if attempts != 3 || w.lastProgressTimestamp() == 0 {
			t.Fatalf("completed attempts = %d, want 3 with progress recorded", attempts)
		}
	})
}

func TestHeartbeatWatchdogFailover(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	firstPod, stopFirstPod := context.WithCancel(ctx)
	defer stopFirstPod()
	w := &managerHeartbeatWatchdog{}
	client := fake.NewSimpleClientset()
	startElector := func(ctx context.Context, identity string, work func(context.Context)) {
		t.Helper()
		elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
			Lock: &resourcelock.LeaseLock{
				LeaseMeta:  metav1.ObjectMeta{Name: "manager", Namespace: "test"},
				Client:     client.CoordinationV1(),
				LockConfig: resourcelock.ResourceLockConfig{Identity: identity},
			},
			LeaseDuration: time.Second,
			RenewDeadline: 500 * time.Millisecond,
			RetryPeriod:   50 * time.Millisecond,
			Callbacks:     leaderelection.LeaderCallbacks{OnStartedLeading: work, OnStoppedLeading: func() {}},
		})
		if err != nil {
			t.Fatal(err)
		}
		go elector.Run(ctx)
	}

	stalled := make(chan struct{})
	stopStall := make(chan struct{}, 1)
	left := make(chan struct{})
	var writes atomic.Int32
	startElector(firstPod, "first", func(leaderCtx context.Context) {
		defer close(left)
		w.run(leaderCtx, func(workCtx context.Context) {
			w.progress("count stock")
			close(stalled)
			<-stopStall // Model an operation that cannot be interrupted.
			if workCtx.Err() == nil {
				writes.Add(1)
			}
		})
	})
	defer close(stopStall)
	select {
	case <-stalled:
	case <-ctx.Done():
		t.Fatal("first replica did not start leading")
	}

	standbyStarted := make(chan struct{})
	startElector(ctx, "standby", func(context.Context) { close(standbyStarted) })
	if w.healthy(time.Now().Add(managerHeartbeatStallTimeout), managerHeartbeatStallTimeout) {
		t.Fatal("stalled leader still passes liveness")
	}
	select {
	case <-standbyStarted:
		t.Fatal("lease was released with stalled work still running")
	case <-time.After(1200 * time.Millisecond):
	}

	stopFirstPod() // Kubernetes stops the leader after liveness fails.
	select {
	case <-standbyStarted:
	case <-ctx.Done():
		t.Fatal("standby did not acquire the lease after leader termination")
	}
	// Simulate the old operation unwinding during shutdown.
	stopStall <- struct{}{}
	select {
	case <-left:
	case <-ctx.Done():
		t.Fatal("old callback did not exit")
	}
	if writes.Load() != 0 || w.healthy(time.Now(), managerHeartbeatStallTimeout) {
		t.Fatal("old leader resumed work or cleared its liveness failure")
	}
}
