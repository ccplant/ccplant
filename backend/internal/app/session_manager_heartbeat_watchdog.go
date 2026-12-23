package app

import (
	"context"
	"log"
	"sync"
	"time"
)

const managerHeartbeatStallTimeout = 75 * time.Second

type managerHeartbeatWatchdog struct {
	// Client-go runs OnStartedLeading asynchronously. A previous callback can
	// still be unwinding when this process wins another election.
	leaderWork sync.Mutex

	mu           sync.Mutex
	leaderCtx    context.Context
	cancelWork   context.CancelFunc
	stage        string
	lastProgress time.Time
	stalled      bool
}

func (w *managerHeartbeatWatchdog) run(leaderCtx context.Context, work func(context.Context)) {
	w.leaderWork.Lock()
	defer w.leaderWork.Unlock()

	w.mu.Lock()
	if w.stalled || leaderCtx.Err() != nil {
		w.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(leaderCtx)
	w.leaderCtx = leaderCtx
	w.cancelWork = cancel
	w.stage = "starting"
	w.lastProgress = time.Now()
	w.mu.Unlock()
	defer func() {
		cancel()
		w.mu.Lock()
		w.leaderCtx = nil
		w.cancelWork = nil
		w.mu.Unlock()
	}()
	work(ctx)
}

// Wait for the previous callback before another election can acquire a lease
// for this process. A callback that has not started yet sees its canceled context.
func (w *managerHeartbeatWatchdog) waitForWork() {
	w.leaderWork.Lock()
	w.leaderWork.Unlock() //nolint:staticcheck // Wait for the callback to release the lock.
}

func (w *managerHeartbeatWatchdog) progress(stage string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.leaderCtx != nil && w.leaderCtx.Err() == nil && !w.stalled {
		w.stage = stage
		w.lastProgress = time.Now()
	}
}

func (w *managerHeartbeatWatchdog) healthy(now time.Time, timeout time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stalled {
		return false
	}
	if w.leaderCtx == nil || w.leaderCtx.Err() != nil {
		return true
	}
	stoppedFor := now.Sub(w.lastProgress)
	if stoppedFor < timeout {
		return true
	}

	// Keep renewing the lease while Kubernetes terminates this Pod. Returning
	// from the work callback or canceling its context does not release the lease.
	// A blocked operation may ignore cancellation and must die with the process.
	w.stalled = true
	w.cancelWork()
	log.Printf("[SESSION_MANAGER] Heartbeat stalled: stage=%s stalled_seconds=%.1f", w.stage, stoppedFor.Seconds())
	return false
}

func (w *managerHeartbeatWatchdog) lastProgressTimestamp() float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastProgress.IsZero() {
		return 0
	}
	return float64(w.lastProgress.Unix())
}
