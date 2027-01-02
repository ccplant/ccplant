package sessionrunner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
)

const (
	labelResource    = "agentapi.proxy/session-runner-resource"
	labelPoolHash    = "agentapi.proxy/session-runner-pool-hash"
	labelManagerHash = "agentapi.proxy/session-runner-manager-hash"
	labelStatus      = "agentapi.proxy/session-runner-status"
	labelDind        = "agentapi.proxy/session-runner-dind"
	dataKey          = "resource.json"
	managerPrefix    = "agentapi-session-manager-"
	logicalPrefix    = "agentapi-session-logical-pool-"
	supplierPrefix   = "agentapi-session-pool-supplier-"
	bindingPrefix    = "agentapi-session-pool-binding-"
	runnerPrefix     = "agentapi-session-runner-"
	allocationPrefix = "agentapi-session-allocation-pool-"
)

type Store struct {
	kv        kvstore.Store
	namespace string
	now       func() time.Time

	metaRepairAttempted sync.Map

	poolMu      sync.Mutex
	poolWaiters map[string]*poolWaiters
}

type poolWaiters struct {
	slot chan struct{}
	refs int
}

func NewStore(kv kvstore.Store, namespace string) *Store {
	return &Store{kv: kv, namespace: namespace, now: func() time.Time { return time.Now().UTC() }}
}

type secretDocument struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   documentMetadata  `json:"metadata"`
	Type       string            `json:"type"`
	Data       map[string][]byte `json:"data"`
}

type documentMetadata struct {
	Name            string                `json:"name"`
	Namespace       string                `json:"namespace,omitempty"`
	Labels          map[string]string     `json:"labels,omitempty"`
	OwnerReferences []core.OwnerReference `json:"ownerReferences,omitempty"`
}

func hashName(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:8])
}

func managerName(id string) string       { return managerPrefix + hashName(id) }
func logicalPoolName(pool string) string { return logicalPrefix + hashName(pool) }
func poolSupplierName(managerID, pool string) string {
	return supplierPrefix + hashName(managerID+"\x00"+pool)
}
func bindingName(id string) string    { return bindingPrefix + hashName(id) }
func runnerName(id string) string     { return runnerPrefix + hashName(id) }
func allocationName(id string) string { return allocationPrefix + hashName(id) }

func resourcePrefix(resource string) string {
	switch resource {
	case "manager":
		return managerPrefix
	case "logical-pool":
		return logicalPrefix
	case "pool-supplier":
		return supplierPrefix
	case "binding":
		return bindingPrefix
	case "runner":
		return runnerPrefix
	case "allocation":
		return allocationPrefix
	case allocationSettingsResource:
		return allocationSettingsPrefix
	default:
		return ""
	}
}

func (s *Store) create(ctx context.Context, name, resource, pool string, value any) error {
	return s.createWithLabels(ctx, name, resource, pool, nil, value)
}

func (s *Store) createWithLabels(ctx context.Context, name, resource, pool string, additionalLabels map[string]string, value any) error {
	raw, err := s.encodeResource(ctx, value)
	if err != nil {
		return err
	}
	labels := map[string]string{labelResource: resource}
	if pool != "" {
		labels[labelPoolHash] = hashName(pool)
	}
	for key, value := range additionalLabels {
		labels[key] = value
	}
	addSessionRunnerQueryLabels(labels, value)
	document, err := json.Marshal(secretDocument{APIVersion: "v1", Kind: "Secret",
		Metadata: documentMetadata{Name: name, Namespace: s.namespace, Labels: labels},
		Type:     "Opaque", Data: map[string][]byte{dataKey: raw}})
	if err != nil {
		return err
	}
	_, err = s.kv.Create(ctx, kvstore.Record{Kind: kvstore.KindSecret, Namespace: s.namespace, Key: name, Labels: labels, Value: document})
	if errors.Is(err, kvstore.ErrConflict) {
		return core.ErrConflict
	}
	return err
}

func (s *Store) get(ctx context.Context, name string, out any) (kvstore.Record, error) {
	record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, name)
	if errors.Is(err, kvstore.ErrNotFound) {
		return kvstore.Record{}, core.ErrNotFound
	}
	if err != nil {
		return kvstore.Record{}, err
	}
	var document secretDocument
	if err := json.Unmarshal(record.Value, &document); err != nil {
		return kvstore.Record{}, err
	}
	if err := json.Unmarshal(document.Data[dataKey], out); err != nil {
		return kvstore.Record{}, err
	}
	return record, nil
}

func (s *Store) update(ctx context.Context, name string, value any) error {
	for attempts := 0; attempts < 5; attempts++ {
		record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, name)
		if errors.Is(err, kvstore.ErrNotFound) {
			return core.ErrNotFound
		}
		if err != nil {
			return err
		}
		var document secretDocument
		if err := json.Unmarshal(record.Value, &document); err != nil {
			return err
		}
		raw, err := s.encodeResource(ctx, value)
		if err != nil {
			return err
		}
		document.Data[dataKey] = raw
		addSessionRunnerQueryLabels(document.Metadata.Labels, value)
		record.Labels = document.Metadata.Labels
		record.Value, err = json.Marshal(document)
		if err != nil {
			return err
		}
		if _, err = s.kv.Update(ctx, record); errors.Is(err, kvstore.ErrConflict) {
			continue
		}
		return err
	}
	return core.ErrConflict
}

