package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

const (
	LabelSandboxDomainType      = "agentapi.proxy/type"
	LabelSandboxDomainTypeValue = "sandbox-domains"
	LabelSandboxDomainPolicyID  = "agentapi.proxy/policy-id"

	sandboxDomainRecordPrefix   = "agentapi-sandbox-domains-"
	sandboxDomainDataKey        = "data.json"
	sandboxDomainMaxValueBytes  = 253
	sandboxDomainMaxRecordBytes = 768 << 10
	sandboxDomainMaxRetries     = 6
)

type sandboxDomainDocument struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Labels      map[string]string `json:"labels,omitempty"`
		Annotations map[string]string `json:"annotations,omitempty"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// KVStoreSandboxDomainRepository stores policy-owned domain observations
// directly through the application datastore boundary. In production the
// sandbox-domain label routes records to the dedicated libSQL table.
type KVStoreSandboxDomainRepository struct {
	store     kvstore.Store
	namespace string
	policies  *KubernetesSandboxPolicyRepository
}

func NewKVStoreSandboxDomainRepository(store kvstore.Store, namespace string, policies *KubernetesSandboxPolicyRepository) *KVStoreSandboxDomainRepository {
	return &KVStoreSandboxDomainRepository{store: store, namespace: namespace, policies: policies}
}

// The policy ConfigMap publishes one immutable version from the domain table.
// Its resourceVersion fences domain commits against edits, transfers and deletion.
func (r *KVStoreSandboxDomainRepository) Get(ctx context.Context, policyID string, grant auth.SandboxPolicyDomainsReadGrant) (*portrepos.SandboxDomainData, error) {
	for attempt := 0; attempt < sandboxDomainMaxRetries; attempt++ {
		document, policy, err := r.policySnapshot(ctx, policyID)
		if err != nil {
			return nil, err
		}
		if !grant.Matches(ctx, auth.SandboxPolicyDomainTarget(policy)) {
			return nil, portrepos.ErrSandboxDomainTargetChanged
		}
		_, data, found, err := r.loadVersion(ctx, r.publishedKey(document, policyID))
		if err != nil {
			return nil, err
		}
		current, policy, err := r.policySnapshot(ctx, policyID)
		if err != nil {
			return nil, err
		}
		if !grant.Matches(ctx, auth.SandboxPolicyDomainTarget(policy)) {
			return nil, portrepos.ErrSandboxDomainTargetChanged
		}
		if r.publishedKey(document, policyID) == r.publishedKey(current, policyID) {
			if !found && document.Annotations[sandboxDomainVersionAnnotation] != "" && r.publishedKey(document, policyID) != "" {
				return nil, fmt.Errorf("published sandbox domain version is missing")
			}
			return data, nil
		}
	}
	return nil, portrepos.ErrSandboxDomainTargetChanged
}

const sandboxDomainVersionAnnotation = "agentapi.proxy/sandbox-domain-version"
const sandboxDomainEmptyVersion = "none"
const sandboxDomainBaseVersionAnnotation = "agentapi.proxy/sandbox-domain-base-version"
const sandboxDomainGenerationAnnotation = "agentapi.proxy/sandbox-domain-generation"

func (r *KVStoreSandboxDomainRepository) policySnapshot(ctx context.Context, id string) (*corev1.ConfigMap, *entities.SandboxPolicy, error) {
	repo := r.policies
	document, err := repo.client.CoreV1().ConfigMaps(repo.namespace).Get(ctx, repo.configMapName(id), metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil, nil, portrepos.ErrSandboxDomainTargetChanged
	}
	if err != nil {
		return nil, nil, err
	}
	policy, err := repo.loadFromConfigMap(document)
	if err == nil && (policy == nil || policy.ID() != id) {
		return nil, nil, portrepos.ErrSandboxDomainTargetChanged
	}
	return document, policy, err
}

func (r *KVStoreSandboxDomainRepository) publishedKey(document *corev1.ConfigMap, policyID string) string {
	switch version := document.Annotations[sandboxDomainVersionAnnotation]; version {
	case "":
		return r.recordName(policyID)
	case sandboxDomainEmptyVersion:
		return ""
	default:
		return r.recordName(policyID) + "-" + version
	}
}

func (r *KVStoreSandboxDomainRepository) publish(ctx context.Context, id string,
	matches func(context.Context, auth.SandboxDomainTarget) bool,
	update func(*portrepos.SandboxDomainData, string, map[string]string),
) (*portrepos.SandboxDomainData, error) {
	for attempt := 0; attempt < sandboxDomainMaxRetries; attempt++ {
		document, policy, err := r.policySnapshot(ctx, id)
		if err != nil {
			return nil, err
		}
		if !matches(ctx, auth.SandboxPolicyDomainTarget(policy)) {
			return nil, portrepos.ErrSandboxDomainTargetChanged
		}
		old, data, found, err := r.loadVersion(ctx, r.publishedKey(document, id))
		if err != nil {
			return nil, err
		}
		if !found {
			if r.publishedKey(document, id) != "" && document.Annotations[sandboxDomainVersionAnnotation] != "" {
				// A concurrent publisher may have reclaimed this snapshot.
				continue
			}
			data = &portrepos.SandboxDomainData{}
		}
		version := uuid.NewString()
		key := r.recordName(id) + "-" + version
		annotations := map[string]string{
			sandboxDomainBaseVersionAnnotation: document.ResourceVersion,
			sandboxDomainGenerationAnnotation:  policy.CreatedAt().UTC().Format(time.RFC3339Nano),
		}
		update(data, key, annotations)
		value, err := r.encodeVersion(id, key, data, annotations)
		if err != nil {
			return nil, err
		}
		if len(value) > sandboxDomainMaxRecordBytes {
			return nil, fmt.Errorf("sandbox domain record exceeds %d bytes", sandboxDomainMaxRecordBytes)
		}
		candidate, err := r.store.Create(ctx, kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: key, Labels: r.labels(id), Value: value})
		if err != nil {
			return nil, err
		}
		if !matches(ctx, auth.SandboxPolicyDomainTarget(policy)) {
			r.reclaimVersion(ctx, candidate)
			return nil, portrepos.ErrSandboxDomainTargetChanged
		}
		if document.Annotations == nil {
			document.Annotations = make(map[string]string)
		}
		document.Annotations[sandboxDomainVersionAnnotation] = version
		_, err = r.policies.client.CoreV1().ConfigMaps(r.policies.namespace).Update(ctx, document, metav1.UpdateOptions{})
		switch {
		case err == nil:
			if found {
				r.reclaimVersion(ctx, old)
			}
			r.reclaimAbandoned(ctx, id, "")
			return data, nil
		case k8serrors.IsConflict(err), k8serrors.IsNotFound(err):
			r.reclaimVersion(ctx, candidate)
		default:
			// An ambiguous datastore error may have committed the pointer.
			// Keep the candidate so a successful commit can still be read.
			return nil, err
		}
	}
	return nil, portrepos.ErrSandboxDomainTargetChanged
}

func (r *KVStoreSandboxDomainRepository) reclaimVersion(ctx context.Context, record kvstore.Record) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.store.Delete(cleanup, record.Kind, record.Namespace, record.Key, record.Version); err != nil && !errors.Is(err, kvstore.ErrNotFound) {
		log.Printf("[SANDBOX_DOMAIN] Failed to reclaim unpublished version %s: %v", record.Key, err)
	}
}

// Listing candidates before reloading the parent prevents reclaiming a writer
// that started against a newer resource version. A candidate with the current
// base version may still publish and must remain available.
func (r *KVStoreSandboxDomainRepository) reclaimAbandoned(ctx context.Context, id, deletedGeneration string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	records, err := r.store.List(ctx, kvstore.Query{
		Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: labels.Set(r.labels(id)).AsSelector().String(),
	})
	if err != nil {
		log.Printf("[SANDBOX_DOMAIN] Failed to list unpublished versions for %s: %v", id, err)
		return
	}
	var currentKey, currentVersion string
	if deletedGeneration == "" {
		document, _, err := r.policySnapshot(ctx, id)
		if err != nil {
			return
		}
		currentKey, currentVersion = r.publishedKey(document, id), document.ResourceVersion
	}
	for _, record := range records {
		if record.Key == currentKey {
			continue
		}
		var document sandboxDomainDocument
		if json.Unmarshal(record.Value, &document) != nil {
			continue
		}
		base := document.Metadata.Annotations[sandboxDomainBaseVersionAnnotation]
		if base == "" {
			continue
		}
		if deletedGeneration != "" {
			if document.Metadata.Annotations[sandboxDomainGenerationAnnotation] != deletedGeneration {
				continue
			}
		} else if base == currentVersion {
			continue
		}
		r.reclaimVersion(ctx, record)
	}
}

func (r *KVStoreSandboxDomainRepository) AuthorizeCollection(ctx context.Context, source auth.SandboxDomainSource) (auth.SandboxDomainCollectGrant, error) {
	_, policy, err := r.policySnapshot(ctx, source.PolicyID)
	if err != nil {
		return auth.SandboxDomainCollectGrant{}, err
	}
	grant, allowed := auth.AuthorizeSandboxDomainCollection(ctx, source, policy)
	if !allowed {
		return auth.SandboxDomainCollectGrant{}, portrepos.ErrSandboxDomainTargetChanged
	}
	return grant, nil
}

func (r *KVStoreSandboxDomainRepository) MergeObserved(ctx context.Context, id string, observedAt time.Time, grants []auth.SandboxDomainMergeGrant) (*portrepos.SandboxDomainData, error) {
	if len(grants) == 0 {
		return nil, portrepos.ErrSandboxDomainTargetChanged
	}
	var allowed, denied []string
	for _, grant := range grants {
		a, d := grant.Observations()
		allowed = append(allowed, a...)
		denied = append(denied, d...)
	}
	allowed = normalizedSandboxDomainValues(allowed)
	denied = normalizedSandboxDomainValues(denied)
	return r.publish(ctx, id, func(ctx context.Context, target auth.SandboxDomainTarget) bool {
		for _, grant := range grants {
			if !grant.Matches(ctx, target) {
				return false
			}
		}
		return true
	}, func(data *portrepos.SandboxDomainData, key string, annotations map[string]string) {
		data.UpdatedAt = observedAt.UTC()
		data.Allowed = appendLimitedSandboxDomains(r, id, key, annotations, data, true, allowed)
		data.Denied = appendLimitedSandboxDomains(r, id, key, annotations, data, false, denied)
	})
}

func (r *KVStoreSandboxDomainRepository) ReplaceIgnored(ctx context.Context, policyID string, ignored []string, updatedAt time.Time, grant auth.SandboxPolicyDomainsReplaceIgnoredGrant) (*portrepos.SandboxDomainData, error) {
	ignored = normalizedSandboxDomainValues(ignored)
	return r.publish(ctx, policyID, grant.Matches, func(data *portrepos.SandboxDomainData, _ string, _ map[string]string) {
		data.Ignored = ignored
		data.UpdatedAt = updatedAt.UTC()
	})
}

// DeletePolicy removes the publication pointer and parent in one conditional
// delete. The previously published immutable data can then be reclaimed.
func (r *KVStoreSandboxDomainRepository) DeletePolicy(ctx context.Context, id string, grant auth.SandboxPolicyDomainsCleanupGrant) error {
	for attempt := 0; attempt < sandboxDomainMaxRetries; attempt++ {
		document, policy, err := r.policySnapshot(ctx, id)
		if err != nil {
			return err
		}
		if !grant.Matches(ctx, auth.SandboxPolicyDomainTarget(policy)) {
			return portrepos.ErrSandboxDomainTargetChanged
		}
		old, _, found, err := r.loadVersion(ctx, r.publishedKey(document, id))
		if err != nil {
			return err
		}
		preconditions := &metav1.Preconditions{ResourceVersion: &document.ResourceVersion}
		if document.UID != "" {
			preconditions.UID = &document.UID
		}
		err = r.policies.client.CoreV1().ConfigMaps(r.policies.namespace).Delete(ctx, document.Name, metav1.DeleteOptions{Preconditions: preconditions})
		if err == nil {
			if found {
				r.reclaimVersion(ctx, old)
			}
			r.reclaimAbandoned(ctx, id, policy.CreatedAt().UTC().Format(time.RFC3339Nano))
			return nil
		}
		if !k8serrors.IsConflict(err) {
			return err
		}
	}
	return portrepos.ErrSandboxDomainTargetChanged
}

func (r *KVStoreSandboxDomainRepository) loadVersion(ctx context.Context, key string) (kvstore.Record, *portrepos.SandboxDomainData, bool, error) {
	if key == "" {
		return kvstore.Record{}, nil, false, nil
	}
	record, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, key)
	if errors.Is(err, kvstore.ErrNotFound) {
		return kvstore.Record{}, nil, false, nil
	}
	if err != nil {
		return kvstore.Record{}, nil, false, fmt.Errorf("get sandbox domains: %w", err)
	}
	data, err := decodeSandboxDomainRecord(record)
	if err != nil {
		return kvstore.Record{}, nil, false, err
	}
	return record, data, true, nil
}

func (r *KVStoreSandboxDomainRepository) encodeVersion(policyID, key string, data *portrepos.SandboxDomainData, annotations map[string]string) ([]byte, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marshal sandbox domain data: %w", err)
	}
	document := sandboxDomainDocument{APIVersion: "v1", Kind: "ConfigMap", Data: map[string]string{sandboxDomainDataKey: string(raw)}}
	document.Metadata.Name = key
	document.Metadata.Namespace = r.namespace
	document.Metadata.Labels = r.labels(policyID)
	document.Metadata.Annotations = annotations
	value, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("marshal sandbox domain document: %w", err)
	}
	return value, nil
}

func decodeSandboxDomainRecord(record kvstore.Record) (*portrepos.SandboxDomainData, error) {
	var document sandboxDomainDocument
	if err := json.Unmarshal(record.Value, &document); err != nil {
		return nil, fmt.Errorf("decode sandbox domain document %s: %w", record.Key, err)
	}
	raw, ok := document.Data[sandboxDomainDataKey]
	if !ok {
		return &portrepos.SandboxDomainData{}, nil
	}
	var data portrepos.SandboxDomainData
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil, fmt.Errorf("decode sandbox domain data %s: %w", record.Key, err)
	}
	if data.Allowed == nil {
		data.Allowed = []string{}
	}
	if data.Denied == nil {
		data.Denied = []string{}
	}
	if data.Ignored == nil {
		data.Ignored = []string{}
	}
	return &data, nil
}

func (r *KVStoreSandboxDomainRepository) labels(policyID string) map[string]string {
	return map[string]string{LabelSandboxDomainType: LabelSandboxDomainTypeValue, LabelSandboxDomainPolicyID: policyID}
}

func (r *KVStoreSandboxDomainRepository) recordName(policyID string) string {
	return sandboxDomainRecordPrefix + strings.ToLower(policyID)
}

func cloneSandboxDomainData(data *portrepos.SandboxDomainData) *portrepos.SandboxDomainData {
	return &portrepos.SandboxDomainData{
		Allowed:   append([]string(nil), data.Allowed...),
		Denied:    append([]string(nil), data.Denied...),
		Ignored:   append([]string(nil), data.Ignored...),
		UpdatedAt: data.UpdatedAt,
	}
}

func normalizedSandboxDomainValues(values []string) []string {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || len(value) > sandboxDomainMaxValueBytes {
			continue
		}
		set[value] = struct{}{}
	}
	result := make([]string, 0, len(set))
	for value := range set {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func appendLimitedSandboxDomains(r *KVStoreSandboxDomainRepository, policyID, key string, annotations map[string]string, data *portrepos.SandboxDomainData, allowed bool, values []string) []string {
	var current []string
	if allowed {
		current = data.Allowed
	} else {
		current = data.Denied
	}
	existing := make(map[string]struct{}, len(current))
	for _, value := range current {
		existing[value] = struct{}{}
	}
	result := append([]string(nil), current...)
	for _, value := range values {
		if _, ok := existing[value]; ok {
			continue
		}
		candidate := append(result, value)
		if allowed {
			data.Allowed = candidate
		} else {
			data.Denied = candidate
		}
		encoded, err := r.encodeVersion(policyID, key, data, annotations)
		if err != nil || len(encoded) > sandboxDomainMaxRecordBytes {
			break
		}
		result = candidate
		existing[value] = struct{}{}
	}
	sort.Strings(result)
	return result
}
