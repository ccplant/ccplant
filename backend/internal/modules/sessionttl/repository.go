package sessionttl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	deletionLabel   = "agentapi.proxy/session-ttl-deletion"
	deletionLabelV1 = "true"
	deletionLabelV2 = "v2"
	keyPrefix       = "agentapi-session-ttl-deletion-"
)

// Deletion is a durable request to delete one session at DeleteAt.
type Deletion struct {
	SessionID string        `json:"session_id"`
	DeleteAt  time.Time     `json:"delete_at"`
	TTL       time.Duration `json:"ttl,omitempty"`
	Phase     string        `json:"phase,omitempty"`
	Version   int64         `json:"-"`
}

const PhaseScheduled = "scheduled"

// Repository persists and consumes session TTL deletion requests.
type Repository interface {
	Schedule(context.Context, string, time.Time, time.Duration) error
	Reschedule(context.Context, Deletion, time.Time, string) error
	ListDue(context.Context, time.Time) ([]Deletion, error)
	Current(context.Context, Deletion, time.Time) bool
	Delete(context.Context, Deletion) error
}

type KVRepository struct {
	store     kvstore.Store
	namespace string
}

func NewKVRepository(store kvstore.Store, namespace string) *KVRepository {
	return &KVRepository{store: store, namespace: namespace}
}

func (r *KVRepository) Schedule(ctx context.Context, sessionID string, checkAt time.Time, ttl time.Duration) error {
	if sessionID == "" || checkAt.IsZero() || ttl <= 0 {
		return errors.New("session id, check time, and positive TTL are required")
	}
	record, err := r.deletionRecord(Deletion{SessionID: sessionID, DeleteAt: checkAt.UTC(), TTL: ttl})
	if err != nil {
		return err
	}
	if _, err := r.store.Create(ctx, record); err == nil {
		return nil
	} else if !errors.Is(err, kvstore.ErrConflict) {
		return fmt.Errorf("create session TTL deletion: %w", err)
	}
	existing, err := r.store.Get(ctx, record.Kind, record.Namespace, record.Key)
	if err != nil {
		return fmt.Errorf("load session TTL deletion for update: %w", err)
	}
	record.Version = existing.Version
	if _, err := r.store.Update(ctx, record); err != nil {
		return fmt.Errorf("update session TTL deletion: %w", err)
	}
	return nil
}

func (r *KVRepository) Reschedule(ctx context.Context, deletion Deletion, deleteAt time.Time, phase string) error {
	if deletion.SessionID == "" || deleteAt.IsZero() || deletion.TTL <= 0 {
		return errors.New("session id, deletion time, and positive TTL are required")
	}
	deletion.DeleteAt, deletion.Phase = deleteAt.UTC(), phase
	record, err := r.deletionRecord(deletion)
	if err != nil {
		return err
	}
	record.Version = deletion.Version
	if _, err := r.store.Update(ctx, record); err != nil {
		return fmt.Errorf("reschedule session TTL deletion: %w", err)
	}
	return nil
}

func (r *KVRepository) deletionRecord(deletion Deletion) (kvstore.Record, error) {
	deletionValue, err := json.Marshal(deletion)
	if err != nil {
		return kvstore.Record{}, fmt.Errorf("encode session TTL deletion: %w", err)
	}
	key := keyPrefix + deletion.SessionID
	value, err := json.Marshal(corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: key, Namespace: r.namespace, Labels: map[string]string{deletionLabel: deletionLabelV2}},
		Data:       map[string]string{"deletion.json": string(deletionValue)},
	})
	if err != nil {
		return kvstore.Record{}, fmt.Errorf("encode session TTL deletion record: %w", err)
	}
	return kvstore.Record{
		Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: key,
		Labels: map[string]string{deletionLabel: deletionLabelV2}, Value: value,
	}, nil
}

func (r *KVRepository) ListDue(ctx context.Context, now time.Time) ([]Deletion, error) {
	var records []kvstore.Record
	for _, version := range []string{deletionLabelV1, deletionLabelV2} {
		listed, err := r.store.List(ctx, kvstore.Query{
			Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: deletionLabel + "=" + version,
		})
		if err != nil {
			return nil, fmt.Errorf("list session TTL deletions: %w", err)
		}
		records = append(records, listed...)
	}
	due := make([]Deletion, 0, len(records))
	for _, record := range records {
		var object corev1.ConfigMap
		if err := json.Unmarshal(record.Value, &object); err != nil {
			return nil, fmt.Errorf("decode session TTL deletion record %q: %w", record.Key, err)
		}
		var deletion Deletion
		if err := json.Unmarshal([]byte(object.Data["deletion.json"]), &deletion); err != nil {
			return nil, fmt.Errorf("decode session TTL deletion %q: %w", record.Key, err)
		}
		deletion.Version = record.Version
		if !deletion.DeleteAt.After(now) {
			due = append(due, deletion)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if due[i].DeleteAt.Equal(due[j].DeleteAt) {
			return due[i].SessionID < due[j].SessionID
		}
		return due[i].DeleteAt.Before(due[j].DeleteAt)
	})
	return due, nil
}

func (r *KVRepository) Delete(ctx context.Context, deletion Deletion) error {
	if err := r.store.Delete(ctx, kvstore.KindConfigMap, r.namespace, keyPrefix+deletion.SessionID, deletion.Version); err != nil {
		return fmt.Errorf("delete session TTL deletion: %w", err)
	}
	return nil
}

// Current verifies the exact persisted reservation immediately before deletion.
func (r *KVRepository) Current(ctx context.Context, d Deletion, now time.Time) bool {
	if d.SessionID == "" || d.Version <= 0 || d.DeleteAt.IsZero() || d.DeleteAt.After(now) {
		return false
	}
	rec, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, keyPrefix+d.SessionID)
	if err != nil || rec.Version != d.Version {
		return false
	}
	var obj corev1.ConfigMap
	var saved Deletion
	return json.Unmarshal(rec.Value, &obj) == nil && json.Unmarshal([]byte(obj.Data["deletion.json"]), &saved) == nil && saved.SessionID == d.SessionID && saved.DeleteAt.Equal(d.DeleteAt) && saved.Phase == d.Phase && saved.TTL == d.TTL
}
