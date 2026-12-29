package sessionrunner

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
)

type countedPoolStore struct {
	kvstore.Store
	creates atomic.Int64
}

func (s *countedPoolStore) Create(ctx context.Context, r kvstore.Record) (kvstore.Record, error) {
	s.creates.Add(1)
	return s.Store.Create(ctx, r)
}

func TestPoolLockLocalWaitersDoNotPollStorage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &countedPoolStore{Store: newVersionedTestStore(t).kv}
		store := NewStore(db, "test")
		ctx := context.Background()
		done := make(chan error, 2)
		stop := errors.New("holder failed")
		noop := func(context.Context) error { return nil }
		err := store.WithPoolLock(ctx, "one", func(context.Context) error {
			wait, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() { done <- store.WithPoolLock(wait, "one", noop) }()
			go func() { done <- store.WithPoolLock(ctx, "one", noop) }()
			synctest.Wait()
			// Only the holder may be in the distributed lock protocol.
			require.Equal(t, int64(1), db.creates.Load())
			require.NoError(t, store.WithPoolLock(ctx, "two", noop))
			cancel()
			require.ErrorIs(t, <-done, context.Canceled)
			require.Equal(t, int64(2), db.creates.Load())
			return stop
		})
		require.ErrorIs(t, err, stop)
		require.NoError(t, <-done)
		// Every successful entrant still takes its own distributed lock.
		require.Equal(t, int64(3), db.creates.Load())
		require.Empty(t, store.poolWaiters)
	})
}
