package sessionrunner

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type resolverStore struct {
	Store
	managers  []*Manager
	pools     []*LogicalPool
	suppliers []*PoolSupplier
	bindings  []*Binding
}

type resolverLiveness map[string]bool

func directManager(id string) *Manager {
	return &Manager{ID: id, Enabled: true, Capabilities: []string{CapabilityRunnerClaimV1, CapabilityDirectRuntimeV1}}
}

func (l resolverLiveness) IsManagerConnected(_ context.Context, managerID string) (bool, error) {
	return l[managerID], nil
}

func (s *resolverStore) ListManagers(context.Context) ([]*Manager, error) { return s.managers, nil }
func (s *resolverStore) ListLogicalPools(context.Context) ([]*LogicalPool, error) {
	return s.pools, nil
}
func (s *resolverStore) ListPoolSuppliers(context.Context) ([]*PoolSupplier, error) {
	return s.suppliers, nil
}
func (s *resolverStore) ListBindings(context.Context, string) ([]*Binding, error) {
	for _, binding := range s.bindings {
		// Match the persistent store's compatibility behavior for bindings
		// created before roles were introduced.
		if binding.Role == "" {
			binding.Role = BindingRoleUse
		}
	}
	return s.bindings, nil
}

func TestResolverRequiresBindingAndSelectsPool(t *testing.T) {
	now := time.Now().UTC()
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true, LastHeartbeatAt: now}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true, Labels: map[string]string{"arch": "amd64"}}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings:  []*Binding{{Pool: "linux", SubjectType: SubjectTeam, SubjectID: "org/team", Enabled: true}},
	}
	resolver := NewResolver(store, time.Minute)
	resolver.now = func() time.Time { return now }
	pool, err := resolver.Resolve(context.Background(), Subject{Type: SubjectTeam, ID: "org/team"}, "linux", map[string]string{"allocator.arch": "amd64"})
	require.NoError(t, err)
	require.Equal(t, "linux", pool.Pool.Name)
	require.Equal(t, SubjectTeam, pool.Binding.SubjectType)

	_, err = resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "bob"}, "linux", nil)
	require.Error(t, err)
}

func TestResolveRouteReturnsSealedAuthorizedRoute(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{directManager("manager-a"), directManager("manager-b")},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}, {Pool: "private", ManagerID: "manager-b", Enabled: true}},
		bindings:  []*Binding{{ID: "binding-alice", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
	}

	route, err := NewResolver(store, 0).ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{})
	require.NoError(t, err)
	require.NotNil(t, route)
	require.Equal(t, "linux", route.PoolName())
	require.Equal(t, "binding-alice", route.BindingID())
	require.Equal(t, []string{"manager-a"}, []string{route.Managers()[0].ID})
	require.Equal(t, "manager-a", route.SelectedManager().ID)

	managers := route.Managers()
	managers = append(managers, store.managers[1])
	require.Len(t, managers, 2)
	require.Len(t, route.Managers(), 1, "callers must not be able to add managers to an authorized route")
}

func TestResolveRouteSelectsSupplierByWeight(t *testing.T) {
	store := &resolverStore{
		managers: []*Manager{directManager("manager-b"), directManager("manager-a")},
		pools:    []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{
			{Pool: "linux", ManagerID: "manager-a", Enabled: true, Weight: 1},
			{Pool: "linux", ManagerID: "manager-b", Enabled: true, Weight: 9},
		},
		bindings: []*Binding{{ID: "binding-alice", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
	}
	resolver := NewResolver(store, 0)
	resolver.randomFloat64 = func() float64 { return 0 }
	route, err := resolver.ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{RequestedPool: "linux"})
	require.NoError(t, err)
	require.Equal(t, "manager-a", route.SelectedManager().ID)
	require.Equal(t, []string{"manager-a", "manager-b"}, []string{route.Managers()[0].ID, route.Managers()[1].ID})

	resolver.randomFloat64 = func() float64 { return 0.99 }
	route, err = resolver.ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{RequestedPool: "linux"})
	require.NoError(t, err)
	require.Equal(t, "manager-b", route.SelectedManager().ID)

	resolver.randomFloat64 = func() float64 { return 0.99 }
	route, err = resolver.ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{RequestedPool: "linux", RequiredManagerID: "manager-a"})
	require.NoError(t, err)
	require.Equal(t, "manager-a", route.SelectedManager().ID, "an explicit manager must bypass supplier weighting")
}

