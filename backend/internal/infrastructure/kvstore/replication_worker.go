package kvstore

import (
	"bytes"
	"context"
	"errors"
	"log"
	"maps"
	"sync"
	"sync/atomic"
	"time"
)

type replicationLimits struct {
	capacity, workers            int
	attemptTimeout, drainTimeout time.Duration
	retryMin, retryMax           time.Duration
}

var defaultReplicationLimits = replicationLimits{
	capacity: 1024, workers: 4,
	attemptTimeout: 20 * time.Second, drainTimeout: 10 * time.Second,
	retryMin: 250 * time.Millisecond, retryMax: 30 * time.Second,
}

type replicationKey struct {
	kind           Kind
	namespace, key string
}

type replicationJob struct {
	queuedAt, readyAt time.Time
	backoff           time.Duration
	active, dirty     bool
}

type replicationWorker struct {
	primary, secondary Store
	openSecondary      func(context.Context) (Store, error)
	openGate           chan struct{}
	limits             replicationLimits
	ctx                context.Context
	cancel             context.CancelFunc
	done               chan struct{}

	mu            sync.Mutex
	jobs          map[replicationKey]*replicationJob
	wake          chan struct{}
	closing       bool
	unloggedDrops atomic.Uint64
}

func newReplicationWorker(primary, secondary Store, open func(context.Context) (Store, error), limits replicationLimits) *replicationWorker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &replicationWorker{
		primary: primary, secondary: secondary, openSecondary: open, openGate: make(chan struct{}, 1), limits: limits,
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
		jobs: make(map[replicationKey]*replicationJob), wake: make(chan struct{}),
	}
	var wg sync.WaitGroup
	for range limits.workers {
		wg.Go(w.run)
	}
	go func() {
		wg.Wait()
		close(w.done)
	}()
	return w
}

func (w *replicationWorker) enqueue(record Record) {
	if taskRecord(record) {
		return
	}
	key := replicationKey{record.Kind, record.Namespace, record.Key}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch job := w.jobs[key]; {
	case w.closing:
		replicationDropped.WithLabelValues("closed").Inc()
	case job != nil:
		// Updates during an attempt require another read even if that attempt
		// succeeds. Updates during backoff can share the next attempt.
		job.dirty = job.active
	case len(w.jobs) >= w.limits.capacity:
		replicationDropped.WithLabelValues("full").Inc()
		w.unloggedDrops.Add(1)
	default:
		now := time.Now()
		w.jobs[key] = &replicationJob{queuedAt: now, readyAt: now}
		replicationDepth.Inc()
		w.signal()
	}
}

func (w *replicationWorker) signal() {
	close(w.wake)
	w.wake = make(chan struct{})
}

func (w *replicationWorker) run() {
	for {
		w.logDrops()
		w.mu.Lock()
		if w.ctx.Err() != nil || (w.closing && len(w.jobs) == 0) {
			w.mu.Unlock()
			return
		}
		var key replicationKey
		var next *replicationJob
		for candidate, job := range w.jobs {
			if !job.active && (next == nil || job.readyAt.Before(next.readyAt)) {
				key, next = candidate, job
			}
		}
		wake := w.wake
		var timer *time.Timer
		var ready <-chan time.Time
		if next != nil {
			delay := time.Until(next.readyAt)
			if delay <= 0 {
				next.active = true
				next.dirty = false
				w.mu.Unlock()
				w.finish(key, next, w.reconcile(key))
				continue
			}
			timer = time.NewTimer(delay)
			ready = timer.C
		}
		w.mu.Unlock()
		select {
		case <-w.ctx.Done():
		case <-wake:
		case <-ready:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (w *replicationWorker) finish(key replicationKey, job *replicationJob, err error) {
	if err != nil {
		replicationFailures.Inc()
		log.Print("[KV_REPLICATION] secondary reconciliation failed")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// The drain deadline may have discarded this job while it was in flight.
	if w.ctx.Err() != nil {
		return
	}
	now := time.Now()
	switch {
	case errors.Is(err, errRetiredTask):
		// A retired resource cannot become eligible through retries.
		replicationDropped.WithLabelValues("retired_task").Inc()
		replicationDepth.Dec()
		delete(w.jobs, key)
	case err != nil:
		job.backoff = min(max(w.limits.retryMin, 2*job.backoff), w.limits.retryMax)
		job.readyAt = now.Add(job.backoff)
	case job.dirty:
		job.backoff = 0
		job.readyAt = now
	default:
		replicationLag.Observe(now.Sub(job.queuedAt).Seconds())
		replicationDepth.Dec()
		delete(w.jobs, key)
	}
	job.active = false
	w.signal()
}

func (w *replicationWorker) logDrops() {
	if dropped := w.unloggedDrops.Swap(0); dropped != 0 {
		log.Printf("[KV_REPLICATION] replication queue full dropped=%d", dropped)
	}
}

func (w *replicationWorker) drain() error {
	w.mu.Lock()
	w.closing = true
	w.signal()
	w.mu.Unlock()

	timer := time.NewTimer(w.limits.drainTimeout)
	defer timer.Stop()
	select {
	case <-w.done:
		w.cancel()
		return nil
	case <-timer.C:
		w.mu.Lock()
		w.cancel()
		dropped := len(w.jobs)
		clear(w.jobs)
		replicationDepth.Sub(float64(dropped))
		replicationDropped.WithLabelValues("shutdown").Add(float64(dropped))
		w.mu.Unlock()
		w.logDrops()
		if dropped == 0 {
			return nil
		}
		log.Printf("[KV_REPLICATION] shutdown deadline reached pending=%d", dropped)
		return context.DeadlineExceeded
	}
}

func (w *replicationWorker) reconcile(key replicationKey) error {
	if retiredTask(key.kind, key.key, nil) {
		return errRetiredTask
	}
	ctx, cancel := context.WithTimeout(w.ctx, w.limits.attemptTimeout)
	defer cancel()
	secondary, err := w.destination(ctx)
	if err != nil {
		return err
	}
	target := Record{Kind: key.kind, Namespace: key.namespace, Key: key.key}
	return withRecordLock(ctx, w.ctx, secondary, target, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := w.primary.Get(ctx, key.kind, key.namespace, key.key)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if taskRecord(current) {
			return errRetiredTask
		}
		missing := errors.Is(err, ErrNotFound)
		// A native read can complete after its deadline.
		if err := ctx.Err(); err != nil {
			return err
		}
		existing, err := secondary.Get(ctx, key.kind, key.namespace, key.key)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if taskRecord(existing) {
			return errRetiredTask
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		switch {
		case missing && errors.Is(err, ErrNotFound):
			return nil
		case missing:
			err := secondary.Delete(ctx, key.kind, key.namespace, key.key, existing.Version)
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			return err
		case errors.Is(err, ErrNotFound):
			current.Version = 0
			_, err := secondary.Create(ctx, current)
			return err
		case bytes.Equal(current.Value, existing.Value) && maps.Equal(current.Labels, existing.Labels) && current.OwnerScope == existing.OwnerScope:
			return nil
		default:
			current.Version = existing.Version
			_, err := secondary.Update(ctx, current)
			return err
		}
	})
}

func (w *replicationWorker) destination(ctx context.Context) (Store, error) {
	if w.openSecondary == nil {
		return w.secondary, nil
	}
	select {
	case w.openGate <- struct{}{}:
		defer func() { <-w.openGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if w.secondary == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		store, err := w.openSecondary(ctx)
		if err != nil {
			return nil, err
		}
		w.secondary = store
	}
	return w.secondary, nil
}