func (s *Store) delete(ctx context.Context, name string) error {
	record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, name)
	if errors.Is(err, kvstore.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	err = s.kv.Delete(ctx, kvstore.KindSecret, s.namespace, name, record.Version)
	if errors.Is(err, kvstore.ErrNotFound) {
		return nil
	}
	if errors.Is(err, kvstore.ErrConflict) {
		return core.ErrConflict
	}
	return err
}

func (s *Store) list(ctx context.Context, resource string, decode func([]byte) error, pools ...string) error {
	return s.listWithSelector(ctx, resource, decode, poolSelector(pools...))
}

func poolSelector(pools ...string) string {
	if len(pools) > 0 && pools[0] != "" {
		return labelPoolHash + "=" + hashName(pools[0])
	}
	return ""
}

func (s *Store) listWithSelector(ctx context.Context, resource string, decode func([]byte) error, additionalSelector string) error {
	selector := labelResource + "=" + resource
	if additionalSelector != "" {
		selector += "," + additionalSelector
	}
	items, err := s.kv.List(ctx, kvstore.Query{
		Kind:          kvstore.KindSecret,
		Namespace:     s.namespace,
		KeyPrefix:     resourcePrefix(resource),
		LabelSelector: selector,
	})
	if err != nil {
		return err
	}
	for i := range items {
		var document secretDocument
		if err := json.Unmarshal(items[i].Value, &document); err != nil {
			continue
		}
		if document.Metadata.Labels[labelResource] != resource {
			continue
		}
		if err := decode(document.Data[dataKey]); err != nil {
			return err
		}
	}
	return nil
}

func addSessionRunnerQueryLabels(labels map[string]string, value any) {
	if labels == nil {
		return
	}
	switch resource := value.(type) {
	case *core.Runner:
		setManagerQueryLabel(labels, resource.ManagerID)
		labels[labelStatus] = string(resource.Status)
		labels[labelDind] = fmt.Sprintf("%t", capabilityEnabled(resource.Capabilities, "dind"))
	case *core.Allocation:
		setManagerQueryLabel(labels, resource.ManagerID)
		labels[labelStatus] = string(resource.Status)
		labels[labelDind] = fmt.Sprintf("%t", capabilityEnabled(resource.Requirements, "dind"))
	}
}

func setManagerQueryLabel(labels map[string]string, managerID string) {
	if managerID == "" {
		labels[labelManagerHash] = "unassigned"
		return
	}
	labels[labelManagerHash] = hashName(managerID)
}

func (s *Store) backfillManagerQueryLabel(ctx context.Context, name, managerID string) error {
	for range 5 {
		record, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, name)
		if errors.Is(err, kvstore.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var document secretDocument
		if err := json.Unmarshal(record.Value, &document); err != nil {
			return err
		}
		var owner struct {
			ManagerID string `json:"manager_id"`
		}
		if err := json.Unmarshal(document.Data[dataKey], &owner); err != nil {
			return err
		}
		if owner.ManagerID != managerID || document.Metadata.Labels[labelManagerHash] != "" {
			return nil
		}
		setManagerQueryLabel(document.Metadata.Labels, managerID)
		record.Labels = document.Metadata.Labels
		record.Value, err = json.Marshal(document)
		if err != nil {
			return err
		}
		if _, err = s.kv.Update(ctx, record); errors.Is(err, kvstore.ErrConflict) {
			continue
		}
		return err
	}
	return core.ErrConflict
}

func (s *Store) CreateManager(ctx context.Context, manager *core.Manager) error {
	now := s.now()
	if manager.ID == "" {
		manager.ID = uuid.NewString()
	}
	manager.CreatedAt, manager.UpdatedAt = now, now
	return s.create(ctx, managerName(manager.ID), "manager", "", manager)
}

func (s *Store) GetManager(ctx context.Context, id string) (*core.Manager, error) {
	var value core.Manager
	_, err := s.get(ctx, managerName(id), &value)
	return &value, err
}

func (s *Store) ListManagers(ctx context.Context) ([]*core.Manager, error) {
	var result []*core.Manager
	err := s.list(ctx, "manager", func(raw []byte) error {
		var value core.Manager
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		result = append(result, &value)
		return nil
	})
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, err
}

func (s *Store) UpdateManager(ctx context.Context, manager *core.Manager) error {
	current, err := s.GetManager(ctx, manager.ID)
	if err != nil {
		return err
	}
	manager.CreatedAt = current.CreatedAt
	if manager.ConnectionTokenHash == "" {
		manager.ConnectionTokenHash = current.ConnectionTokenHash
	}
	manager.UpdatedAt = s.now()
	return s.update(ctx, managerName(manager.ID), manager)
}

