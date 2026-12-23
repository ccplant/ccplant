package kvstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type ReplicationMode string

const (
	ReplicationModeBestEffort ReplicationMode = "best_effort"
	ReplicationModeRollback   ReplicationMode = "rollback"
)

// ReplicatedStore reads from primary and mirrors mutations to secondary.
type ReplicatedStore struct {
	primary   Store
	secondary Store
	worker    *replicationWorker
	closeOnce sync.Once
	closeErr  error
}

func NewReplicatedStore(primary, secondary Store, mode ReplicationMode) (*ReplicatedStore, error) {
	if primary == nil || secondary == nil {
		return nil, errors.New("primary and secondary stores are required")
	}
	if mode != ReplicationModeBestEffort && mode != ReplicationModeRollback {
		return nil, fmt.Errorf("unsupported replication mode %q", mode)
	}
	store := &ReplicatedStore{primary: primary, secondary: secondary}
	if mode == ReplicationModeBestEffort {
		store.worker = newReplicationWorker(primary, secondary, nil, defaultReplicationLimits)
	}
	return store, nil
}

// NewBestEffortStoreWithSecondaryOpener retries a failed startup connection
// from the worker. Requests can continue using the primary while it reconnects.
func NewBestEffortStoreWithSecondaryOpener(primary Store, open func(context.Context) (Store, error)) *ReplicatedStore {
	return &ReplicatedStore{primary: primary, worker: newReplicationWorker(primary, nil, open, defaultReplicationLimits)}
}

func (s *ReplicatedStore) Get(ctx context.Context, kind Kind, namespace, key string) (Record, error) {
	return s.primary.Get(ctx, kind, namespace, key)
}

func (s *ReplicatedStore) List(ctx context.Context, query Query) ([]Record, error) {
	return s.primary.List(ctx, query)
}

func (s *ReplicatedStore) Scan(ctx context.Context, query ScanQuery) ([]Record, error) {
	scanner, ok := s.primary.(Scanner)
	if !ok {
		return nil, errors.New("primary KV store does not support scanning")
	}
	return scanner.Scan(ctx, query)
}

func (s *ReplicatedStore) Create(ctx context.Context, record Record) (Record, error) {
	if s.worker != nil {
		result, err := s.primary.Create(ctx, record)
		if err == nil {
			s.worker.enqueue(record)
		}
		return result, err
	}
	var result Record
	err := WithRecordLock(ctx, s.secondary, record, func(ctx context.Context) error {
		var err error
		result, err = s.create(ctx, record)
		return err
	})
	return result, err
}

func (s *ReplicatedStore) create(ctx context.Context, record Record) (Record, error) {
	created, err := s.primary.Create(ctx, record)
	if err != nil {
		return Record{}, err
	}
	secondaryRecord := created
	secondaryRecord.Version = 0
	if _, secondaryErr := s.secondary.Create(ctx, secondaryRecord); secondaryErr != nil {
		return s.handleCreateFailure(ctx, created, secondaryErr)
	}
	return created, nil
}

func (s *ReplicatedStore) handleCreateFailure(ctx context.Context, created Record, secondaryErr error) (Record, error) {
	if rollbackErr := s.primary.Delete(ctx, created.Kind, created.Namespace, created.Key, created.Version); rollbackErr != nil {
		return Record{}, fmt.Errorf("%w: secondary create: %v; primary rollback: %v", ErrInDoubt, secondaryErr, rollbackErr)
	}
	return Record{}, fmt.Errorf("secondary create failed and primary was rolled back: %w", secondaryErr)
}

func (s *ReplicatedStore) Update(ctx context.Context, record Record) (Record, error) {
	if s.worker != nil {
		result, err := s.primary.Update(ctx, record)
		if err == nil {
			s.worker.enqueue(record)
		}
		return result, err
	}
	var result Record
	err := WithRecordLock(ctx, s.secondary, record, func(ctx context.Context) error {
		var err error
		result, err = s.update(ctx, record)
		return err
	})
	return result, err
}

