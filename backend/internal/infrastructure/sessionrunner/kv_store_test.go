package sessionrunner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestDeletePendingAllocationFencesGenerationAndClaimOwnership(t *testing.T) {
	ctx := context.Background()
	store := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "retryable", Pool: "linux", Generation: 2}))
	require.ErrorIs(t, store.DeletePendingAllocation(testObservation(ctx, store, "retryable", false), "retryable", 1), core.ErrConflict)
	require.NoError(t, store.DeletePendingAllocation(testObservation(ctx, store, "retryable", false), "retryable", 2))
	_, err := store.GetAllocation(ctx, "retryable")
	require.ErrorIs(t, err, core.ErrNotFound)

	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "claimed", Pool: "linux", Generation: 1}))
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "linux"}))
	allocation, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner"), "linux", "runner", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "claimed", allocation.SessionID)
	require.ErrorIs(t, store.DeletePendingAllocation(testObservation(ctx, store, "claimed", false), "claimed", 1), core.ErrConflict)
	preserved, err := store.GetAllocation(ctx, "claimed")
	require.NoError(t, err)
	require.Equal(t, core.AllocationLeased, preserved.Status)
}

func TestKVStoreSecretListsUseResourceSelectors(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := NewStore(kvstore.NewKubernetesStore(client), "test")
	require.NoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Enabled: true}))
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux"}))
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux"}))

	_, err := store.ListManagers(ctx)
	require.NoError(t, err)
	_, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-a"), "linux", "runner-a", time.Minute)
	require.NoError(t, err)
	require.True(t, found)

	var selectors []labels.Selector
	for _, action := range client.Actions() {
		listAction, ok := action.(k8stesting.ListAction)
		if ok && action.GetResource().Resource == "secrets" {
			selectors = append(selectors, listAction.GetListRestrictions().Labels)
		}
	}
	require.Len(t, selectors, 2)
	require.True(t, selectors[0].Matches(labels.Set{labelResource: "manager"}))
	require.False(t, selectors[0].Matches(labels.Set{}))
	require.True(t, selectors[1].Matches(labels.Set{labelResource: "allocation", labelPoolHash: hashName("linux")}))
	require.False(t, selectors[1].Matches(labels.Set{labelResource: "allocation", labelPoolHash: hashName("other")}))
}

func TestKVStorePoolBindings(t *testing.T) {
	ctx := context.Background()
	store := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	require.NoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "manager-a", Enabled: true}))
	require.NoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}))
	require.NoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: "manager-a", Enabled: true}))
	supplier, err := store.GetPoolSupplier(ctx, "manager-a", "linux")
	require.NoError(t, err)
	require.Equal(t, 1, supplier.Weight)
	require.NoError(t, store.CreateBinding(ctx, &core.Binding{Pool: "linux", SubjectType: core.SubjectTeam, SubjectID: "org/team", Enabled: true, Weight: 10, MaxConcurrent: 3}))

	pools, err := store.ListLogicalPools(ctx)
	require.NoError(t, err)
	require.Len(t, pools, 1)
	bindings, err := store.ListBindings(ctx, "linux")
	require.NoError(t, err)
	require.Len(t, bindings, 1)
	require.Equal(t, "org/team", bindings[0].SubjectID)
	require.Equal(t, core.BindingRoleUse, bindings[0].Role)
	require.Equal(t, 3, bindings[0].MaxConcurrent)
	bindings[0].Role = core.BindingRoleManage
	require.NoError(t, store.UpdateBinding(ctx, bindings[0]))
	updatedBindings, err := store.ListBindings(ctx, "linux")
	require.NoError(t, err)
	require.Equal(t, core.BindingRoleManage, updatedBindings[0].Role)

}

func TestKVStoreAllocationRetainsBindingID(t *testing.T) {
	ctx := context.Background()
	store := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux", BindingID: "binding-alice"}))

	allocation, err := store.GetAllocation(ctx, "session-a")
	require.NoError(t, err)
	require.Equal(t, "binding-alice", allocation.BindingID)
}

