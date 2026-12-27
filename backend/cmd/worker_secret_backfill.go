package cmd

import (
	"context"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
)

// The offline operator authenticates to the configured stores, not to the
// worker HTTP API. Limit those handles to this invocation's named Secrets.
// Migration's internal ConfigMap locks still use the original store.
type backfillKey struct{}
type backfillRequest struct {
	done  <-chan struct{}
	names map[string]struct{}
}
type secretRead struct{}
type secretCreate struct{}
type secretOverwrite struct{}
type backfillGrant[Op interface {
	secretRead | secretCreate | secretOverwrite
}] struct {
	_         Op
	request   *backfillRequest
	namespace string
}

func (g backfillGrant[Op]) permits(ctx context.Context, ns, key string) bool {
	if g.request == nil || ctx.Err() != nil || g.request != ctx.Value(backfillKey{}) || ns == "" || ns != g.namespace {
		return false
	}
	select {
	case <-g.request.done:
		return false
	default:
	}
	_, ok := g.request.names[key]
	return ok
}

type namedSecretStore struct {
	kvstore.Store
	read      backfillGrant[secretRead]
	create    backfillGrant[secretCreate]
	overwrite backfillGrant[secretOverwrite]
}

func bindNamedSecrets(ctx context.Context, source, destination kvstore.Store, names []string, o kvStoreBackfillSecretOptions) (context.Context, kvstore.Store, kvstore.Store) {
	request := &backfillRequest{done: ctx.Done(), names: make(map[string]struct{}, len(names))}
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			request.names[name] = struct{}{}
		}
	}
	ns := o.destinationNamespace
	if ns == "" {
		ns = o.namespace
	}
	src := &namedSecretStore{Store: source, read: backfillGrant[secretRead]{request: request, namespace: o.namespace}}
	dst := &namedSecretStore{Store: destination, read: backfillGrant[secretRead]{request: request, namespace: ns}}
	if !o.dryRun {
		dst.create = backfillGrant[secretCreate]{request: request, namespace: ns}
		if o.overwrite {
			dst.overwrite = backfillGrant[secretOverwrite]{request: request, namespace: ns}
		}
	}
	return context.WithValue(ctx, backfillKey{}, request), src, dst
}

func (s *namedSecretStore) Get(ctx context.Context, kind kvstore.Kind, ns, key string) (kvstore.Record, error) {
	if kind != kvstore.KindSecret {
		return s.Store.Get(ctx, kind, ns, key)
	}
	if !s.read.permits(ctx, ns, key) {
		return kvstore.Record{}, kvstore.ErrAccessDenied
	}
	r, err := s.Store.Get(ctx, kind, ns, key)
	if err != nil {
		return kvstore.Record{}, err
	}
	if r.Kind != kind || r.Namespace != ns || r.Key != key || !s.read.permits(ctx, ns, key) {
		return kvstore.Record{}, kvstore.ErrAccessDenied
	}
	return r, nil
}

func (s *namedSecretStore) Create(ctx context.Context, r kvstore.Record) (kvstore.Record, error) {
	if r.Kind == kvstore.KindSecret && !s.create.permits(ctx, r.Namespace, r.Key) {
		return kvstore.Record{}, kvstore.ErrAccessDenied
	}
	return s.Store.Create(ctx, r)
}
func (s *namedSecretStore) Update(ctx context.Context, r kvstore.Record) (kvstore.Record, error) {
	if r.Kind == kvstore.KindSecret && !s.overwrite.permits(ctx, r.Namespace, r.Key) {
		return kvstore.Record{}, kvstore.ErrAccessDenied
	}
	return s.Store.Update(ctx, r)
}
func (s *namedSecretStore) Delete(ctx context.Context, kind kvstore.Kind, ns, key string, version int64) error {
	if kind == kvstore.KindSecret {
		return kvstore.ErrAccessDenied
	}
	return s.Store.Delete(ctx, kind, ns, key, version)
}
func (s *namedSecretStore) List(context.Context, kvstore.Query) ([]kvstore.Record, error) {
	return nil, kvstore.ErrAccessDenied
}