func (s *ReplicatedStore) update(ctx context.Context, record Record) (Record, error) {
	previous, err := s.primary.Get(ctx, record.Kind, record.Namespace, record.Key)
	if err != nil {
		return Record{}, err
	}
	updated, err := s.primary.Update(ctx, record)
	if err != nil {
		return Record{}, err
	}
	secondaryRecord, secondaryErr := s.secondary.Get(ctx, record.Kind, record.Namespace, record.Key)
	switch {
	case secondaryErr == nil:
		secondaryRecord.Labels = updated.Labels
		secondaryRecord.Value = updated.Value
		_, secondaryErr = s.secondary.Update(ctx, secondaryRecord)
	case errors.Is(secondaryErr, ErrNotFound):
		secondaryRecord = updated
		secondaryRecord.Version = 0
		_, secondaryErr = s.secondary.Create(ctx, secondaryRecord)
	}
	if secondaryErr == nil {
		return updated, nil
	}
	previous.Version = updated.Version
	if _, rollbackErr := s.primary.Update(ctx, previous); rollbackErr != nil {
		return Record{}, fmt.Errorf("%w: secondary update: %v; primary rollback: %v", ErrInDoubt, secondaryErr, rollbackErr)
	}
	return Record{}, fmt.Errorf("secondary update failed and primary was rolled back: %w", secondaryErr)
}

func (s *ReplicatedStore) Delete(ctx context.Context, kind Kind, namespace, key string, version int64) error {
	target := Record{Kind: kind, Namespace: namespace, Key: key}
	if s.worker != nil {
		if err := s.primary.Delete(ctx, kind, namespace, key, version); err != nil {
			return err
		}
		s.worker.enqueue(target)
		return nil
	}
	return WithRecordLock(ctx, s.secondary, target, func(ctx context.Context) error {
		return s.delete(ctx, kind, namespace, key, version)
	})
}

func (s *ReplicatedStore) delete(ctx context.Context, kind Kind, namespace, key string, version int64) error {
	previous, err := s.primary.Get(ctx, kind, namespace, key)
	if err != nil {
		return err
	}
	secondaryRecord, secondaryErr := s.secondary.Get(ctx, kind, namespace, key)
	if errors.Is(secondaryErr, ErrNotFound) {
		secondaryErr = nil
		secondaryRecord = Record{}
	} else if secondaryErr != nil {
		return fmt.Errorf("secondary read before delete: %w", secondaryErr)
	}
	if err := s.primary.Delete(ctx, kind, namespace, key, version); err != nil {
		return err
	}
	if secondaryRecord.Key != "" {
		secondaryErr = s.secondary.Delete(ctx, kind, namespace, key, secondaryRecord.Version)
	}
	if secondaryErr == nil {
		return nil
	}
	previous.Version = 0
	if _, rollbackErr := s.primary.Create(ctx, previous); rollbackErr != nil {
		return fmt.Errorf("%w: secondary delete: %v; primary rollback: %v", ErrInDoubt, secondaryErr, rollbackErr)
	}
	return fmt.Errorf("secondary delete failed and primary was rolled back: %w", secondaryErr)
}

func (s *ReplicatedStore) Close() error {
	s.closeOnce.Do(func() {
		if s.worker != nil {
			if err := s.worker.drain(); err != nil {
				s.closeErr = err
				// A native driver call can outlive cancellation. Close the stores
				// only after the remaining worker exits.
				go func() {
					<-s.worker.done
					_ = s.closeStores()
				}()
				return
			}
		}
		s.closeErr = s.closeStores()
	})
	return s.closeErr
}

func (s *ReplicatedStore) closeStores() error {
	secondary := s.secondary
	if s.worker != nil {
		secondary = s.worker.secondary
	}
	if secondary == nil {
		return s.primary.Close()
	}
	return errors.Join(s.primary.Close(), secondary.Close())
}
