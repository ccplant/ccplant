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
	deletionLabel = "agentapi.proxy/session-ttl-deletion"
	keyPrefix     = "agentapi-session-ttl-deletion-"
)

// Deletion is a durable request to delete one session at DeleteAt.
type Deletion struct {
	SessionID string    `json:"session_id"`
	DeleteAt  time.Time `json:"delete_at"`
	Version   int64     `json:"-"`
}

// Repository persists and consumes session TTL deletion requests.
type Repository interface {
	Schedule(context.Context, string, time.Time) error
	ListDue(context.Context, time.Time) ([]Deletion, error)
	Delete(context.Context, Deletion) error
}

type KVRepository struct {
	store     kvstore.Store
	namespace string
}

func NewKVRepository(store kvstore.Store, namespace string) *KVRepository {
	return &KVRepository{store: store, namespace: namespace}
}

func (r *KVRepository) Schedule(ctx context.Context, sessionID string, deleteAt time.Time) error {
	if sessionID == "" || deleteAt.IsZero() {
		return errors.New("session id and deletion time are required")
	}
	deletionValue, err := json.Marshal(Deletion{SessionID: sessionID, DeleteAt: deleteAt.UTC()})
	if err != nil {
		return fmt.Errorf("encode session TTL deletion: %w", err)
	}
	key := keyPrefix + sessionID
	value, err := json.Marshal(corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: key, Namespace: r.namespace, Labels: map[string]string{deletionLabel: "true"}},
		Data:       map[string]string{"deletion.json": string(deletionValue)},
	})
	if err != nil {
		return fmt.Errorf("encode session TTL deletion record: %w", err)
	}
	record := kvstore.Record{
		Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: key,
		Labels: map[string]string{deletionLabel: "true"}, Value: value,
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

func (r *KVRepository) ListDue(ctx context.Context, now time.Time) ([]Deletion, error) {
	records, err := r.store.List(ctx, kvstore.Query{
		Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: deletionLabel + "=true",
	})
	if err != nil {
		return nil, fmt.Errorf("list session TTL deletions: %w", err)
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