func TestResolveRouteTreatsLegacySupplierWeightAsOne(t *testing.T) {
	store := &resolverStore{
		managers: []*Manager{directManager("manager-a"), directManager("manager-b")},
		pools:    []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{
			{Pool: "linux", ManagerID: "manager-a", Enabled: true},
			{Pool: "linux", ManagerID: "manager-b", Enabled: true, Weight: 1},
		},
		bindings: []*Binding{{ID: "binding-alice", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
	}
	resolver := NewResolver(store, 0)
	resolver.randomFloat64 = func() float64 { return 0.75 }
	route, err := resolver.ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{RequestedPool: "linux"})
	require.NoError(t, err)
	require.Equal(t, "manager-b", route.SelectedManager().ID)
}

func TestResolveRouteRejectsManagerWithoutDirectRuntimeCapabilities(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "legacy-manager", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "legacy-manager", Enabled: true}},
		bindings:  []*Binding{{ID: "binding-alice", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
	}

	route, err := NewResolver(store, 0).ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{})
	require.NoError(t, err)
	require.Nil(t, route, "a manager that cannot host direct runtimes must fail closed")

	store.managers[0].Capabilities = []string{CapabilityRunnerClaimV1, CapabilityDirectRuntimeV1}
	route, err = NewResolver(store, 0).ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{})
	require.NoError(t, err)
	require.NotNil(t, route)
}

func TestResolveRouteUsesLocalOnlyWhenNoWeightedPoolIsEligible(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{directManager("manager-a")},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings:  []*Binding{{ID: "binding-alice", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
	}
	resolver := NewResolver(store, 0).WithLocalFallback(true)
	subject := Subject{Type: SubjectUser, ID: "alice"}

	route, err := resolver.ResolveRoute(context.Background(), subject, RouteRequest{})
	require.NoError(t, err)
	require.Equal(t, RouteKindPool, route.Kind(), "an eligible pool must always outrank local")

	store.bindings = nil
	route, err = resolver.ResolveRoute(context.Background(), subject, RouteRequest{})
	require.NoError(t, err)
	require.Equal(t, RouteKindLocal, route.Kind())
	require.Empty(t, route.PoolName())
	require.Empty(t, route.BindingID())
}

func TestResolveRouteDoesNotUseLocalForExplicitSelection(t *testing.T) {
	resolver := NewResolver(&resolverStore{}, 0).WithLocalFallback(true)
	subject := Subject{Type: SubjectUser, ID: "alice"}

	route, err := resolver.ResolveRoute(context.Background(), subject, RouteRequest{RequestedPool: "private"})
	require.Error(t, err)
	require.Nil(t, route)

	route, err = resolver.ResolveRoute(context.Background(), subject, RouteRequest{Tags: map[string]string{"allocator.region": "west"}})
	require.NoError(t, err)
	require.Nil(t, route)
}

func TestResolveRouteConstrainsExplicitManagerThroughSuppliedAuthorizedPool(t *testing.T) {
	store := &resolverStore{
		managers: []*Manager{directManager("manager-a"), directManager("manager-b")},
		pools:    []*LogicalPool{{Name: "high", Enabled: true}, {Name: "manager-pool", Enabled: true}},
		suppliers: []*PoolSupplier{
			{Pool: "high", ManagerID: "manager-b", Enabled: true},
			{Pool: "manager-pool", ManagerID: "manager-a", Enabled: true},
		},
		bindings: []*Binding{
			{ID: "high-binding", Pool: "high", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, Weight: 100},
			{ID: "manager-binding", Pool: "manager-pool", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, Weight: 10},
		},
	}

	route, err := NewResolver(store, 0).ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{RequiredManagerID: "manager-a"})
	require.NoError(t, err)
	require.NotNil(t, route)
	require.Equal(t, "manager-pool", route.PoolName())
	require.Equal(t, []string{"manager-a"}, []string{route.Managers()[0].ID})

	route, err = NewResolver(store, 0).WithLocalFallback(true).ResolveRoute(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, RouteRequest{RequiredManagerID: "missing"})
	require.NoError(t, err)
	require.Nil(t, route, "an explicit manager must never fall back to local")
}