func (s *Store) TouchManagerHeartbeat(ctx context.Context, id string, at time.Time, ready bool) error {
	var manager core.Manager
	return s.mutate(ctx, managerName(id), &manager, func() error {
		manager.LastHeartbeatAt = at
		manager.AllocationBlocked = !ready
		return nil
	})
}

func (s *Store) DeleteManager(ctx context.Context, id string) error {
	return s.delete(ctx, managerName(id))
}

func (s *Store) CreateLogicalPool(ctx context.Context, pool *core.LogicalPool) error {
	now := s.now()
	pool.CreatedAt, pool.UpdatedAt = now, now
	return s.create(ctx, logicalPoolName(pool.Name), "logical-pool", pool.Name, pool)
}

func (s *Store) GetLogicalPool(ctx context.Context, name string) (*core.LogicalPool, error) {
	var value core.LogicalPool
	_, err := s.get(ctx, logicalPoolName(name), &value)
	return &value, err
}

func (s *Store) ListLogicalPools(ctx context.Context) ([]*core.LogicalPool, error) {
	var result []*core.LogicalPool
	err := s.list(ctx, "logical-pool", func(raw []byte) error {
		var value core.LogicalPool
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		result = append(result, &value)
		return nil
	})
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, err
}

func (s *Store) UpdateLogicalPool(ctx context.Context, pool *core.LogicalPool) error {
	current, err := s.GetLogicalPool(ctx, pool.Name)
	if err != nil {
		return err
	}
	pool.CreatedAt, pool.UpdatedAt = current.CreatedAt, s.now()
	return s.update(ctx, logicalPoolName(pool.Name), pool)
}

func (s *Store) DeleteLogicalPool(ctx context.Context, name string) error {
	return s.delete(ctx, logicalPoolName(name))
}

func (s *Store) CreatePoolSupplier(ctx context.Context, supplier *core.PoolSupplier) error {
	if supplier.Weight <= 0 {
		supplier.Weight = 1
	}
	now := s.now()
	supplier.CreatedAt, supplier.UpdatedAt = now, now
	return s.create(ctx, poolSupplierName(supplier.ManagerID, supplier.Pool), "pool-supplier", supplier.Pool, supplier)
}

func (s *Store) GetPoolSupplier(ctx context.Context, managerID, pool string) (*core.PoolSupplier, error) {
	var value core.PoolSupplier
	_, err := s.get(ctx, poolSupplierName(managerID, pool), &value)
	if value.Weight <= 0 {
		value.Weight = 1
	}
	return &value, err
}

func (s *Store) ListPoolSuppliers(ctx context.Context) ([]*core.PoolSupplier, error) {
	var result []*core.PoolSupplier
	err := s.list(ctx, "pool-supplier", func(raw []byte) error {
		var value core.PoolSupplier
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if value.Weight <= 0 {
			value.Weight = 1
		}
		result = append(result, &value)
		return nil
	})
	sort.Slice(result, func(i, j int) bool {
		if result[i].Pool == result[j].Pool {
			return result[i].ManagerID < result[j].ManagerID
		}
		return result[i].Pool < result[j].Pool
	})
	return result, err
}

func (s *Store) UpdatePoolSupplier(ctx context.Context, supplier *core.PoolSupplier) error {
	if supplier.Weight <= 0 {
		supplier.Weight = 1
	}
	current, err := s.GetPoolSupplier(ctx, supplier.ManagerID, supplier.Pool)
	if err != nil {
		return err
	}
	supplier.CreatedAt, supplier.UpdatedAt = current.CreatedAt, s.now()
	return s.update(ctx, poolSupplierName(supplier.ManagerID, supplier.Pool), supplier)
}

func (s *Store) DeletePoolSupplier(ctx context.Context, managerID, pool string) error {
	return s.delete(ctx, poolSupplierName(managerID, pool))
}

func (s *Store) CreateBinding(ctx context.Context, binding *core.Binding) error {
	binding.NormalizeRoles()
	if binding.Weight <= 0 {
		binding.Weight = 1
	}
	existing, err := s.ListBindings(ctx, binding.Pool)
	if err != nil {
		return err
	}
	for _, candidate := range existing {
		if candidate.SubjectType == binding.SubjectType && candidate.SubjectID == binding.SubjectID {
			return core.ErrConflict
		}
	}
	binding.ID = "binding-" + hashName(binding.Pool+"\x00"+string(binding.SubjectType)+"\x00"+binding.SubjectID)
	now := s.now()
	binding.CreatedAt, binding.UpdatedAt = now, now
	return s.create(ctx, bindingName(binding.ID), "binding", binding.Pool, binding)
}

func (s *Store) ListBindings(ctx context.Context, pool string) ([]*core.Binding, error) {
	var result []*core.Binding
	err := s.list(ctx, "binding", func(raw []byte) error {
		var value core.Binding
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if pool == "" || value.Pool == pool {
			if value.Role == "" {
				value.Role = core.BindingRoleUse
			}
			value.NormalizeRoles()
			result = append(result, &value)
		}
		return nil
	}, pool)
	sort.Slice(result, func(i, j int) bool {
		if result[i].Weight == result[j].Weight {
			return result[i].ID < result[j].ID
		}
		return result[i].Weight > result[j].Weight
	})
	return result, err
}

