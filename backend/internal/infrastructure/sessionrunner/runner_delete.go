package sessionrunner

import (
	"context"
	"errors"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
)

func (s *Store) deleteVersion(ctx context.Context, r kvstore.Record) error {
	err := s.kv.Delete(ctx, r.Kind, r.Namespace, r.Key, r.Version)
	if errors.Is(err, kvstore.ErrConflict) || errors.Is(err, kvstore.ErrNotFound) {
		return core.ErrConflict
	}
	return err
}

func (s *Store) DeleteRunnerIfCurrent(ctx context.Context, want *core.Runner) error {
	var current core.Runner
	record, err := s.get(ctx, runnerName(want.ID), &current)
	if err != nil {
		return err
	}
	if core.IdentityOf(want) != core.IdentityOf(&current) || current.Status != want.Status {
		return core.ErrConflict
	}
	return s.deleteVersion(ctx, record)
}

func (s *Store) DeleteRunnerAllocationIfCurrent(ctx context.Context, want *core.Allocation) error {
	var a core.Allocation
	record, err := s.get(ctx, allocationName(want.SessionID), &a)
	if err != nil {
		return err
	}
	if a.AllocationID != want.AllocationID || a.RunnerRegistration != want.RunnerRegistration || a.SessionID != want.SessionID || a.ManagerID != want.ManagerID || a.RunnerID != want.RunnerID || a.Pool != want.Pool || a.Generation != want.Generation || a.LeaseID != want.LeaseID || a.Status != want.Status || !a.CreatedAt.Equal(want.CreatedAt) {
		return core.ErrConflict
	}
	settings, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, allocationSettingsName(settingsRef(&a)))
	found := err == nil
	if err != nil && !errors.Is(err, kvstore.ErrNotFound) {
		return err
	}
	if err := s.deleteVersion(ctx, record); err != nil {
		return err
	}
	s.metaRepairAttempted.Delete(a.SessionID)
	if found {
		return s.deleteVersion(ctx, settings)
	}
	return nil
}

// RunnerConfigurationVersion reads only the version, not the session input.
func (s *Store) RunnerConfigurationVersion(ctx context.Context, id string) (int64, bool, error) {
	r, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, configurationName(id))
	if errors.Is(err, kvstore.ErrNotFound) {
		return 0, false, nil
	}
	return r.Version, err == nil, err
}

func (s *Store) DeleteRunnerConfiguration(ctx context.Context, id string, version int64) error {
	return s.deleteVersion(ctx, kvstore.Record{Kind: kvstore.KindSecret, Namespace: s.namespace, Key: configurationName(id), Version: version})
}