func TestKVStoreManagerScopedInventoryAndLegacyBackfill(t *testing.T) {
	ctx := context.Background()
	backend := &versionedMemoryStore{records: make(map[string]kvstore.Record)}
	store := NewStore(backend, "test")
	for _, managerID := range []string{"manager-a", "manager-b"} {
		require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-" + managerID, ManagerID: managerID, Pool: "linux"}))
		require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-" + managerID, ManagerID: managerID, Pool: "linux"}))
	}

	// Simulate records written before the manager ownership label existed.
	for _, name := range []string{runnerName("runner-manager-a"), allocationName("session-manager-a")} {
		key := recordKey(kvstore.KindSecret, "test", name)
		record := backend.records[key]
		var document secretDocument
		require.NoError(t, json.Unmarshal(record.Value, &document))
		delete(document.Metadata.Labels, labelManagerHash)
		delete(record.Labels, labelManagerHash)
		record.Value, _ = json.Marshal(document)
		backend.records[key] = record
	}

	runners, err := store.ListManagerRunners(ctx, "manager-a")
	require.NoError(t, err)
	require.Len(t, runners, 1)
	require.Equal(t, "runner-manager-a", runners[0].ID)
	allocations, err := store.ListManagerAllocations(ctx, "manager-a")
	require.NoError(t, err)
	require.Len(t, allocations, 1)
	require.Equal(t, "session-manager-a", allocations[0].SessionID)

	for _, name := range []string{runnerName("runner-manager-a"), allocationName("session-manager-a")} {
		record := backend.records[recordKey(kvstore.KindSecret, "test", name)]
		require.Equal(t, hashName("manager-a"), record.Labels[labelManagerHash])
	}
}

func TestKVStorePoolBindingIsUniqueByPoolAndSubject(t *testing.T) {
	ctx := context.Background()
	store := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	first := &core.Binding{Pool: "linux", SubjectType: core.SubjectTeam, SubjectID: "org/team", Enabled: true}
	require.NoError(t, store.CreateBinding(ctx, first))
	require.NotEmpty(t, first.ID)

	duplicate := &core.Binding{Pool: "linux", SubjectType: core.SubjectTeam, SubjectID: "org/team", Enabled: true}
	require.ErrorIs(t, store.CreateBinding(ctx, duplicate), core.ErrConflict)
	require.NoError(t, store.CreateBinding(ctx, &core.Binding{Pool: "gpu", SubjectType: core.SubjectTeam, SubjectID: "org/team", Enabled: true}))
	require.NoError(t, store.CreateBinding(ctx, &core.Binding{Pool: "linux", SubjectType: core.SubjectUser, SubjectID: "org/team", Enabled: true}))
}

func TestKVStoreClaimIsAtomicAndFenced(t *testing.T) {
	ctx := context.Background()
	store := newVersionedTestStore(t)
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux"}))
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-b", ManagerID: "manager-b", Pool: "linux"}))
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux"}))

	var wg sync.WaitGroup
	results := make(chan *core.Allocation, 2)
	for _, runnerID := range []string{"runner-a", "runner-b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			allocation, ok, err := store.ClaimNext(testRunnerClaim(ctx, store, id), "linux", id, time.Minute)
			require.NoError(t, err)
			if ok {
				results <- allocation
			}
		}(runnerID)
	}
	wg.Wait()
	close(results)
	claimed := make([]*core.Allocation, 0, 1)
	for allocation := range results {
		claimed = append(claimed, allocation)
	}
	require.Len(t, claimed, 1)

	allocation := claimed[0]
	_, err := store.Acknowledge(testRunnerResult(ctx, store, "stale-runner", allocation, core.AllocationClaimed), allocation.SessionID, "stale-runner", allocation.LeaseID)
	require.ErrorIs(t, err, core.ErrConflict)
	acked, err := store.Acknowledge(testRunnerResult(ctx, store, allocation.RunnerID, allocation, core.AllocationClaimed), allocation.SessionID, allocation.RunnerID, allocation.LeaseID)
	require.NoError(t, err)
	require.Equal(t, core.AllocationClaimed, acked.Status)
}

type failRunnerUpdateOnceStore struct {
	kvstore.Store
	mu        sync.Mutex
	runnerKey string
	armed     bool
}

func (s *failRunnerUpdateOnceStore) Update(ctx context.Context, record kvstore.Record) (kvstore.Record, error) {
	s.mu.Lock()
	if s.armed && record.Key == s.runnerKey {
		s.armed = false
		s.mu.Unlock()
		return kvstore.Record{}, errors.New("injected runner update failure")
	}
	s.mu.Unlock()
	return s.Store.Update(ctx, record)
}