func (s *Store) UpdateBinding(ctx context.Context, binding *core.Binding) error {
	binding.NormalizeRoles()
	if binding.Weight <= 0 {
		binding.Weight = 1
	}
	bindings, err := s.ListBindings(ctx, binding.Pool)
	if err != nil {
		return err
	}
	for _, current := range bindings {
		if current.ID == binding.ID {
			binding.CreatedAt, binding.UpdatedAt = current.CreatedAt, s.now()
			return s.update(ctx, bindingName(binding.ID), binding)
		}
	}
	return core.ErrNotFound
}

func (s *Store) DeleteBinding(ctx context.Context, id string) error {
	return s.delete(ctx, bindingName(id))
}

func (s *Store) CreateRunner(ctx context.Context, runner *core.Runner) error {
	if runner.ID == "" {
		runner.ID = uuid.NewString()
	}
	now := s.now()
	runner.CreatedAt, runner.UpdatedAt, runner.LastSeen = now, now, now
	if runner.Status == "" {
		runner.Status = core.RunnerIdle
	}
	return s.create(ctx, runnerName(runner.ID), "runner", runner.Pool, runner)
}

func (s *Store) GetRunner(ctx context.Context, id string) (*core.Runner, error) {
	var value core.Runner
	_, err := s.get(ctx, runnerName(id), &value)
	return &value, err
}

// TouchRunner updates liveness without overwriting a concurrent claim or retirement.
func (s *Store) TouchRunner(ctx context.Context, id string, seen time.Time) error {
	unchanged := errors.New("runner liveness was refreshed recently")
	var current core.Runner
	err := s.mutate(ctx, runnerName(id), &current, func() error {
		if !core.CheckRunnerFence(ctx, &current) {
			return core.ErrUnauthorized
		}
		if seen.Sub(current.LastSeen) < core.RunnerLivenessWriteInterval {
			return unchanged
		}
		if current.Status == core.RunnerDraining {
			return core.ErrUnauthorized
		}
		current.LastSeen = seen
		current.UpdatedAt = s.now()
		return nil
	})
	if errors.Is(err, unchanged) {
		return nil
	}
	return err
}

func (s *Store) ListRunners(ctx context.Context, pool string) ([]*core.Runner, error) {
	var result []*core.Runner
	err := s.list(ctx, "runner", func(raw []byte) error {
		var value core.Runner
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if pool == "" || value.Pool == pool {
			result = append(result, &value)
		}
		return nil
	}, pool)
	return result, err
}

// ListManagerRunners uses the manager ownership label so heartbeat work does
// not grow with runners belonging to other managers. The legacy query keeps
// pre-index records visible and lazily backfills their labels.
func (s *Store) ListManagerRunners(ctx context.Context, managerID string) ([]*core.Runner, error) {
	var result []*core.Runner
	decode := func(raw []byte) error {
		var value core.Runner
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if value.ManagerID == managerID {
			result = append(result, &value)
		}
		return nil
	}
	if err := s.listWithSelector(ctx, "runner", decode, labelManagerHash+"="+hashName(managerID)); err != nil {
		return nil, err
	}
	if err := s.listWithSelector(ctx, "runner", func(raw []byte) error {
		var value core.Runner
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if err := s.backfillManagerQueryLabel(ctx, runnerName(value.ID), value.ManagerID); err != nil {
			return err
		}
		if value.ManagerID == managerID {
			result = append(result, &value)
		}
		return nil
	}, "!"+labelManagerHash); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) DeleteRunner(ctx context.Context, id string) error {
	r, err := s.GetRunner(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !core.CheckRunnerFence(ctx, r) {
		return core.ErrUnauthorized
	}
	return s.DeleteRunnerIfCurrent(ctx, r)
}

func (s *Store) Enqueue(ctx context.Context, allocation *core.Allocation) error {
	now := s.now()
	if allocation.SessionID == "" || allocation.Pool == "" || ctx.Err() != nil {
		return core.ErrConflict
	}
	allocation.AllocationID = rand.Text()
	allocation.SettingsID = allocation.AllocationID
	allocation.Status = core.AllocationPending
	if allocation.Generation <= 0 {
		allocation.Generation = 1
	}
	allocation.CreatedAt, allocation.UpdatedAt = now, now
	if _, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, allocationName(allocation.SessionID)); err == nil {
		return core.ErrConflict
	} else if !errors.Is(err, kvstore.ErrNotFound) {
		return err
	}
	err := s.create(ctx, allocationName(allocation.SessionID), "allocation", allocation.Pool, allocation)
	if errors.Is(err, core.ErrConflict) {
		_ = s.delete(context.WithoutCancel(ctx), allocationSettingsName(settingsRef(allocation)))
	}
	return err
}

