package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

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
		Name      string            `json:"name"`
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels,omitempty"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// KVStoreSandboxDomainRepository stores policy-owned domain observations
// directly through the application datastore boundary. In production the
// sandbox-domain label routes records to the dedicated libSQL table.
type KVStoreSandboxDomainRepository struct {
	store     kvstore.Store
	namespace string
	policies  portrepos.SandboxPolicyRepository
}

func NewKVStoreSandboxDomainRepository(store kvstore.Store, namespace string, policies portrepos.SandboxPolicyRepository) *KVStoreSandboxDomainRepository {
	return &KVStoreSandboxDomainRepository{store: store, namespace: namespace, policies: policies}
}

func (r *KVStoreSandboxDomainRepository) Get(ctx context.Context, policyID string, grant auth.SandboxPolicyDomainsReadGrant) (*portrepos.SandboxDomainData, error) {
	if err := r.verifyTarget(ctx, policyID, grant.Matches); err != nil {
		return nil, err
	}
	data, err := r.get(ctx, policyID)
	if err != nil {
		return nil, err
	}
	if err := r.verifyTarget(ctx, policyID, grant.Matches); err != nil {
		return nil, err
	}
	return data, nil
}

func (r *KVStoreSandboxDomainRepository) verifyTarget(ctx context.Context, id string, matches func(context.Context, auth.SandboxDomainTarget) bool) error {
	policy, err := r.policies.GetByID(ctx, id)
	if err != nil {
		var notFound entities.ErrSandboxPolicyNotFound
		if !errors.As(err, &notFound) {
			return err
		}
	}
	if policy == nil || !matches(ctx, auth.SandboxPolicyDomainTarget(policy)) {
		return portrepos.ErrSandboxDomainTargetChanged
	}
	return nil
}

func (r *KVStoreSandboxDomainRepository) get(ctx context.Context, policyID string) (*portrepos.SandboxDomainData, error) {
	_, data, found, err := r.load(ctx, policyID)
	if err != nil || !found {
		return data, err
	}
	return data, nil
}