func TestAcknowledgeRetryRepairsRunnerAfterAllocationCommit(t *testing.T) {
	ctx := context.Background()
	backend := &failRunnerUpdateOnceStore{
		Store:     &versionedMemoryStore{records: make(map[string]kvstore.Record)},
		runnerKey: runnerName("runner-a"),
	}
	store := NewStore(backend, "test")
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux"}))
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux"}))
	allocation, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-a"), "linux", "runner-a", time.Minute)
	require.NoError(t, err)
	require.True(t, found)

	backend.mu.Lock()
	backend.armed = true
	backend.mu.Unlock()
	_, err = store.Acknowledge(testRunnerResult(ctx, store, allocation.RunnerID, allocation, core.AllocationClaimed), allocation.SessionID, allocation.RunnerID, allocation.LeaseID)
	require.ErrorContains(t, err, "injected runner update failure")
	committed, err := store.GetAllocation(ctx, allocation.SessionID)
	require.NoError(t, err)
	require.Equal(t, core.AllocationClaimed, committed.Status)
	runner, err := store.GetRunner(ctx, allocation.RunnerID)
	require.NoError(t, err)
	require.Equal(t, core.RunnerClaiming, runner.Status)

	repaired, err := store.Acknowledge(testRunnerResult(ctx, store, allocation.RunnerID, allocation, core.AllocationClaimed), allocation.SessionID, allocation.RunnerID, allocation.LeaseID)
	require.NoError(t, err)
	require.Equal(t, core.AllocationClaimed, repaired.Status)
	runner, err = store.GetRunner(ctx, allocation.RunnerID)
	require.NoError(t, err)
	require.Equal(t, core.RunnerRunning, runner.Status)
	_, err = store.Acknowledge(testRunnerResult(ctx, store, "stale-runner", allocation, core.AllocationClaimed), allocation.SessionID, "stale-runner", allocation.LeaseID)
	require.ErrorIs(t, err, core.ErrConflict)
	_, err = store.Acknowledge(testRunnerResult(ctx, store, allocation.RunnerID, allocation, core.AllocationClaimed), allocation.SessionID, allocation.RunnerID, "stale-lease")
	require.ErrorIs(t, err, core.ErrConflict)
}

func TestKVStoreExpiredLeaseCanBeReclaimed(t *testing.T) {
	ctx := context.Background()
	store := newVersionedTestStore(t)
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux"}))
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-b", ManagerID: "manager-b", Pool: "linux"}))
	now := time.Now().UTC()
	store.now = func() time.Time { return now }
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux"}))
	first, ok, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-a"), "linux", "runner-a", time.Second)
	require.NoError(t, err)
	require.True(t, ok)

	now = now.Add(2 * time.Second)
	second, ok, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-b"), "linux", "runner-b", time.Second)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotEqual(t, first.LeaseID, second.LeaseID)
	require.Equal(t, first.Generation+1, second.Generation)
	require.NotEqual(t, first.RuntimeToken, second.RuntimeToken)
	require.ErrorIs(t, store.MarkStarted(ctx, first.SessionID, first.Generation), core.ErrConflict)
	require.Equal(t, "runner-b", second.RunnerID)
	replayed, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-a"), "linux", "runner-a", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
	require.Nil(t, replayed)
	_, err = store.Acknowledge(testRunnerResult(ctx, store, first.RunnerID, first, core.AllocationClaimed), first.SessionID, first.RunnerID, first.LeaseID)
	require.True(t, errors.Is(err, core.ErrConflict))
}

func TestKVStoreClaimMatchesDinDCapability(t *testing.T) {
	ctx := context.Background()
	store := newVersionedTestStore(t)
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{
		ID: "plain-runner", ManagerID: "manager-a", Pool: "linux",
		Capabilities: map[string]string{"dind": "false"},
	}))
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{
		ID: "dind-runner", ManagerID: "manager-a", Pool: "linux",
		Capabilities: map[string]string{"dind": "true"},
	}))
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{
		SessionID: "docker-session", Pool: "linux",
		Requirements: map[string]string{"dind": "true"},
	}))

	_, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "plain-runner"), "linux", "plain-runner", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
	allocation, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "dind-runner"), "linux", "dind-runner", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "docker-session", allocation.SessionID)
}

func TestKVStoreClaimOnlyUsesAuthorizedManagers(t *testing.T) {
	ctx := context.Background()
	store := newVersionedTestStore(t)
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux"}))
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-b", ManagerID: "manager-b", Pool: "linux"}))
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{
		SessionID: "session-a", Pool: "linux", AuthorizedManagerIDs: []string{"manager-a"},
	}))

	_, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-b"), "linux", "runner-b", time.Minute)
	require.NoError(t, err)
	require.False(t, found)

	allocation, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-a"), "linux", "runner-a", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "manager-a", allocation.ManagerID)
}

func newVersionedTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(&versionedMemoryStore{records: make(map[string]kvstore.Record)}, "test")
}

type versionedMemoryStore struct {
	mu      sync.Mutex
	records map[string]kvstore.Record
}

func recordKey(kind kvstore.Kind, namespace, key string) string {
	return string(kind) + "\x00" + namespace + "\x00" + key
}

func cloneRecord(record kvstore.Record) kvstore.Record {
	record.Value = append([]byte(nil), record.Value...)
	return record
}

func (s *versionedMemoryStore) Create(_ context.Context, record kvstore.Record) (kvstore.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := recordKey(record.Kind, record.Namespace, record.Key)
	if _, exists := s.records[key]; exists {
		return kvstore.Record{}, kvstore.ErrConflict
	}
	record.Version = 1
	s.records[key] = cloneRecord(record)
	return cloneRecord(record), nil
}

func (s *versionedMemoryStore) Update(_ context.Context, record kvstore.Record) (kvstore.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := recordKey(record.Kind, record.Namespace, record.Key)
	current, exists := s.records[key]
	if !exists || current.Version != record.Version {
		return kvstore.Record{}, kvstore.ErrConflict
	}
	record.Version++
	s.records[key] = cloneRecord(record)
	return cloneRecord(record), nil
}

func (s *versionedMemoryStore) Get(_ context.Context, kind kvstore.Kind, namespace, key string) (kvstore.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, exists := s.records[recordKey(kind, namespace, key)]
	if !exists {
		return kvstore.Record{}, kvstore.ErrNotFound
	}
	return cloneRecord(record), nil
}

func (s *versionedMemoryStore) Delete(_ context.Context, kind kvstore.Kind, namespace, key string, version int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mapKey := recordKey(kind, namespace, key)
	record, exists := s.records[mapKey]
	if !exists {
		return kvstore.ErrNotFound
	}
	if record.Version != version {
		return kvstore.ErrConflict
	}
	delete(s.records, mapKey)
	return nil
}

func (s *versionedMemoryStore) List(_ context.Context, query kvstore.Query) ([]kvstore.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	selector, err := labels.Parse(query.LabelSelector)
	if err != nil {
		return nil, err
	}
	result := make([]kvstore.Record, 0)
	for _, record := range s.records {
		if record.Kind == query.Kind && record.Namespace == query.Namespace && strings.HasPrefix(record.Key, query.KeyPrefix) && selector.Matches(labels.Set(record.Labels)) {
			result = append(result, cloneRecord(record))
		}
	}
	return result, nil
}

func (s *versionedMemoryStore) Close() error { return nil }

func TestWorkloadIdentityRunnerClaimFences(t *testing.T) {
	ctx := context.Background()
	store := newVersionedTestStore(t)
	stock := func(id, manager, profile, revision string) {
		var identity *core.WorkloadIdentityRunner
		if profile != "" {
			identity = &core.WorkloadIdentityRunner{Profile: profile, Revision: revision}
		}
		require.NoError(t, store.CreateRunner(ctx, &core.Runner{
			ID: id, ManagerID: manager, Pool: "linux", WorkloadIdentity: identity,
		}))
	}
	stock("plain", "manager-a", "", "")
	stock("stale", "manager-a", "analytics", "old")
	stock("wrong-manager", "manager-b", "analytics", "current")
	stock("wrong-profile", "manager-a", "artifacts", "current")
	stock("matching", "manager-a", "analytics", "current")
	grant := core.WorkloadIdentityGrant{
		Subject:   core.WorkloadIdentitySubject{Profile: "analytics", Scope: core.SubjectTeam, UserID: "alice", TeamID: "data"},
		ManagerID: "manager-a", Revision: "current",
	}
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-wif", Pool: "linux", WorkloadIdentity: &grant}))

	for _, id := range []string{"plain", "stale", "wrong-manager", "wrong-profile"} {
		_, found, err := store.ClaimNextAuthorized(testRunnerClaim(ctx, store, id), "linux", id, time.Minute, func(context.Context, core.WorkloadIdentityGrant) (bool, error) {
			t.Fatal("mismatched runner invoked authorization")
			return false, nil
		})
		require.NoError(t, err)
		require.False(t, found, id)
	}

	_, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "matching"), "linux", "matching", time.Minute)
	require.NoError(t, err)
	require.False(t, found)

	_, found, err = store.ClaimNextAuthorized(testRunnerClaim(ctx, store, "matching"), "linux", "matching", time.Minute, func(context.Context, core.WorkloadIdentityGrant) (bool, error) {
		return false, nil
	})
	require.NoError(t, err)
	require.False(t, found)
	pending, err := store.GetAllocation(ctx, "session-wif")
	require.NoError(t, err)
	require.Equal(t, core.AllocationPending, pending.Status)
	require.Empty(t, pending.LeaseID)

	allocation, found, err := store.ClaimNextAuthorized(testRunnerClaim(ctx, store, "matching"), "linux", "matching", time.Minute, func(_ context.Context, actual core.WorkloadIdentityGrant) (bool, error) {
		require.Equal(t, grant, actual)
		return true, nil
	})
	require.NoError(t, err)
	require.True(t, found)
	// A lost response must not allow replay after identity authorization is revoked.
	replayed, found, err := store.ClaimNextAuthorized(testRunnerClaim(ctx, store, "matching"), "linux", "matching", time.Minute, func(context.Context, core.WorkloadIdentityGrant) (bool, error) {
		return false, nil
	})
	require.NoError(t, err)
	require.False(t, found)
	require.Nil(t, replayed)
	_, err = store.Fail(testRunnerResult(ctx, store, "matching", allocation, core.AllocationPending), allocation.SessionID, "matching", allocation.LeaseID)
	require.NoError(t, err)
	runner, err := store.GetRunner(ctx, "matching")
	require.NoError(t, err)
	require.Equal(t, core.RunnerDraining, runner.Status)

	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-plain", Pool: "linux"}))
	_, found, err = store.ClaimNext(testRunnerClaim(ctx, store, "stale"), "linux", "stale", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
	ordinary, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "plain"), "linux", "plain", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "session-plain", ordinary.SessionID)
}