func (s *Store) GetAllocation(ctx context.Context, id string) (*core.Allocation, error) {
	var value core.Allocation
	if _, err := s.get(ctx, allocationName(id), &value); err != nil {
		return &value, err
	}
	return &value, s.attachAllocationSettings(ctx, &value)
}

func (s *Store) ListAllocations(ctx context.Context, pool string) ([]*core.Allocation, error) {
	var result []*core.Allocation
	err := s.list(ctx, "allocation", func(raw []byte) error {
		var value core.Allocation
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if pool == "" || value.Pool == pool {
			result = append(result, &value)
		}
		return nil
	}, pool)
	return result, err
}

// ListPendingAllocations returns demand that has not yet been claimed. The
// status selector avoids reading active allocation records (and their detached
// settings) on every session-manager heartbeat.
func (s *Store) ListPendingAllocations(ctx context.Context) ([]*core.Allocation, error) {
	var result []*core.Allocation
	err := s.listWithSelector(ctx, "allocation", func(raw []byte) error {
		var value core.Allocation
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if value.Status == core.AllocationPending {
			result = append(result, &value)
		}
		return nil
	}, labelStatus+"="+string(core.AllocationPending))
	return result, err
}

// ListManagerAllocations is the allocation counterpart to ListManagerRunners.
func (s *Store) ListManagerAllocations(ctx context.Context, managerID string) ([]*core.Allocation, error) {
	var result []*core.Allocation
	decode := func(raw []byte) error {
		var value core.Allocation
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if value.ManagerID == managerID {
			result = append(result, &value)
		}
		return nil
	}
	if err := s.listWithSelector(ctx, "allocation", decode, labelManagerHash+"="+hashName(managerID)); err != nil {
		return nil, err
	}
	if err := s.listWithSelector(ctx, "allocation", func(raw []byte) error {
		var value core.Allocation
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if err := s.backfillManagerQueryLabel(ctx, allocationName(value.SessionID), value.ManagerID); err != nil {
			return err
		}
		if value.ManagerID == managerID {
			result = append(result, &value)
		}
		return nil
	}, "!"+labelManagerHash); err != nil {
		return nil, err
	}
	if err := s.migrateManagerAllocations(ctx, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) DeleteAllocation(ctx context.Context, sessionID string) error {
	var a core.Allocation
	record, err := s.get(ctx, allocationName(sessionID), &a)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.SessionID != sessionID || !core.CancellationMatches(ctx, &a) {
		return core.ErrConflict
	}
	return s.deleteObservedAllocation(ctx, record, &a)
}
func (s *Store) deleteObservedAllocation(ctx context.Context, record kvstore.Record, a *core.Allocation) error {
	if ctx.Err() != nil || a.SessionID == "" || record.Key != allocationName(a.SessionID) {
		return core.ErrConflict
	}
	if err := s.kv.Delete(ctx, record.Kind, record.Namespace, record.Key, record.Version); err != nil {
		if errors.Is(err, kvstore.ErrConflict) {
			return core.ErrConflict
		}
		return err
	}
	s.metaRepairAttempted.Delete(a.SessionID)
	return s.delete(ctx, allocationSettingsName(settingsRef(a)))
}

// DeletePendingAllocation rolls back an allocation only while it is still the
// exact generation created by the handoff. A runner claim or replacement wins
// the version/status fence and must never be deleted by delayed cleanup.
func (s *Store) DeletePendingAllocation(ctx context.Context, sessionID string, generation int64) error {
	var allocation core.Allocation
	record, err := s.get(ctx, allocationName(sessionID), &allocation)
	if err != nil {
		return err
	}
	if allocation.Status != core.AllocationPending || allocation.Generation != generation {
		return core.ErrConflict
	}
	if allocation.SessionID != sessionID || !core.CancellationMatches(ctx, &allocation) {
		return core.ErrConflict
	}
	return s.deleteObservedAllocation(ctx, record, &allocation)
}

func (s *Store) ClaimNext(ctx context.Context, pool, runnerID string, lease time.Duration) (*core.Allocation, bool, error) {
	return s.ClaimNextAuthorized(ctx, pool, runnerID, lease, nil)
}

func (s *Store) ClaimNextAuthorized(ctx context.Context, pool, runnerID string, lease time.Duration, authorize func(context.Context, core.WorkloadIdentityGrant) (bool, error)) (*core.Allocation, bool, error) {
	runner, err := s.GetRunner(ctx, runnerID)
	if err != nil {
		return nil, false, err
	}
	if !core.CheckRunnerFence(ctx, runner) || runner.Pool != pool || runner.ID != runnerID || lease <= 0 || !core.AllocationAllowed(ctx, runner, core.AllocationLeased, nil) {
		return nil, false, core.ErrUnauthorized
	}
	// NotIn intentionally includes legacy rows without a materialized status.
	// Capability authorization remains a post-decryption check so older DinD
	// allocations without query labels cannot be starved during migration.
	selector := labelResource + "=allocation," + labelPoolHash + "=" + hashName(pool) +
		"," + labelStatus + " notin (claimed,running,completed,failed)"
	records, err := s.kv.List(ctx, kvstore.Query{
		Kind:          kvstore.KindSecret,
		Namespace:     s.namespace,
		KeyPrefix:     allocationPrefix,
		LabelSelector: selector,
	})
	if err != nil {
		return nil, false, err
	}
	type candidate struct {
		record     kvstore.Record
		document   secretDocument
		allocation core.Allocation
	}
	var candidates []candidate
	for _, record := range records {
		var document secretDocument
		if json.Unmarshal(record.Value, &document) != nil ||
			document.Metadata.Labels[labelResource] != "allocation" ||
			document.Metadata.Labels[labelPoolHash] != hashName(pool) {
			continue
		}
		var allocation core.Allocation
		if json.Unmarshal(document.Data[dataKey], &allocation) == nil {
			candidates = append(candidates, candidate{record: record, document: document, allocation: allocation})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].allocation.CreatedAt.Before(candidates[j].allocation.CreatedAt)
	})
	retry := runner.Status == core.RunnerClaiming
	for i := range candidates {
		item := &candidates[i]
		allocation := item.allocation
		// A poll response can be lost after both records have committed.
		// Never let a retry reserve another session or inherit an older registration.
		if retry && (allocation.Status != core.AllocationLeased || allocation.RunnerID != runnerID ||
			allocation.ManagerID != runner.ManagerID || allocation.RunnerRegistration != core.RegistrationDigest(runner)) {
			continue
		}
		if allocation.SessionID == "" || item.record.Key != allocationName(allocation.SessionID) || !core.AllocationAllowed(ctx, runner, core.AllocationLeased, &allocation) || !runnerMatchesAllocation(runner, &allocation) {
			continue
		}
		now := s.now()
		initialWait := allocation.InitialWait()
		if initialWait && !now.Before(allocation.CreatedAt.Add(core.InitialClaimWait)) {
			continue
		}
		claimable := allocation.Status == core.AllocationPending || (allocation.Status == core.AllocationLeased && !now.Before(allocation.LeaseExpiresAt))
		if !claimable && !retry {
			continue
		}
		if grant := allocation.WorkloadIdentity; grant != nil {
			if authorize == nil {
				continue
			}
			allowed, err := authorize(ctx, *grant)
			if err != nil {
				return nil, false, err
			}
			if !allowed {
				continue
			}
		}
		if retry && !claimable {
			if err := s.checkClaimIsolation(ctx, &allocation, runner.ManagerID); err != nil {
				return nil, false, err
			}
			// Replay without extending the deadline. Delivery rechecks the lease
			// and runner before returning settings to the caller.
			if err := s.attachAllocationSettings(ctx, &allocation); err != nil {
				return nil, false, err
			}
			return &allocation, true, nil
		}
		if !retry {
			if err := s.changeRunnerStatus(ctx, runnerID, core.RunnerIdle, core.RunnerClaiming); err != nil {
				if errors.Is(err, core.ErrConflict) {
					return nil, false, nil
				}
				return nil, false, err
			}
		}
		// An expired retry uses the normal generation/token rotation below.
		// Only roll back a reservation made by this call.
		committed := false
		defer func() {
			if !retry && !committed {
				_ = s.changeRunnerStatus(context.WithoutCancel(ctx), runnerID, core.RunnerClaiming, core.RunnerIdle)
			}
		}()
		leaseID, err := randomToken(24)
		if err != nil {
			return nil, false, err
		}
		if allocation.Status == core.AllocationLeased {
			token, err := randomToken(32)
			if err != nil {
				return nil, false, err
			}
			digest := sha256.Sum256([]byte(token))
			allocation.RuntimeToken = token
			allocation.RuntimeTokenHash = hex.EncodeToString(digest[:])
			allocation.Generation++
		}
		if allocation.AllocationID == "" {
			allocation.AllocationID = rand.Text()
		}
		if allocation.Generation < 1 {
			allocation.Generation = 1
		}
		allocation.Status = core.AllocationLeased
		allocation.ManagerID = runner.ManagerID
		allocation.RunnerID = runnerID
		allocation.RunnerRegistration = core.RegistrationDigest(runner)
		allocation.LeaseID = leaseID
		now = s.now()
		allocation.LeaseExpiresAt = now.Add(lease)
		allocation.Attempts++
		allocation.UpdatedAt = now
		raw, err := s.encodeResource(ctx, &allocation)
		if err != nil {
			return nil, false, err
		}
		item.document.Data[dataKey] = raw
		addSessionRunnerQueryLabels(item.document.Metadata.Labels, &allocation)
		item.record.Labels = item.document.Metadata.Labels
		item.record.Value, _ = json.Marshal(item.document)
		fresh, err := s.GetRunner(ctx, runnerID)
		if err != nil || fresh.Status != core.RunnerClaiming || allocation.RunnerRegistration != core.RegistrationDigest(fresh) || !core.AllocationAllowed(ctx, fresh, core.AllocationLeased, &allocation) || !runnerMatchesAllocation(fresh, &allocation) {
			return nil, false, core.ErrConflict
		}
		if err := s.checkClaimIsolation(ctx, &allocation, fresh.ManagerID); err != nil {
			return nil, false, err
		}
		if initialWait && !s.now().Before(allocation.CreatedAt.Add(core.InitialClaimWait)) {
			return nil, false, nil
		}
		if _, err := s.kv.Update(ctx, item.record); errors.Is(err, kvstore.ErrConflict) {
			return nil, false, nil
		} else if err != nil {
			// The write may have committed despite a transport/replication error.
			// Keep the runner fenced against deletion until reconciliation resolves it.
			committed = true
			return nil, false, err
		}
		committed = true
		if err := s.attachAllocationSettings(ctx, &allocation); err != nil {
			return nil, false, err
		}
		return &allocation, true, nil
	}
	return nil, false, nil
}

