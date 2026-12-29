package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	completionPrefix   = "agentapi-session-completion-"
	completionResource = "agentapi.proxy/session-completion"
	completionPending  = "agentapi.proxy/session-completion-pending"
	completionOwner    = "agentapi.proxy/owner-hash"
	completionData     = "completion.json"
)

// SessionCompletion binds one source session to one immutable return address.
// Outcome and Reason are status codes. The source conversation stays in its session.
type SessionCompletion struct {
	SourceID  string    `json:"source_session_id"`
	TargetID  string    `json:"target_session_id"`
	OwnerID   string    `json:"owner_id"`
	TokenID   string    `json:"token_id,omitempty"` // Public ID only, for delivery-time revocation checks.
	State     string    `json:"state"`
	Outcome   string    `json:"outcome,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Version   int64     `json:"-"`
}

func (c SessionCompletion) pending() bool {
	return c.State == "pending" || c.State == "ready" || c.State == "sending"
}

func (c SessionCompletion) valid() bool {
	return strings.TrimSpace(c.SourceID) != "" && strings.TrimSpace(c.TargetID) != "" &&
		c.SourceID != c.TargetID && strings.TrimSpace(c.OwnerID) != "" && strings.TrimSpace(c.State) != ""
}

func (c SessionCompletion) labels() map[string]string {
	return map[string]string{
		completionResource:     "true",
		completionPending:      strconv.FormatBool(c.pending()),
		"agentapi.proxy/scope": "user",
		completionOwner:        hashID(c.OwnerID),
	}
}

func completionKey(sourceID string) string {
	digest := sha256.Sum256([]byte(sourceID))
	return completionPrefix + fmt.Sprintf("%x", digest[:16])
}

// A background worker has no storage principal. Requests must match the
// canonical personal owner even when using an unencrypted store.
func (c SessionCompletion) allows(ctx context.Context) bool {
	p, restricted := authzscope.FromContext(ctx)
	return !restricted || authzscope.Allows(authzscope.UserScope(c.OwnerID), authzscope.UserScope(p.UserID))
}

type SessionCompletionRepository struct {
	store     kvstore.Store
	namespace string
}

func NewSessionCompletionRepository(store kvstore.Store, namespace string) *SessionCompletionRepository {
	return &SessionCompletionRepository{store: store, namespace: namespace}
}

func (r *SessionCompletionRepository) encode(c SessionCompletion) (kvstore.Record, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return kvstore.Record{}, err
	}
	secret := corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: completionKey(c.SourceID), Namespace: r.namespace, Labels: c.labels()},
		Data:       map[string][]byte{completionData: data},
	}
	raw, err := json.Marshal(secret)
	return kvstore.Record{Kind: kvstore.KindSecret, Namespace: r.namespace, Key: secret.Name, Labels: secret.Labels, Value: raw, Version: c.Version}, err
}

func (r *SessionCompletionRepository) decode(ctx context.Context, rec kvstore.Record) (SessionCompletion, error) {
	var secret corev1.Secret
	var c SessionCompletion
	if rec.Kind != kvstore.KindSecret || rec.Namespace != r.namespace || rec.Version <= 0 ||
		json.Unmarshal(rec.Value, &secret) != nil || secret.Name != rec.Key || secret.Namespace != r.namespace ||
		json.Unmarshal(secret.Data[completionData], &c) != nil || !c.valid() || !c.allows(ctx) ||
		rec.Key != completionKey(c.SourceID) || !rec.MatchesOwnerScope("") ||
		!maps.Equal(rec.Labels, secret.Labels) || !maps.Equal(rec.Labels, c.labels()) {
		return SessionCompletion{}, kvstore.ErrNotFound
	}
	c.Version = rec.Version
	return c, nil
}

func (r *SessionCompletionRepository) Create(ctx context.Context, c SessionCompletion) error {
	if !c.valid() || !c.allows(ctx) {
		return kvstore.ErrAccessDenied
	}
	c.Version = 0
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	rec, err := r.encode(c)
	if err != nil {
		return err
	}
	_, err = r.store.Create(ctx, rec)
	return err
}

func (r *SessionCompletionRepository) Get(ctx context.Context, sourceID string) (SessionCompletion, error) {
	rec, err := r.store.Get(ctx, kvstore.KindSecret, r.namespace, completionKey(sourceID))
	if err != nil {
		return SessionCompletion{}, err
	}
	c, err := r.decode(ctx, rec)
	if err != nil || c.SourceID != sourceID {
		return SessionCompletion{}, kvstore.ErrNotFound
	}
	return c, nil
}

func (r *SessionCompletionRepository) Update(ctx context.Context, c SessionCompletion) error {
	current, err := r.Get(ctx, c.SourceID)
	if err != nil {
		return err
	}
	if !c.valid() || c.Version != current.Version || c.OwnerID != current.OwnerID ||
		c.TargetID != current.TargetID || c.TokenID != current.TokenID || !c.CreatedAt.Equal(current.CreatedAt) {
		return kvstore.ErrConflict
	}
	if c.UpdatedAt.IsZero() || c.UpdatedAt.Equal(current.UpdatedAt) {
		c.UpdatedAt = time.Now().UTC()
	}
	rec, err := r.encode(c)
	if err != nil {
		return err
	}
	_, err = r.store.Update(ctx, rec)
	return err
}

func (r *SessionCompletionRepository) list(ctx context.Context, pending bool) ([]SessionCompletion, error) {
	selector := labels.Set{completionResource: "true", completionPending: strconv.FormatBool(pending)}
	if principal, restricted := authzscope.FromContext(ctx); restricted {
		selector[completionOwner] = hashID(principal.UserID)
	}
	records, err := r.store.List(ctx, kvstore.Query{
		Kind: kvstore.KindSecret, Namespace: r.namespace, KeyPrefix: completionPrefix, LabelSelector: selector.String(),
	})
	if err != nil {
		return nil, err
	}
	items := make([]SessionCompletion, 0, len(records))
	for _, rec := range records {
		if c, err := r.decode(ctx, rec); err == nil && c.pending() == pending {
			items = append(items, c)
		}
	}
	return items, nil
}

func (r *SessionCompletionRepository) Pending(ctx context.Context) ([]SessionCompletion, error) {
	return r.list(ctx, true)
}

// Prune never deletes pending work. A concurrent update or deletion leaves
// nothing for this pass to do with the stale snapshot.
func (r *SessionCompletionRepository) Prune(ctx context.Context, before time.Time) error {
	items, err := r.list(ctx, false)
	if err != nil {
		return err
	}
	for _, c := range items {
		if !c.UpdatedAt.Before(before) {
			continue
		}
		err := r.store.Delete(ctx, kvstore.KindSecret, r.namespace, completionKey(c.SourceID), c.Version)
		if err != nil && !errors.Is(err, kvstore.ErrNotFound) && !errors.Is(err, kvstore.ErrConflict) {
			return err
		}
	}
	return nil
}