func TestResolverManageBindingDoesNotGrantUseAccess(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings: []*Binding{{
			Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice",
			Role: BindingRoleManage, Enabled: true,
		}},
	}
	resolver := NewResolver(store, 0)
	subject := Subject{Type: SubjectUser, ID: "alice"}

	available, err := resolver.AvailablePools(context.Background(), subject)
	require.NoError(t, err)
	require.Empty(t, available)

	resolved, err := resolver.Resolve(context.Background(), subject, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved)

	_, err = resolver.Resolve(context.Background(), subject, "linux", nil)
	require.Error(t, err)
}

func TestResolverManageAndUseBindingGrantsUseAccess(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings: []*Binding{{
			Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice",
			Role: BindingRoleManageAndUse, Enabled: true,
		}},
	}
	resolver := NewResolver(store, 0)
	subject := Subject{Type: SubjectUser, ID: "alice"}

	resolved, err := resolver.Resolve(context.Background(), subject, "linux", nil)
	require.NoError(t, err)
	require.Equal(t, "linux", resolved.Pool.Name)
}

func TestResolverSelectsPoolByWeight(t *testing.T) {
	store := &resolverStore{
		managers: []*Manager{{ID: "manager-a", Enabled: true}},
		pools: []*LogicalPool{
			{Name: "lower", Enabled: true},
			{Name: "higher", Enabled: true},
		},
		suppliers: []*PoolSupplier{
			{Pool: "lower", ManagerID: "manager-a", Enabled: true},
			{Pool: "higher", ManagerID: "manager-a", Enabled: true},
		},
		bindings: []*Binding{
			{Pool: "lower", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, Weight: 10},
			{Pool: "higher", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, Weight: 20},
		},
	}

	resolver := NewResolver(store, 0)
	resolver.randomFloat64 = func() float64 { return 0 }
	resolved, err := resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "higher", resolved.Pool.Name)

	resolver.randomFloat64 = func() float64 { return 0.99 }
	resolved, err = resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "lower", resolved.Pool.Name)

	resolved, err = resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "lower", nil)
	require.NoError(t, err)
	require.Equal(t, "lower", resolved.Pool.Name)
}