func (s *Store) checkClaimIsolation(ctx context.Context, allocation *core.Allocation, managerID string) error {
	if _, pinned := allocation.Requirements[core.NativeIsolationLabel]; pinned {
		// Legacy allocations without an authorized manager must never claim isolation.
		if len(allocation.AuthorizedManagerIDs) == 0 || !core.ValidNativeIsolationLabels(allocation.Requirements) {
			return core.ErrUnauthorized
		}
		manager, err := s.GetManager(ctx, managerID)
		if err != nil {
			return err
		}
		if manager.ID != managerID || !manager.Enabled || manager.Draining || !core.NativeIsolationMatches(allocation.Requirements, manager) {
			return core.ErrUnauthorized
		}
	}
	return nil
}

func runnerMatchesAllocation(runner *core.Runner, allocation *core.Allocation) bool {
	if runner == nil || allocation == nil {
		return false
	}
	if len(allocation.AuthorizedManagerIDs) > 0 && !managerIDAllowed(runner.ManagerID, allocation.AuthorizedManagerIDs) {
		return false
	}
	if !allocation.WorkloadIdentity.Matches(runner.ManagerID, runner.WorkloadIdentity) {
		return false
	}
	// DinD changes the Pod shape and cannot be enabled after a stock runner has
	// started. Treat omitted values as false for records created before
	// capability-aware matching was introduced.
	return capabilityEnabled(runner.Capabilities, "dind") == capabilityEnabled(allocation.Requirements, "dind")
}

