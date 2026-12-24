package auditlog

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	keyPrefix    = kvstore.AuditKeyPrefix
	kindLabel    = "ccplant.io/audit-kind"
	sessionLabel = "ccplant.io/audit-session"
)

type Event struct {
	ID         string                    `json:"id"`
	Kind       string                    `json:"kind"`
	RecordedAt time.Time                 `json:"recorded_at"`
	ActorID    string                    `json:"actor_id,omitempty"`
	API        *APIRequest               `json:"api,omitempty"`
	SessionID  string                    `json:"session_id,omitempty"`
	Executor   *executorproxy.AuditEvent `json:"executor,omitempty"`
}

type APIRequest struct {
	Method string `json:"method"`
	Route  string `json:"route"`
	IP     string `json:"ip"`
	Status int    `json:"status"`
}

type Store struct {
	kv        kvstore.Store
	namespace string
}

func NewStore(kv kvstore.Store, namespace string) *Store {
	return &Store{kv: kv, namespace: namespace}
}

func (s *Store) Append(ctx context.Context, event Event) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	key := keyPrefix + event.ID
	if event.SessionID != "" {
		key = keyPrefix + event.SessionID + "-" + event.ID
	}
	eventLabels := map[string]string{kindLabel: event.Kind}
	if event.SessionID != "" {
		eventLabels[sessionLabel] = event.SessionID
	}
	data, err := json.Marshal(corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: key, Namespace: s.namespace, Labels: eventLabels},
		Data:       map[string][]byte{"event.json": payload},
	})
	if err != nil {
		return err
	}
	_, err = s.kv.Create(ctx, kvstore.Record{
		Kind: kvstore.KindSecret, Namespace: s.namespace, Key: key, Labels: eventLabels, Value: data,
	})
	return err
}

func (s *Store) Get(ctx context.Context, id string) (Event, error) {
	if !ValidID(id) {
		return Event{}, kvstore.ErrNotFound
	}
	record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, keyPrefix+id)
	if err != nil {
		return Event{}, err
	}
	return decode(record)
}

func (s *Store) ListPage(ctx context.Context, cursor string, limit int) ([]Event, string, error) {
	pager, ok := s.kv.(kvstore.AuditPager)
	if !ok {
		return nil, "", errors.New("KV store does not support audit pagination")
	}
	records, next, err := pager.ListAuditPage(ctx, s.namespace, cursor, limit)
	if err != nil {
		return nil, "", err
	}
	events := make([]Event, 0, len(records))
	for _, record := range records {
		event, err := decode(record)
		if err != nil {
			return nil, "", err
		}
		if event.Executor != nil {
			event.Executor.Args = nil
		}
		events = append(events, event)
	}
	return events, next, nil
}

func (s *Store) GetExecutor(ctx context.Context, sessionID, id string) (Event, error) {
	if !ValidID(sessionID) || !ValidID(id) {
		return Event{}, kvstore.ErrNotFound
	}
	record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, keyPrefix+sessionID+"-"+id)
	if err != nil {
		return Event{}, err
	}
	return decode(record)
}

func (s *Store) ListExecutor(ctx context.Context, sessionID string) ([]Event, error) {
	selector := labels.Set{kindLabel: "executor", sessionLabel: sessionID}.AsSelector().String()
	records, err := s.kv.List(ctx, kvstore.Query{Kind: kvstore.KindSecret, Namespace: s.namespace, KeyPrefix: keyPrefix + sessionID + "-", LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	result := make([]Event, 0, len(records))
	for _, record := range records {
		event, err := decode(record)
		if err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	return result, nil
}

func ValidID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func decode(record kvstore.Record) (Event, error) {
	var secret corev1.Secret
	if err := json.Unmarshal(record.Value, &secret); err != nil {
		return Event{}, err
	}
	var event Event
	err := json.Unmarshal(secret.Data["event.json"], &event)
	return event, err
}