func TestResolverTraceExplainsSelectionAndExclusions(t *testing.T) {
	store := &resolverStore{
		managers: []*Manager{{ID: "manager-a", Enabled: true}},
		pools: []*LogicalPool{
			{Name: "selected", Enabled: true, Labels: map[string]string{"arch": "amd64"}},
			{Name: "explicit", Enabled: true, Labels: map[string]string{"arch": "amd64"}},
			{Name: "private", Enabled: true},
		},
		suppliers: []*PoolSupplier{
			{Pool: "selected", ManagerID: "manager-a", Enabled: true},
			{Pool: "explicit", ManagerID: "manager-a", Enabled: true},
			{Pool: "private", ManagerID: "manager-a", Enabled: true},
		},
		bindings: []*Binding{
			{ID: "binding-selected", Pool: "selected", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, Weight: 20},
			{ID: "binding-explicit", Pool: "explicit", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, Weight: 100, ExplicitOnly: true},
			{ID: "binding-private", Pool: "private", SubjectType: SubjectUser, SubjectID: "bob", Enabled: true},
		},
	}

	resolved, trace, err := NewResolver(store, 0).ResolveWithTrace(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", map[string]string{"allocator.arch": "amd64"})
	require.NoError(t, err)
	require.Equal(t, "selected", resolved.Pool.Name)
	require.Equal(t, "weighted_eligible_binding", trace.Reason)
	require.Equal(t, "selected", trace.SelectedPool)
	require.Len(t, trace.Candidates, 2, "unauthorized pools must not be disclosed")
	require.Equal(t, []string{"explicit_selection_required"}, trace.Candidates[0].ExcludedBy)
	require.True(t, trace.Candidates[1].Eligible)
}

func TestResolverExplicitOnlyPoolRequiresPoolSelector(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "native-mac", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "native-mac", ManagerID: "manager-a", Enabled: true}},
		bindings:  []*Binding{{Pool: "native-mac", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, ExplicitOnly: true}},
	}
	resolver := NewResolver(store, 0)

	available, err := resolver.AvailablePools(context.Background(), Subject{Type: SubjectUser, ID: "alice"})
	require.NoError(t, err)
	require.Len(t, available, 1)

	resolved, err := resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved)

	resolved, err = resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "native-mac", nil)
	require.NoError(t, err)
	require.Equal(t, "native-mac", resolved.Pool.Name)
}

func TestResolverDoesNotUseAllocatorPoolTagAsPoolSelector(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "native-mac", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "native-mac", ManagerID: "manager-a", Enabled: true}},
		bindings:  []*Binding{{Pool: "native-mac", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, ExplicitOnly: true}},
	}

	resolved, err := NewResolver(store, 0).Resolve(
		context.Background(),
		Subject{Type: SubjectUser, ID: "alice"},
		"",
		map[string]string{"allocator.pool": "native-mac"},
	)
	require.NoError(t, err)
	require.Nil(t, resolved)
}

func TestResolverUsesStablePoolOrderForWeightedBoundary(t *testing.T) {
	store := &resolverStore{
		managers: []*Manager{{ID: "manager-a", Enabled: true}},
		pools: []*LogicalPool{
			{Name: "z-pool", Enabled: true},
			{Name: "a-pool", Enabled: true},
		},
		suppliers: []*PoolSupplier{
			{Pool: "z-pool", ManagerID: "manager-a", Enabled: true},
			{Pool: "a-pool", ManagerID: "manager-a", Enabled: true},
		},
		bindings: []*Binding{
			{Pool: "z-pool", SubjectType: SubjectAll, Enabled: true, Weight: 10},
			{Pool: "a-pool", SubjectType: SubjectAll, Enabled: true, Weight: 10},
		},
	}

	resolver := NewResolver(store, 0)
	resolver.randomFloat64 = func() float64 { return 0 }
	resolved, err := resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "a-pool", resolved.Pool.Name)
}

func TestResolverAllowsClusterWideBinding(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings:  []*Binding{{Pool: "linux", SubjectType: SubjectAll, Enabled: true}},
	}

	pool, err := NewResolver(store, 0).Resolve(context.Background(), Subject{Type: SubjectUser, ID: "any-user"}, "linux", nil)
	require.NoError(t, err)
	require.Equal(t, "linux", pool.Pool.Name)

	available, err := NewResolver(store, 0).AvailablePools(context.Background(), Subject{Type: SubjectTeam, ID: "any/team"})
	require.NoError(t, err)
	require.Len(t, available, 1)
}

