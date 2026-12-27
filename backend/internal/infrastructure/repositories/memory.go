package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	memoryPrefix    = "agentapi-memory-"
	memoryType      = "agentapi.proxy/type"
	memoryScope     = "agentapi.proxy/scope"
	memoryOwnerHash = "agentapi.proxy/owner-hash"
	memoryTeamHash  = "agentapi.proxy/team-hash"
	memoryOwnerID   = "agentapi.proxy/owner-id"
	memoryTeamID    = "agentapi.proxy/team-id"
	memoryData      = "memory.json"
)

type MemoryRepository struct {
	store     kvstore.Store
	namespace string
}

func NewMemoryRepository(store kvstore.Store, namespace string) *MemoryRepository {
	return &MemoryRepository{store, namespace}
}

type MemoryVersion struct {
	entities.Memory
	Revision string `json:"revision"`
}

func memoryHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%x", sum[:8])
}

func memoryLabels(m entities.Memory) map[string]string {
	l := map[string]string{memoryType: "memory", memoryScope: m.Scope, memoryOwnerHash: memoryHash(m.OwnerID)}
	if m.TeamID != "" {
		l[memoryTeamHash] = memoryHash(m.TeamID)
	}
	return l
}

func memoryRevision(m entities.Memory, version int64) string {
	return fmt.Sprintf("%d-%d", m.CreatedAt.UnixNano(), version)
}

// Keep the legacy ConfigMap envelope so the indexed agentapi_memories table
// remains authoritative in both SQL adapters.
func (r *MemoryRepository) encode(m entities.Memory, version int64) (kvstore.Record, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return kvstore.Record{}, err
	}
	annotations := map[string]string{memoryOwnerID: m.OwnerID}
	if m.TeamID != "" {
		annotations[memoryTeamID] = m.TeamID
	}
	cm := corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: memoryPrefix + m.ID, Namespace: r.namespace, Labels: memoryLabels(m), Annotations: annotations}, Data: map[string]string{memoryData: string(data)}}
	raw, err := json.Marshal(cm)
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: cm.Name, Labels: cm.Labels, Value: raw, Version: version}, err
}

func (r *MemoryRepository) decode(ctx context.Context, g auth.MemoryGrant, op entities.Permission, t auth.MemoryTarget, record kvstore.Record) (MemoryVersion, error) {
	var cm corev1.ConfigMap
	var m entities.Memory
	if record.Kind != kvstore.KindConfigMap || record.Namespace != r.namespace || json.Unmarshal(record.Value, &cm) != nil || cm.Namespace != r.namespace || cm.Name != record.Key || json.Unmarshal([]byte(cm.Data[memoryData]), &m) != nil || record.Key != memoryPrefix+m.ID {
		return MemoryVersion{}, kvstore.ErrNotFound
	}
	// Historical IDs may include slashes. Never infer an identity from a label hash.
	for key, dest := range map[string]*string{memoryOwnerID: &m.OwnerID, memoryTeamID: &m.TeamID} {
		if value := cm.Annotations[key]; value != "" {
			if *dest != "" && *dest != value {
				return MemoryVersion{}, kvstore.ErrNotFound
			}
			*dest = value
		}
	}
	if !g.AllowsRow(ctx, op, t, m) || m.Scope == "user" && (cm.Labels[memoryTeamHash] != "" || record.Labels[memoryTeamHash] != "") {
		return MemoryVersion{}, kvstore.ErrNotFound
	}
	for k, v := range memoryLabels(m) {
		if cm.Labels[k] != v || record.Labels[k] != v {
			return MemoryVersion{}, kvstore.ErrNotFound
		}
	}
	return MemoryVersion{m, memoryRevision(m, record.Version)}, nil
}

func (r *MemoryRepository) Save(ctx context.Context, g auth.MemoryGrant, t auth.MemoryTarget, m entities.Memory) (MemoryVersion, error) {
	if !g.AllowsRow(ctx, entities.PermissionMemorySave, t, m) {
		return MemoryVersion{}, kvstore.ErrAccessDenied
	}
	m.CreatedAt = time.Now().UTC()
	m.UpdatedAt = m.CreatedAt
	rec, err := r.encode(m, 0)
	if err != nil {
		return MemoryVersion{}, err
	}
	saved, err := r.store.Create(ctx, rec)
	if err != nil {
		return MemoryVersion{}, err
	}
	return MemoryVersion{m, memoryRevision(m, saved.Version)}, nil
}