func (r *KVStoreSandboxDomainRepository) MergeObserved(
	ctx context.Context,
	policyID string,
	allowed, denied []string,
	observedAt time.Time,
) (*portrepos.SandboxDomainData, error) {
	allowed = normalizedSandboxDomainValues(allowed)
	denied = normalizedSandboxDomainValues(denied)

	for attempt := 0; attempt < sandboxDomainMaxRetries; attempt++ {
		record, current, found, err := r.load(ctx, policyID)
		if err != nil {
			return nil, err
		}
		if current == nil {
			current = &portrepos.SandboxDomainData{}
		}
		next := cloneSandboxDomainData(current)
		next.UpdatedAt = observedAt.UTC()
		next.Allowed = appendLimitedSandboxDomains(r, policyID, next, true, allowed)
		next.Denied = appendLimitedSandboxDomains(r, policyID, next, false, denied)

		value, err := r.encode(policyID, next)
		if err != nil {
			return nil, err
		}
		if len(value) > sandboxDomainMaxRecordBytes {
			return nil, fmt.Errorf("sandbox domain record exceeds %d bytes", sandboxDomainMaxRecordBytes)
		}
		if found {
			record.Value = value
			record.Labels = r.labels(policyID)
			if _, err = r.store.Update(ctx, record); err == nil {
				return next, nil
			}
		} else {
			record = r.newRecord(policyID, value)
			if _, err = r.store.Create(ctx, record); err == nil {
				return next, nil
			}
		}
		if !errors.Is(err, kvstore.ErrConflict) {
			return nil, fmt.Errorf("persist sandbox domains: %w", err)
		}
		if err := waitSandboxDomainRetry(ctx, attempt); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("persist sandbox domains: %w", kvstore.ErrConflict)
}

func (r *KVStoreSandboxDomainRepository) ReplaceIgnored(ctx context.Context, policyID string, ignored []string, updatedAt time.Time, grant auth.SandboxPolicyDomainsReplaceIgnoredGrant) (*portrepos.SandboxDomainData, error) {
	verify := func() error { return r.verifyTarget(ctx, policyID, grant.Matches) }
	if err := verify(); err != nil {
		return nil, err
	}
	data, err := r.replaceIgnored(ctx, policyID, ignored, updatedAt, verify)
	if err != nil {
		return nil, err
	}
	if err := verify(); err != nil {
		return nil, err
	}
	return data, nil
}

func (r *KVStoreSandboxDomainRepository) replaceIgnored(
	ctx context.Context,
	policyID string,
	ignored []string,
	updatedAt time.Time,
	check func() error,
) (*portrepos.SandboxDomainData, error) {
	ignored = normalizedSandboxDomainValues(ignored)
	for attempt := 0; attempt < sandboxDomainMaxRetries; attempt++ {
		record, current, found, err := r.load(ctx, policyID)
		if err != nil {
			return nil, err
		}
		if current == nil {
			current = &portrepos.SandboxDomainData{}
		}
		next := cloneSandboxDomainData(current)
		next.Ignored = ignored
		next.UpdatedAt = updatedAt.UTC()
		value, err := r.encode(policyID, next)
		if err != nil {
			return nil, err
		}
		if len(value) > sandboxDomainMaxRecordBytes {
			return nil, fmt.Errorf("sandbox domain record exceeds %d bytes", sandboxDomainMaxRecordBytes)
		}
		if err := check(); err != nil {
			return nil, err
		}
		if found {
			record.Value = value
			record.Labels = r.labels(policyID)
			if _, err = r.store.Update(ctx, record); err == nil {
				return next, nil
			}
		} else {
			if _, err = r.store.Create(ctx, r.newRecord(policyID, value)); err == nil {
				return next, nil
			}
		}
		if !errors.Is(err, kvstore.ErrConflict) {
			return nil, fmt.Errorf("replace ignored sandbox domains: %w", err)
		}
		if err := waitSandboxDomainRetry(ctx, attempt); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("replace ignored sandbox domains: %w", kvstore.ErrConflict)
}

func (r *KVStoreSandboxDomainRepository) Delete(ctx context.Context, policyID string) error {
	for attempt := 0; attempt < sandboxDomainMaxRetries; attempt++ {
		record, _, found, err := r.load(ctx, policyID)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		err = r.store.Delete(ctx, record.Kind, record.Namespace, record.Key, record.Version)
		if err == nil || errors.Is(err, kvstore.ErrNotFound) {
			return nil
		}
		if !errors.Is(err, kvstore.ErrConflict) {
			return fmt.Errorf("delete sandbox domains: %w", err)
		}
		if err := waitSandboxDomainRetry(ctx, attempt); err != nil {
			return err
		}
	}
	return fmt.Errorf("delete sandbox domains: %w", kvstore.ErrConflict)
}

func (r *KVStoreSandboxDomainRepository) load(ctx context.Context, policyID string) (kvstore.Record, *portrepos.SandboxDomainData, bool, error) {
	record, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, r.recordName(policyID))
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

func (r *KVStoreSandboxDomainRepository) encode(policyID string, data *portrepos.SandboxDomainData) ([]byte, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marshal sandbox domain data: %w", err)
	}
	document := sandboxDomainDocument{APIVersion: "v1", Kind: "ConfigMap", Data: map[string]string{sandboxDomainDataKey: string(raw)}}
	document.Metadata.Name = r.recordName(policyID)
	document.Metadata.Namespace = r.namespace
	document.Metadata.Labels = r.labels(policyID)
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

func (r *KVStoreSandboxDomainRepository) newRecord(policyID string, value []byte) kvstore.Record {
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: r.recordName(policyID), Labels: r.labels(policyID), Value: value}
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

func appendLimitedSandboxDomains(r *KVStoreSandboxDomainRepository, policyID string, data *portrepos.SandboxDomainData, allowed bool, values []string) []string {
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
		encoded, err := r.encode(policyID, data)
		if err != nil || len(encoded) > sandboxDomainMaxRecordBytes {
			break
		}
		result = candidate
		existing[value] = struct{}{}
	}
	sort.Strings(result)
	return result
}

func waitSandboxDomainRetry(ctx context.Context, attempt int) error {
	delay := time.Duration(1<<attempt) * 5 * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