func managerIDAllowed(managerID string, allowed []string) bool {
	for _, candidate := range allowed {
		if candidate == managerID {
			return true
		}
	}
	return false
}

func capabilityEnabled(values map[string]string, name string) bool {
	return strings.EqualFold(values[name], "true")
}

func (s *Store) Acknowledge(ctx context.Context, sessionID, runnerID, leaseID string) (*core.Allocation, error) {
	return s.transitionLease(ctx, sessionID, runnerID, leaseID, core.AllocationClaimed, "")
}

func (s *Store) Fail(ctx context.Context, sessionID, runnerID, leaseID string) (*core.Allocation, error) {
	return s.transitionLease(ctx, sessionID, runnerID, leaseID, core.AllocationPending, "failed")
}

func (s *Store) transitionLease(ctx context.Context, sessionID, runnerID, leaseID string, status core.AllocationStatus, _ string) (*core.Allocation, error) {
	for attempts := 0; attempts < 5; attempts++ {
		var allocation core.Allocation
		record, err := s.get(ctx, allocationName(sessionID), &allocation)
		if err != nil {
			return nil, err
		}
		runner, err := s.GetRunner(ctx, runnerID)
		if err != nil || allocation.SessionID != sessionID || runner.ID != runnerID || !core.AllocationAllowed(ctx, runner, status, &allocation) || !runnerMatchesAllocation(runner, &allocation) {
			return nil, core.ErrConflict
		}
		if status == core.AllocationClaimed && allocation.RunnerID == runnerID && allocation.LeaseID == leaseID &&
			(allocation.Status == core.AllocationClaimed || allocation.Status == core.AllocationRunning) {
			// The allocation CAS and runner CAS are separate writes. If the first
			// acknowledge committed the allocation but the runner update failed,
			// accept the same fenced request again and finish the runner transition.
			if err := s.changeRunnerStatusOrAlready(ctx, runnerID, core.RunnerClaiming, core.RunnerRunning); err != nil {
				return nil, err
			}
			return &allocation, nil
		}
		if allocation.RunnerID != runnerID || allocation.LeaseID != leaseID || allocation.Status != core.AllocationLeased {
			return nil, core.ErrConflict
		}
		if runner.Status != core.RunnerClaiming || !s.now().Before(allocation.LeaseExpiresAt) {
			return nil, core.ErrConflict
		}
		allocation.Status = status
		allocation.UpdatedAt = s.now()
		if status == core.AllocationPending {
			token, err := randomToken(32)
			if err != nil {
				return nil, err
			}
			digest := sha256.Sum256([]byte(token))
			allocation.RuntimeToken, allocation.RuntimeTokenHash = token, hex.EncodeToString(digest[:])
			allocation.ManagerID = ""
			allocation.RunnerRegistration = ""
			allocation.RunnerID, allocation.LeaseID = "", ""
			allocation.LeaseExpiresAt = time.Time{}
			allocation.Generation++
			if allocation.Attempts >= core.MaxStartAttempts {
				allocation.Status = core.AllocationFailed
			}
		}
		raw, err := s.encodeResource(ctx, &allocation)
		if err != nil {
			return nil, err
		}
		var document secretDocument
		if err := json.Unmarshal(record.Value, &document); err != nil {
			return nil, err
		}
		document.Data[dataKey] = raw
		addSessionRunnerQueryLabels(document.Metadata.Labels, &allocation)
		record.Labels = document.Metadata.Labels
		record.Value, _ = json.Marshal(document)
		if _, err := s.kv.Update(ctx, record); errors.Is(err, kvstore.ErrConflict) {
			continue
		} else if err != nil {
			return nil, err
		}
		target := core.RunnerRunning
		if status == core.AllocationPending {
			target = core.RunnerIdle
			if allocation.WorkloadIdentity != nil {
				target = core.RunnerDraining
			}
		}
		if err := s.changeRunnerStatusOrAlready(ctx, runnerID, core.RunnerClaiming, target); err != nil {
			return nil, err
		}
		return &allocation, nil
	}
	return nil, core.ErrConflict
}