func TestAllocationGrantsFenceRetryAndRecreation(t *testing.T) {
	ctx := context.Background()
	s := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	for _, id := range []string{"first", "second"} {
		require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: id, ManagerID: "manager", Pool: "linux", TokenHash: id}))
	}
	enqueue := func() {
		require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "linux", Generation: 1, RuntimeToken: "initial"}))
	}
	enqueue()
	before, _ := s.GetAllocation(ctx, "session")
	cancel := core.WithCancellation(ctx, before)
	_, _, err := s.ClaimNext(ctx, "linux", "first", time.Minute)
	require.Error(t, err)
	claim := func(id string) *core.Allocation {
		a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, id), "linux", id, time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		return a
	}
	a := claim("first")
	ack := testRunnerResult(ctx, s, "first", a, core.AllocationClaimed)
	_, err = s.Fail(ack, "session", "first", a.LeaseID)
	require.Error(t, err)
	require.Error(t, s.DeleteAllocation(cancel, "session"))
	_, err = s.Fail(testRunnerResult(ctx, s, "first", a, core.AllocationPending), "session", "first", a.LeaseID)
	require.NoError(t, err)
	b := claim("second")
	require.Greater(t, b.Generation, a.Generation)
	require.NotEqual(t, b.RuntimeToken, a.RuntimeToken)
	_, err = s.Acknowledge(ack, "session", "first", a.LeaseID)
	require.Error(t, err)
	for _, old := range []*core.Allocation{a, b} {
		wrong := *old
		wrong.Generation--
		_, err = s.Acknowledge(testRunnerResult(ctx, s, "second", &wrong, core.AllocationClaimed), "session", "second", b.LeaseID)
		require.Error(t, err)
	}
	_, err = s.Acknowledge(testRunnerResult(ctx, s, "second", b, core.AllocationClaimed), "session", "second", b.LeaseID)
	require.NoError(t, err)
	require.NoError(t, s.DeleteAllocation(testObservation(ctx, s, "session", false), "session"))
	enqueue()
	require.Error(t, s.DeleteAllocation(cancel, "session"))
	replacement, err := s.GetAllocation(ctx, "session")
	require.NoError(t, err)
	require.NotEqual(t, a.AllocationID, replacement.AllocationID)
}

