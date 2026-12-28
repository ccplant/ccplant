package kvstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// A dedicated Task row remains retired even when historical metadata is
// incomplete. This private marker only adds restrictions on SQL operations.
type applicationConfigMapKey struct{}

func applicationContext(ctx context.Context, k Kind) context.Context {
	if k != KindConfigMap {
		return ctx
	}
	return context.WithValue(ctx, applicationConfigMapKey{}, true)
}
func protectedTaskTable(ctx context.Context, table string) bool {
	return table == "agentapi_tasks" && ctx.Value(applicationConfigMapKey{}) == true
}

var errRetiredTask = fmt.Errorf("retired task: %w", ErrAccessDenied)

// Task management was removed in #64. No owner (including an administrator)
// or service can obtain a Task grant. Preserve the raw storage constructors
// for offline migration and key rotation, never inject those into a worker.
func retiredTask(kind Kind, key string, labels map[string]string) bool {
	if kind != KindConfigMap {
		return false
	}
	typ := labels["agentapi.proxy/type"]
	return strings.HasPrefix(key, "agentapi-task-") || typ == "task" || typ == "task-group"
}

func taskRecord(r Record) bool {
	if r.Kind != KindConfigMap {
		return false
	}
	if retiredTask(r.Kind, r.Key, r.Labels) {
		return true
	}
	// Kubernetes writes use the embedded metadata, not the routing fields.
	var obj struct {
		Metadata struct {
			Name         string
			GenerateName string
			Labels       map[string]string
		}
	}
	if json.Unmarshal(r.Value, &obj) != nil {
		return false
	}
	return retiredTask(r.Kind, obj.Metadata.Name, obj.Metadata.Labels) || retiredTask(r.Kind, obj.Metadata.GenerateName, nil)
}

type applicationStore struct{ backend Store }
type atomicApplicationStore struct {
	*applicationStore
	atomic AtomicMutator
}

// ForApplication guards each physical backend before encryption, replication
// and the Kubernetes facade. In particular, denial must not look like a
// missing primary row to the reconciliation worker (which would delete it).
func ForApplication(backend Store) Store {
	s := &applicationStore{backend: backend}
	if atomic, ok := backend.(AtomicMutator); ok {
		return &atomicApplicationStore{s, atomic}
	}
	return s
}

// Data sent to Kubernetes must address the key checked against storage.
func (s *applicationStore) validDocument(r Record) bool {
	if taskRecord(r) {
		return false
	}
	if _, native := s.backend.(*KubernetesStore); native && r.Kind == KindConfigMap {
		var obj struct{ Metadata struct{ Name string } }
		if json.Unmarshal(r.Value, &obj) != nil || obj.Metadata.Name != r.Key {
			return false
		}
	}
	return true
}

func (s *applicationStore) Close() error { return s.backend.Close() }

func (s *applicationStore) expectEncryptedValues() {
	if mode, ok := s.backend.(interface{ expectEncryptedValues() }); ok {
		mode.expectEncryptedValues()
	}
}

func (s *applicationStore) Get(ctx context.Context, k Kind, ns, key string) (Record, error) {
	if retiredTask(k, key, nil) {
		return Record{}, errRetiredTask
	}
	r, err := s.backend.Get(applicationContext(ctx, k), k, ns, key)
	if err == nil && taskRecord(r) {
		return Record{}, errRetiredTask
	}
	return r, err
}

func (s *applicationStore) List(ctx context.Context, q Query) ([]Record, error) {
	if retiredTask(q.Kind, q.KeyPrefix, nil) {
		return nil, errRetiredTask
	}
	rows, err := s.backend.List(ctx, q)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, taskRecord), nil
}

func (s *applicationStore) ListAuditPage(ctx context.Context, ns, cursor string, limit int) ([]Record, string, error) {
	pager, ok := s.backend.(AuditPager)
	if !ok {
		return nil, "", ErrAccessDenied
	}
	rows, next, err := pager.ListAuditPage(ctx, ns, cursor, limit)
	if err != nil {
		return nil, "", err
	}
	return slices.DeleteFunc(rows, taskRecord), next, nil
}

// Check both proposed and persisted metadata. Bind the check to the same
// backend CAS version, so stripping a label cannot authorize replacement.
func (s *applicationStore) checkMutation(ctx context.Context, op MutationType, r Record) error {
	if r.Kind != KindConfigMap {
		return nil
	}
	if op != MutationDelete && !s.validDocument(r) {
		return errRetiredTask
	}
	if op == MutationCreate {
		return nil
	}
	current, err := s.Get(ctx, r.Kind, r.Namespace, r.Key)
	if err != nil {
		return err
	}
	if current.Version != r.Version {
		return ErrConflict
	}
	return nil
}

func (s *applicationStore) Create(ctx context.Context, r Record) (Record, error) {
	if err := s.checkMutation(ctx, MutationCreate, r); err != nil {
		return Record{}, err
	}
	return s.backend.Create(ctx, r)
}

func (s *applicationStore) Update(ctx context.Context, r Record) (Record, error) {
	if err := s.checkMutation(ctx, MutationUpdate, r); err != nil {
		return Record{}, err
	}
	return s.backend.Update(applicationContext(ctx, r.Kind), r)
}

func (s *applicationStore) Delete(ctx context.Context, k Kind, ns, key string, v int64) error {
	if err := s.checkMutation(ctx, MutationDelete, Record{Kind: k, Namespace: ns, Key: key, Version: v}); err != nil {
		return err
	}
	return s.backend.Delete(applicationContext(ctx, k), k, ns, key, v)
}

func (s *atomicApplicationStore) ApplyAtomically(ctx context.Context, ms []Mutation) ([]Record, error) {
	for _, m := range ms {
		if err := s.checkMutation(ctx, m.Type, m.Record); err != nil {
			return nil, err
		}
	}
	return s.atomic.ApplyAtomically(applicationContext(ctx, KindConfigMap), ms)
}