func TestResolverReturnsLogicalPoolOnceForMultipleSuppliers(t *testing.T) {
	store := &resolverStore{
		managers: []*Manager{{ID: "manager-a", Enabled: true}, {ID: "manager-b", Enabled: true}},
		pools:    []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{
			{Pool: "linux", ManagerID: "manager-a", Enabled: true},
			{Pool: "linux", ManagerID: "manager-b", Enabled: true},
		},
		bindings: []*Binding{{Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
	}
	pools, err := NewResolver(store, 0).AvailablePools(context.Background(), Subject{Type: SubjectUser, ID: "alice"})
	require.NoError(t, err)
	require.Len(t, pools, 1)
	require.Equal(t, "linux", pools[0].Name)
}

func TestResolverExcludesManagerUntilHeartbeatAndRestoresItsPoolAfterRecovery(t *testing.T) {
	now := time.Now().UTC()
	manager := &Manager{ID: "manager-a", Enabled: true}
	store := &resolverStore{
		managers:  []*Manager{manager},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings:  []*Binding{{Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, Weight: 100}},
	}
	resolver := NewResolver(store, 90*time.Second)
	resolver.now = func() time.Time { return now }

	resolved, err := resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved, "manager without a heartbeat must not be scheduled")

	manager.LastHeartbeatAt = now.Add(-91 * time.Second)
	resolved, err = resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved, "manager with a stale heartbeat must not be scheduled")

	manager.LastHeartbeatAt = now
	resolved, err = resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "linux", resolved.Pool.Name, "healthy heartbeat must restore the pool with its original weight")
}

func TestResolverUsesSharedManagerLivenessInsteadOfPersistedHeartbeat(t *testing.T) {
	manager := &Manager{ID: "manager-a", Enabled: true}
	store := &resolverStore{
		managers:  []*Manager{manager},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: manager.ID, Enabled: true}},
		bindings:  []*Binding{{Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
	}
	liveness := resolverLiveness{"manager-a": true}
	resolver := NewResolver(store, 90*time.Second).WithManagerLiveness(liveness)

	resolved, err := resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "linux", resolved.Pool.Name)

	liveness["manager-a"] = false
	resolved, err = resolver.Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved)
}

func TestResolverPrefersExactBindingOverAll(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings: []*Binding{
			{ID: "binding-all", Pool: "linux", SubjectType: SubjectAll, Enabled: true, MaxConcurrent: 100},
			{ID: "binding-alice", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true, MaxConcurrent: 2},
		},
	}

	resolved, err := NewResolver(store, 0).Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "binding-alice", resolved.Binding.ID)
	require.Equal(t, 2, resolved.Binding.MaxConcurrent)

	resolved, err = NewResolver(store, 0).Resolve(context.Background(), Subject{Type: SubjectUser, ID: "bob"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "binding-all", resolved.Binding.ID)
}

func TestResolverDisabledExactBindingOptsOutOfAllBinding(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings: []*Binding{
			{ID: "binding-all", Pool: "linux", SubjectType: SubjectAll, Enabled: true},
			{ID: "binding-alice", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: false},
		},
	}

	resolved, err := NewResolver(store, 0).Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved)

	resolved, err = NewResolver(store, 0).Resolve(context.Background(), Subject{Type: SubjectUser, ID: "bob"}, "", nil)
	require.NoError(t, err)
	require.Equal(t, "binding-all", resolved.Binding.ID)
}

func TestResolverDoesNotUseBindingsFromAnotherScope(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
		bindings:  []*Binding{{ID: "binding-team", Pool: "linux", SubjectType: SubjectTeam, SubjectID: "org/team", Enabled: true}},
	}

	resolved, err := NewResolver(store, 0).Resolve(context.Background(), Subject{Type: SubjectUser, ID: "alice"}, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved)

	store.bindings = []*Binding{{ID: "binding-user", Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}}
	resolved, err = NewResolver(store, 0).Resolve(context.Background(), Subject{Type: SubjectTeam, ID: "org/team"}, "", nil)
	require.NoError(t, err)
	require.Nil(t, resolved)
}

func TestResolverWithoutEffectiveBindingLeavesPoolSelectionUnchanged(t *testing.T) {
	store := &resolverStore{
		managers:  []*Manager{{ID: "manager-a", Enabled: true}},
		pools:     []*LogicalPool{{Name: "linux", Enabled: true}},
		suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "manager-a", Enabled: true}},
	}

	resolver := NewResolver(store, 0)
	for _, subject := range []Subject{
		{Type: SubjectUser, ID: "alice"},
		{Type: SubjectTeam, ID: "org/team"},
	} {
		resolved, err := resolver.Resolve(context.Background(), subject, "", nil)
		require.NoError(t, err)
		require.Nil(t, resolved)

		available, err := resolver.AvailablePools(context.Background(), subject)
		require.NoError(t, err)
		require.Empty(t, available)
	}
}