type MemorySummary struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Revision string `json:"revision"`
}

func (r *MemoryRepository) Search(ctx context.Context, g auth.MemoryGrant, t auth.MemoryTarget) ([]MemorySummary, error) {
	if !g.Matches(ctx, entities.PermissionMemorySearch, t) {
		return nil, kvstore.ErrAccessDenied
	}
	selector := labels.Set{memoryType: "memory", memoryScope: t.Scope}
	if t.Scope == "team" {
		selector[memoryTeamHash] = memoryHash(t.TeamID)
	} else {
		selector[memoryOwnerHash] = memoryHash(g.Owner())
	}
	records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace, KeyPrefix: memoryPrefix, LabelSelector: selector.String()})
	if err != nil {
		return nil, err
	}
	result := make([]MemorySummary, 0)
	q := strings.ToLower(t.Query)
	for _, record := range records {
		m, err := r.decode(ctx, g, entities.PermissionMemorySearch, t, record)
		if err == nil && (strings.Contains(strings.ToLower(m.Title), q) || strings.Contains(strings.ToLower(m.Content), q)) {
			result = append(result, MemorySummary{ID: m.ID, Title: m.Title, Revision: m.Revision})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func (r *MemoryRepository) load(ctx context.Context, g auth.MemoryGrant, op entities.Permission, t auth.MemoryTarget) (MemoryVersion, int64, error) {
	if !g.Matches(ctx, op, t) {
		return MemoryVersion{}, 0, kvstore.ErrAccessDenied
	}
	rec, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, memoryPrefix+t.ID)
	if err != nil {
		return MemoryVersion{}, 0, err
	}
	row, err := r.decode(ctx, g, op, t, rec)
	if err != nil {
		return MemoryVersion{}, 0, err
	}
	if t.Revision != "" && row.Revision != t.Revision {
		return MemoryVersion{}, 0, kvstore.ErrConflict
	}
	return row, rec.Version, nil
}

func (r *MemoryRepository) Read(ctx context.Context, g auth.MemoryGrant, t auth.MemoryTarget) (MemoryVersion, error) {
	row, _, err := r.load(ctx, g, entities.PermissionMemoryRead, t)
	return row, err
}

type MemoryUpdate struct {
	Title   *string            `json:"title"`
	Content *string            `json:"content"`
	Tags    *map[string]string `json:"tags"`
}

func (r *MemoryRepository) Update(ctx context.Context, g auth.MemoryGrant, t auth.MemoryTarget, patch MemoryUpdate) error {
	row, version, err := r.load(ctx, g, entities.PermissionMemoryUpdate, t)
	if err != nil {
		return err
	}
	if patch.Title != nil {
		row.Title = *patch.Title
	}
	if patch.Content != nil {
		row.Content = *patch.Content
	}
	if patch.Tags != nil {
		row.Tags = *patch.Tags
	}
	row.UpdatedAt = time.Now().UTC()
	rec, err := r.encode(row.Memory, version)
	if err != nil {
		return err
	}
	if !g.AllowsRow(ctx, entities.PermissionMemoryUpdate, t, row.Memory) || version <= 0 {
		return kvstore.ErrAccessDenied
	}
	_, err = r.store.Update(ctx, rec)
	return err
}

func (r *MemoryRepository) Delete(ctx context.Context, g auth.MemoryGrant, t auth.MemoryTarget) error {
	row, version, err := r.load(ctx, g, entities.PermissionMemoryDelete, t)
	if err != nil {
		return err
	}
	if !g.AllowsRow(ctx, entities.PermissionMemoryDelete, t, row.Memory) || version <= 0 {
		return kvstore.ErrAccessDenied
	}
	return r.store.Delete(ctx, kvstore.KindConfigMap, r.namespace, memoryPrefix+t.ID, version)
}
