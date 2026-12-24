package kvstore

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func testAsyncStore(t *testing.T, primary, secondary Store, capacity int) *ReplicatedStore {
	t.Helper()
	limits := defaultReplicationLimits
	limits.capacity = capacity
	limits.workers = 1
	limits.attemptTimeout = time.Second
	limits.drainTimeout = 2 * time.Second
	limits.retryMin = 50 * time.Millisecond
	limits.retryMax = 400 * time.Millisecond
	store := &ReplicatedStore{primary: primary, secondary: secondary, worker: newReplicationWorker(primary, secondary, nil, limits)}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

type blockedReplicationStore struct {
	*memoryStore
	started chan struct{}
	recover chan struct{}
}

func (s *blockedReplicationStore) Create(ctx context.Context, r Record) (Record, error) {
	if strings.HasPrefix(r.Key, recordLockPrefix) {
		select {
		case s.started <- struct{}{}:
		default:
		}
		select {
		case <-s.recover:
		case <-ctx.Done():
			return Record{}, ctx.Err()
		}
	}
	return s.memoryStore.Create(ctx, r)
}

func TestBestEffortReturnsDuringOutageAndDrainsLatestState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		primary := newMemoryStore()
		secondary := &blockedReplicationStore{newMemoryStore(), make(chan struct{}, 1), make(chan struct{})}
		store := testAsyncStore(t, primary, secondary, 2)
		record := Record{Kind: KindConfigMap, Namespace: "ns", Key: "latest"}
		deleted := Record{Kind: KindConfigMap, Namespace: "ns", Key: "deleted"}
		if _, err := secondary.memoryStore.Create(t.Context(), deleted); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		created, err := store.Create(ctx, record)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		<-secondary.started
		start := time.Now()
		for _, value := range []string{"intermediate", "latest"} {
			created.Value = []byte(value)
			created, err = store.Update(t.Context(), created)
			if err != nil {
				t.Fatal(err)
			}
		}
		stale, err := store.Create(t.Context(), deleted)
		if err != nil {
			t.Fatal(err)
		}
		stale.Value = []byte("before delete")
		stale, err = store.Update(t.Context(), stale)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Delete(t.Context(), stale.Kind, stale.Namespace, stale.Key, stale.Version); err != nil {
			t.Fatal(err)
		}
		overflow := Record{Kind: KindConfigMap, Namespace: "ns", Key: "overflow"}
		if _, err := store.Create(t.Context(), overflow); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("writes advanced fake time by %s during outage", elapsed)
		}

		time.Sleep(time.Second)
		synctest.Wait()
		close(secondary.recover)
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := secondary.Get(t.Context(), record.Kind, record.Namespace, record.Key)
		if err != nil || string(got.Value) != "latest" {
			t.Fatalf("secondary latest = %q, %v", got.Value, err)
		}
		for _, missing := range []Record{deleted, overflow} {
			if _, err := secondary.Get(t.Context(), missing.Kind, missing.Namespace, missing.Key); !errors.Is(err, ErrNotFound) {
				t.Fatalf("secondary %s unexpectedly exists: %v", missing.Key, err)
			}
		}
	})
}

func TestBestEffortDrainDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secondary := &blockedReplicationStore{newMemoryStore(), make(chan struct{}, 1), make(chan struct{})}
		store := testAsyncStore(t, newMemoryStore(), secondary, 1)
		if _, err := store.Create(t.Context(), Record{Kind: KindSecret, Namespace: "ns", Key: "pending"}); err != nil {
			t.Fatal(err)
		}
		<-secondary.started
		start := time.Now()
		if err := store.Close(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Close error = %v", err)
		}
		if elapsed := time.Since(start); elapsed != store.worker.limits.drainTimeout {
			t.Fatalf("Close took %s", elapsed)
		}
		<-store.worker.done
	})
}

type pausedMirrorUpdate struct {
	*memoryStore
	pause           atomic.Bool
	started, resume chan struct{}
}

func (s *pausedMirrorUpdate) Update(ctx context.Context, record Record) (Record, error) {
	if s.pause.CompareAndSwap(true, false) {
		close(s.started)
		select {
		case <-s.resume:
		case <-ctx.Done():
			return Record{}, ctx.Err()
		}
	}
	return s.memoryStore.Update(ctx, record)
}

func TestBestEffortConcurrentInstancesAndMigrationLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		primary := newMemoryStore()
		secondary := &pausedMirrorUpdate{memoryStore: newMemoryStore(), started: make(chan struct{}), resume: make(chan struct{})}
		a := testAsyncStore(t, primary, secondary, 2)
		b := testAsyncStore(t, primary, secondary, 2)
		record := Record{Kind: KindSecret, Namespace: "ns", Key: "shared", Value: []byte("initial")}
		current, err := a.Create(ctx, record)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		secondary.pause.Store(true)
		current.Value = []byte("first update")
		current, err = a.Update(ctx, current)
		if err != nil {
			t.Fatal(err)
		}
		<-secondary.started

		// Migration picked the key earlier and now contends on the same lock.
		migrated := make(chan error, 1)
		go func() {
			migrated <- WithRecordLock(ctx, secondary, record, func(ctx context.Context) error {
				_, err := primary.Get(ctx, record.Kind, record.Namespace, record.Key)
				if errors.Is(err, ErrNotFound) {
					return nil
				}
				return errors.New("migration read the record before deletion")
			})
		}()
		current.Value = []byte("another instance")
		current, err = b.Update(ctx, current)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Delete(ctx, current.Kind, current.Namespace, current.Key, current.Version); err != nil {
			t.Fatal(err)
		}
		close(secondary.resume)
		if err := <-migrated; err != nil {
			t.Fatal(err)
		}
		for _, store := range []*ReplicatedStore{a, b} {
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := secondary.Get(ctx, record.Kind, record.Namespace, record.Key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("secondary retained deleted record: %v", err)
		}
	})
}

func TestBestEffortRetriesSecondaryInitialization(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		primary, secondary := newMemoryStore(), newMemoryStore()
		var opens atomic.Int32
		store := NewBestEffortStoreWithSecondaryOpener(primary, func(context.Context) (Store, error) {
			if opens.Add(1) == 1 {
				return nil, errors.New("secondary unavailable")
			}
			return secondary, nil
		})
		defer func() { _ = store.Close() }()
		record := Record{Kind: KindSecret, Namespace: "ns", Key: "queued", Value: []byte("value")}
		if _, err := store.Create(t.Context(), record); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := secondary.Get(t.Context(), record.Kind, record.Namespace, record.Key); err != nil || opens.Load() != 2 {
			t.Fatalf("secondary Get = %v, open attempts = %d", err, opens.Load())
		}
	})
}