func TestManagerCommitFencesReplayAndReplacement(t *testing.T) {
	ctx := context.Background()
	store := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	m := &core.Manager{ID: "fixture", Scope: core.ManagerScopeUser, OwnerID: "alice", RegistrationTokenHash: "pending", RegistrationExpiresAt: time.Now().Add(time.Minute)}
	require.NoError(t, store.CreateManager(ctx, m))
	before, err := store.GetManager(ctx, m.ID)
	require.NoError(t, err)
	next := *before
	next.RegistrationTokenHash = ""
	next.ConnectionTokenHash = "used"
	next.Enabled = true
	require.NoError(t, store.CommitManager(ctx, before, &next))
	require.ErrorIs(t, store.CommitManager(ctx, before, &next), core.ErrConflict)
	require.ErrorIs(t, store.CommitManager(ctx, before, nil), core.ErrConflict)
	current, err := store.GetManager(ctx, m.ID)
	require.NoError(t, err)
	require.NoError(t, store.DeleteManager(ctx, m.ID))
	m.OwnerID = "bob"
	require.NoError(t, store.CreateManager(ctx, m))
	require.ErrorIs(t, store.CommitManager(ctx, current, &next), core.ErrConflict)
	require.ErrorIs(t, store.CommitManager(ctx, current, nil), core.ErrConflict)
}

func TestNativeIsolationClaimRechecksPinnedManager(t *testing.T) {
	for _, policy := range []string{"linux-v1", "darwin-v1"} {
		t.Run(policy, func(t *testing.T) {
			ctx := context.Background()
			store := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
			labels := map[string]string{core.NativeIsolationLabel: policy}
			manager := &core.Manager{ID: "manager", Enabled: true, Labels: labels}
			require.NoError(t, store.CreateManager(ctx, manager))
			require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "linux", Capabilities: labels}))
			require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "linux", Requirements: labels, AuthorizedManagerIDs: []string{"manager"}}))
			manager.Labels = map[string]string{core.NativeIsolationLabel: map[string]string{"linux-v1": "darwin-v1", "darwin-v1": "linux-v1"}[policy]}
			require.NoError(t, store.UpdateManager(ctx, manager))
			_, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner"), "linux", "runner", time.Minute)
			require.ErrorIs(t, err, core.ErrUnauthorized)
			require.False(t, found)
			manager.Labels = labels
			require.NoError(t, store.UpdateManager(ctx, manager))
			_, found, err = store.ClaimNext(testRunnerClaim(ctx, store, "runner"), "linux", "runner", time.Minute)
			require.NoError(t, err)
			require.True(t, found)
		})
	}
}

func TestNativeIsolationLegacyClaimDenied(t *testing.T) {
	ctx := context.Background()
	store := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	labels := map[string]string{core.NativeIsolationLabel: "darwin-v1"}
	require.NoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager", Enabled: true, Labels: labels}))
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool", Requirements: labels}))
	_, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner"), "pool", "runner", time.Minute)
	require.ErrorIs(t, err, core.ErrUnauthorized)
	require.False(t, found)
}

func TestClaimRetryOnlyReissuesOwnLease(t *testing.T) {
	ctx := context.Background()
	store := newVersionedTestStore(t)
	now := time.Now().UTC()
	store.now = func() time.Time { return now }
	require.NoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "linux"}))
	claim := func() *core.Allocation {
		a, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner"), "linux", "runner", time.Minute)
		require.NoError(t, err)
		require.True(t, found)
		return a
	}
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "first", Pool: "linux", RuntimeToken: "original"}))
	first := claim()
	require.NoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "second", Pool: "linux"}))
	now = now.Add(time.Second)
	retry := claim()
	require.Equal(t, first.LeaseID, retry.LeaseID)
	require.True(t, first.LeaseExpiresAt.Equal(retry.LeaseExpiresAt))
	require.Equal(t, first.Attempts, retry.Attempts)

	now = first.LeaseExpiresAt
	next := claim()
	require.Equal(t, first.SessionID, next.SessionID)
	require.Equal(t, first.Generation+1, next.Generation)
	require.NotEqual(t, first.LeaseID, next.LeaseID)
	require.NotEqual(t, first.RuntimeToken, next.RuntimeToken)
	_, err := store.Acknowledge(testRunnerResult(ctx, store, "runner", first, core.AllocationClaimed), first.SessionID, "runner", first.LeaseID)
	require.ErrorIs(t, err, core.ErrConflict)
	second, err := store.GetAllocation(ctx, "second")
	require.NoError(t, err)
	require.Equal(t, core.AllocationPending, second.Status)

	// A replacement registration must not inherit the lease even with the same ID.
	replacement, err := store.GetRunner(ctx, "runner")
	require.NoError(t, err)
	replacement.CreatedAt = now
	require.NoError(t, store.update(ctx, runnerName("runner"), replacement))
	replayed, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner"), "linux", "runner", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
	require.Nil(t, replayed)
}