func TestPoolRouteRevocation(t *testing.T) {
	ctx := context.Background()
	subject := Subject{Type: SubjectUser, ID: "alice"}
	for name, mutate := range map[string]func(*resolverStore){
		"pool disabled":       func(s *resolverStore) { s.pools[0].Enabled = false },
		"pool recreated":      func(s *resolverStore) { s.pools[0].CreatedAt = time.Now() },
		"binding revoked":     func(s *resolverStore) { s.bindings[0].Enabled = false },
		"binding replaced":    func(s *resolverStore) { s.bindings[0].CreatedAt = time.Now() },
		"quota changed":       func(s *resolverStore) { s.bindings[0].MaxConcurrent = 1 },
		"supplier drained":    func(s *resolverStore) { s.suppliers[0].Draining = true },
		"supplier replaced":   func(s *resolverStore) { s.suppliers[0].CreatedAt = time.Now() },
		"manager transferred": func(s *resolverStore) { s.managers[0].OwnerID = "new" },
	} {
		t.Run(name, func(t *testing.T) {
			store := &resolverStore{pools: []*LogicalPool{{Name: "pool", Enabled: true}}, bindings: []*Binding{{ID: "binding", Pool: "pool", SubjectType: SubjectUser, SubjectID: "alice", Role: BindingRoleUse, Enabled: true}}, suppliers: []*PoolSupplier{{Pool: "pool", ManagerID: "m", Enabled: true}}, managers: []*Manager{directManager("m")}}
			r := NewResolver(store, 0)
			route, err := r.ResolveRoute(ctx, subject, RouteRequest{})
			require.NoError(t, err)
			require.NoError(t, r.RevalidateRoute(ctx, subject, route))
			require.ErrorIs(t, r.RevalidateRoute(ctx, Subject{Type: SubjectTeam, ID: "alice"}, route), ErrUnauthorized)
			mutate(store)
			require.ErrorIs(t, r.RevalidateRoute(ctx, subject, route), ErrUnauthorized)
		})
	}
}

func TestPoolGlobalOverrideCannotOutliveGrant(t *testing.T) {
	subject := Subject{Type: SubjectUser, ID: "alice"}
	personal := &Binding{Pool: "p", SubjectType: subject.Type, SubjectID: subject.ID, Role: BindingRoleUse, Enabled: true, GlobalOverride: true}
	global := &Binding{Pool: "p", SubjectType: SubjectAll, Role: BindingRoleUse, Enabled: true, MaxConcurrent: 2}
	if effectiveBinding([]*Binding{personal}, "p", subject) != nil {
		t.Fatal("revoked global grant retained")
	}
	for _, bindings := range [][]*Binding{{personal, global}, {global, personal}} {
		personal.Enabled = true
		if effectiveBinding(bindings, "p", subject) != global {
			t.Fatal("global quota bypass")
		}
		personal.Enabled = false
		if effectiveBinding(bindings, "p", subject) != personal {
			t.Fatal("opt-out ignored")
		}
	}
}

