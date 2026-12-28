package auditlog

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"net/http"
	"strings"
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
	scopeLabel   = "ccplant.io/audit-scope"
	kindLabel    = "ccplant.io/audit-kind"
	sessionLabel = "ccplant.io/audit-session"
)

type Event struct {
	Scope      string                    `json:"scope"`
	Owner      string                    `json:"owner,omitempty"`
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
	IP     string `json:"ip,omitempty"`
	Status int    `json:"status"`
}

type Store struct {
	kv        kvstore.Store
	namespace string
}

func NewStore(kv kvstore.Store, namespace string) *Store {
	return &Store{kv: kv, namespace: namespace}
}

func (s *Store) appendEvent(ctx context.Context, r *http.Request, g appendGrant) error {
	if ctx.Err() != nil || r == nil || g.request != r || g.store != s || g.verify == nil || !g.verify() || !g.event.valid() {
		return kvstore.ErrAccessDenied
	}
	event := g.event
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	key := keyPrefix + event.ID
	if event.SessionID != "" {
		key = keyPrefix + event.SessionID + "-" + event.ID
	}
	eventLabels := map[string]string{kindLabel: event.Kind, scopeLabel: event.Scope}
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

func (s *Store) get(ctx context.Context, g grant[apiDetail]) (Event, error) {
	if !g.valid(ctx, s) {
		return Event{}, kvstore.ErrAccessDenied
	}
	id := g.target.id
	if !ValidID(id) {
		return Event{}, kvstore.ErrNotFound
	}
	record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, keyPrefix+id)
	if err != nil {
		return Event{}, err
	}
	event, err := s.decode(record)
	if err != nil || event.ID != id || event.SessionID != "" {
		return Event{}, kvstore.ErrNotFound
	}
	return g.disclose(event), nil
}

func (s *Store) listPage(ctx context.Context, g grant[page]) ([]Event, string, error) {
	if !g.valid(ctx, s) || g.target.limit < 1 || g.target.limit > 50 {
		return nil, "", kvstore.ErrAccessDenied
	}
	cursor, limit := g.target.cursor, g.target.limit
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
		event, err := s.decode(record)
		if err != nil {
			continue
		}
		events = append(events, g.disclose(event))
	}
	return events, next, nil
}

func (s *Store) getExecutor(ctx context.Context, g grant[executorDetail]) (Event, error) {
	if !g.valid(ctx, s) {
		return Event{}, kvstore.ErrAccessDenied
	}
	sessionID, id := g.target.session, g.target.id
	if !ValidID(sessionID) || !ValidID(id) {
		return Event{}, kvstore.ErrNotFound
	}
	record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, keyPrefix+sessionID+"-"+id)
	if err != nil {
		return Event{}, err
	}
	event, err := s.decode(record)
	if err != nil || event.ID != id || event.SessionID != sessionID {
		return Event{}, kvstore.ErrNotFound
	}
	return g.disclose(event), nil
}

func (s *Store) listExecutor(ctx context.Context, g grant[sessionList]) ([]Event, error) {
	if !g.valid(ctx, s) || !ValidID(g.target.session) {
		return nil, kvstore.ErrAccessDenied
	}
	sessionID := g.target.session
	selector := labels.Set{kindLabel: "executor", sessionLabel: sessionID}.AsSelector().String()
	records, err := s.kv.List(ctx, kvstore.Query{Kind: kvstore.KindSecret, Namespace: s.namespace, KeyPrefix: keyPrefix + sessionID + "-", LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	result := make([]Event, 0, len(records))
	for _, record := range records {
		event, err := s.decode(record)
		if err != nil || event.SessionID != sessionID {
			continue
		}
		result = append(result, g.disclose(event))
	}
	return result, nil
}

func ValidID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func (s *Store) decode(record kvstore.Record) (Event, error) {
	var secret corev1.Secret
	if err := json.Unmarshal(record.Value, &secret); err != nil {
		return Event{}, err
	}
	var event Event
	err := json.Unmarshal(secret.Data["event.json"], &event)
	if err != nil {
		return Event{}, err
	}
	// Only a legacy record with an identifiable actor can be attributed.
	if record.Labels[scopeLabel] == "" && secret.Labels[scopeLabel] == "" && event.Scope == "" && event.Owner == "" && event.ActorID != "" {
		event.Scope = "user"
		event.Owner = event.ActorID
	} else if event.Scope == "" || record.Labels[scopeLabel] != event.Scope || secret.Labels[scopeLabel] != event.Scope {
		return Event{}, kvstore.ErrNotFound
	}
	key := keyPrefix + event.ID
	if event.SessionID != "" {
		key = keyPrefix + event.SessionID + "-" + event.ID
	}
	if secret.Labels[kindLabel] != event.Kind || secret.Labels[sessionLabel] != event.SessionID || record.Kind != kvstore.KindSecret || record.Namespace != s.namespace || secret.Namespace != s.namespace || record.Key != key || secret.Name != key || record.Labels[kindLabel] != event.Kind || record.Labels[sessionLabel] != event.SessionID || !event.valid() {
		return Event{}, kvstore.ErrNotFound
	}
	return event, nil
}

func (e Event) valid() bool {
	if !ValidID(e.ID) || e.RecordedAt.IsZero() {
		return false
	}
	switch e.Scope {
	case authzscope.ScopeSystem:
		if !authzscope.Allows(authzscope.ResourceScope(e.Scope, e.ActorID, e.Owner), authzscope.SystemScope()) || e.Kind != "api" {
			return false
		}
	case "user":
		if strings.TrimSpace(e.Owner) == "" || e.Owner != e.ActorID {
			return false
		}
	case "team":
		if strings.TrimSpace(e.Owner) == "" {
			return false
		}
	default:
		return false
	}
	switch e.Kind {
	case "api":
		return e.API != nil && e.Executor == nil && e.SessionID == ""
	case "executor":
		return e.API == nil && e.Executor != nil && e.Executor.ID == e.ID && ValidID(e.SessionID)
	}
	return false
}