func randomToken(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

var _ core.Store = (*Store)(nil)

func ValidateSubject(kind core.SubjectType, id string) error {
	if (kind != core.SubjectUser && kind != core.SubjectTeam) || id == "" {
		return fmt.Errorf("subject_type must be user or team and subject_id is required")
	}
	return nil
}

// CommitManager compares the complete authorized snapshot except liveness.
// A heartbeat may race a configuration change but must not be rolled back.
func (s *Store) CommitManager(ctx context.Context, expected, next *core.Manager) error {
	if expected == nil || expected.ID == "" {
		return core.ErrConflict
	}
	name := managerName(expected.ID)
	var current core.Manager
	record, err := s.get(ctx, name, &current)
	if err != nil {
		return err
	}
	before := *expected
	before.AllocationBlocked = current.AllocationBlocked
	before.LastHeartbeatAt = current.LastHeartbeatAt
	if !reflect.DeepEqual(before, current) {
		return core.ErrConflict
	}
	if next == nil {
		err = s.kv.Delete(ctx, kvstore.KindSecret, s.namespace, name, record.Version)
		if errors.Is(err, kvstore.ErrConflict) {
			return core.ErrConflict
		}
		return err
	}
	if next.ID != before.ID || next.OwnerID != before.OwnerID || next.Scope != before.Scope {
		return core.ErrConflict
	}
	if before.RegistrationTokenHash != "" && next.RegistrationTokenHash == "" && !s.now().Before(before.RegistrationExpiresAt) {
		return core.ErrConflict
	}
	next.AllocationBlocked = current.AllocationBlocked
	next.LastHeartbeatAt = current.LastHeartbeatAt
	next.CreatedAt = current.CreatedAt
	next.UpdatedAt = s.now()
	var document secretDocument
	if err = json.Unmarshal(record.Value, &document); err != nil {
		return err
	}
	document.Data[dataKey], err = s.encodeResource(ctx, next)
	if err != nil {
		return err
	}
	record.Value, err = json.Marshal(document)
	if err != nil {
		return err
	}
	_, err = s.kv.Update(ctx, record)
	if errors.Is(err, kvstore.ErrConflict) {
		return core.ErrConflict
	}
	return err
}

func (s *Store) WithPoolLock(ctx context.Context, pool string, fn func(context.Context) error) error {
	if pool == "" {
		return core.ErrUnauthorized
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	// A notification wakes every idle runner in the pool. Queue contenders
	// locally so only one per store polls the distributed lock. Other pools
	// can proceed while this one is waiting on storage.
	s.poolMu.Lock()
	if s.poolWaiters == nil {
		s.poolWaiters = make(map[string]*poolWaiters)
	}
	waiters := s.poolWaiters[pool]
	if waiters == nil {
		waiters = &poolWaiters{slot: make(chan struct{}, 1)}
		s.poolWaiters[pool] = waiters
	}
	waiters.refs++
	s.poolMu.Unlock()
	defer func() {
		s.poolMu.Lock()
		waiters.refs--
		if waiters.refs == 0 {
			delete(s.poolWaiters, pool)
		}
		s.poolMu.Unlock()
	}()

	select {
	case waiters.slot <- struct{}{}:
		defer func() { <-waiters.slot }()
	case <-ctx.Done():
		return ctx.Err()
	}

	// Use a distinct lock target from replication of the pool record itself.
	return kvstore.WithRecordLock(ctx, s.kv, kvstore.Record{Kind: kvstore.KindSecret, Namespace: s.namespace, Key: "session-pool-policy-" + hashName(pool)}, fn)
}