func TestNativeIsolationRouting(t *testing.T) {
	for _, policy := range []string{"linux-v1", "darwin-v1"} {
		t.Run(policy, func(t *testing.T) {
			ctx := context.Background()
			subject := Subject{Type: SubjectUser, ID: "alice"}
			labels := func(v string) map[string]string { return map[string]string{NativeIsolationLabel: v} }
			pool := &LogicalPool{Name: "linux", Enabled: true, Labels: labels(policy)}
			good, plain := directManager("good"), directManager("plain")
			good.Labels = labels(policy)
			store := &resolverStore{
				managers: []*Manager{plain, good}, pools: []*LogicalPool{pool},
				suppliers: []*PoolSupplier{{Pool: "linux", ManagerID: "plain", Enabled: true, Labels: labels(policy)}, {Pool: "linux", ManagerID: "good", Enabled: true}},
				bindings:  []*Binding{{Pool: "linux", SubjectType: SubjectUser, SubjectID: "alice", Enabled: true}},
			}
			live := resolverLiveness{"good": true, "plain": true}
			r := NewResolver(store, 0).WithLocalFallback(true).WithManagerLiveness(live)
			_, trace, err := r.ResolveWithTrace(ctx, subject, "linux", nil)
			require.NoError(t, err)
			require.Equal(t, 1, trace.Candidates[0].HealthySuppliers)
			route, err := r.ResolveRoute(ctx, subject, RouteRequest{RequestedPool: "linux"})
			require.NoError(t, err)
			require.Equal(t, []*Manager{good}, route.Managers())
			require.NoError(t, r.RevalidateRoute(ctx, subject, route))
			a := &Allocation{}
			PinNativeIsolation(route, a)
			require.Equal(t, policy, a.Requirements[NativeIsolationLabel])
			for _, name := range []string{"", "linux"} {
				denied, err := r.ResolveRoute(ctx, subject, RouteRequest{RequestedPool: name, RequiredManagerID: "plain"})
				require.NoError(t, err)
				require.Nil(t, denied)
			}
			unavailable := func() {
				t.Helper()
				pools, err := r.AvailablePools(ctx, subject)
				require.NoError(t, err)
				require.Empty(t, pools)
				fallback, err := r.ResolveRoute(ctx, subject, RouteRequest{})
				require.NoError(t, err)
				require.Nil(t, fallback)
				denied, err := r.ResolveRoute(ctx, subject, RouteRequest{RequestedPool: "linux"})
				require.Error(t, err)
				require.Nil(t, denied)
				denied, err = r.ResolveRoute(ctx, subject, RouteRequest{Tags: map[string]string{"allocator.native_isolation": policy}})
				require.NoError(t, err)
				require.Nil(t, denied)
				require.ErrorIs(t, r.RevalidateRoute(ctx, subject, route), ErrUnauthorized)
			}
			live["good"] = false
			unavailable()
			live["good"] = true
			other := map[string]string{"linux-v1": "darwin-v1", "darwin-v1": "linux-v1"}[policy]
			good.Labels = labels(other)
			unavailable()
			pool.Labels = labels(other)
			require.ErrorIs(t, r.RevalidateRoute(ctx, subject, route), ErrUnauthorized)
			pool.Labels = labels(policy)
			good.Labels = nil
			unavailable()
			for _, invalid := range []string{"", "linux-v2"} {
				good.Labels = labels(invalid)
				unavailable()
				pool.Labels = labels(invalid)
				unavailable()
				pool.Labels = labels(policy)
			}
			good.Labels = labels(policy)
			pool.Labels = nil
			require.ErrorIs(t, r.RevalidateRoute(ctx, subject, route), ErrUnauthorized)
			for _, value := range []string{"", "linux-v2", policy} {
				denied, err := r.ResolveRoute(ctx, subject, RouteRequest{Tags: map[string]string{"allocator.native_isolation": value}})
				require.NoError(t, err)
				require.Nil(t, denied)
			}
		})
	}
}

func TestAllocationGrantRequiresSelectedManager(t *testing.T) {
	runner := &Runner{ID: "runner", Pool: "linux", ManagerID: "other"}
	ctx := WithRunnerClaim(context.Background(), runner)
	a := &Allocation{Pool: "linux", AuthorizedManagerIDs: []string{"isolated"}}
	require.False(t, AllocationAllowed(ctx, runner, AllocationLeased, a))
	a.AuthorizedManagerIDs = nil
	require.True(t, AllocationAllowed(ctx, runner, AllocationLeased, a))
}
