package sessionrunner

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"golang.org/x/sync/errgroup"
)

type Resolver struct {
	store         ResolverStore
	liveness      ManagerLiveness
	localFallback bool
	heartbeatTTL  time.Duration
	now           func() time.Time
	randomFloat64 func() float64
}

type RouteKind string

const (
	RouteKindPool  RouteKind = "pool"
	RouteKindLocal RouteKind = "local"
)

// ResolverStore is the read-only pool inventory required to make an
// authorization and routing decision. Keeping this boundary small lets every
// workload type use the same resolver without depending on allocation writes.
type ResolverStore interface {
	ListLogicalPools(context.Context) ([]*LogicalPool, error)
	ListManagers(context.Context) ([]*Manager, error)
	ListBindings(context.Context, string) ([]*Binding, error)
	ListPoolSuppliers(context.Context) ([]*PoolSupplier, error)
}

type ManagerLiveness interface {
	IsManagerConnected(context.Context, string) (bool, error)
}

// ResolutionTrace explains the scheduling decision made by ResolveWithTrace.
// Candidates only contains pools the subject is authorized to use, so the trace
// does not disclose pools belonging to other users or teams.
type ResolutionTrace struct {
	isolationRequired bool
	RequestedPool     string                    `json:"requested_pool,omitempty"`
	SelectedPool      string                    `json:"selected_pool,omitempty"`
	Reason            string                    `json:"reason"`
	Candidates        []PoolCandidateResolution `json:"candidates"`
}

type PoolCandidateResolution struct {
	Pool             string            `json:"pool"`
	BindingID        string            `json:"binding_id"`
	Weight           int               `json:"weight"`
	ExplicitOnly     bool              `json:"explicit_only,omitempty"`
	HealthySuppliers int               `json:"healthy_suppliers"`
	Eligible         bool              `json:"eligible"`
	ExcludedBy       []string          `json:"excluded_by,omitempty"`
	RequiredLabels   map[string]string `json:"required_labels,omitempty"`
}

// RouteRequest contains every caller-controlled placement constraint. Keeping
// these constraints together prevents session entry points from resolving a
// pool first and applying a manager override afterwards.
type RouteRequest struct {
	RequestedPool     string
	Tags              map[string]string
	RequiredManagerID string
}

// AuthorizedRoute is a sealed capability produced only by Resolver. External
// packages can consume a route but cannot construct or implement one, so no
// workload can forge authorization by assembling placement values itself.
type AuthorizedRoute interface {
	Kind() RouteKind
	PoolName() string
	BindingID() string
	MaxConcurrent() int
	Managers() []*Manager
	SelectedManager() *Manager
	authorizedRoute()
}

type authorizedRoute struct {
	policy        routePolicy
	tags          map[string]string
	kind          RouteKind
	poolName      string
	bindingID     string
	maxConcurrent int
	managers      []*Manager
	selected      *Manager
}

func (r *authorizedRoute) Kind() RouteKind      { return r.kind }
func (r *authorizedRoute) PoolName() string     { return r.poolName }
func (r *authorizedRoute) BindingID() string    { return r.bindingID }
func (r *authorizedRoute) MaxConcurrent() int   { return r.maxConcurrent }
func (r *authorizedRoute) Managers() []*Manager { return append([]*Manager(nil), r.managers...) }
func (r *authorizedRoute) SelectedManager() *Manager {
	return r.selected
}
func (r *authorizedRoute) authorizedRoute() {}

var _ AuthorizedRoute = (*authorizedRoute)(nil)

func NewResolver(store ResolverStore, heartbeatTTL time.Duration) *Resolver {
	return &Resolver{
		store: store, heartbeatTTL: heartbeatTTL,
		now: func() time.Time { return time.Now().UTC() }, randomFloat64: rand.Float64,
	}
}

func (r *Resolver) WithManagerLiveness(liveness ManagerLiveness) *Resolver {
	r.liveness = liveness
	return r
}

// WithLocalFallback adds a synthetic local route below every pool binding.
// It is considered only for automatic placement; explicit pool or allocator
// requests never fall back to local execution.
func (r *Resolver) WithLocalFallback(enabled bool) *Resolver {
	r.localFallback = enabled
	return r
}

func (r *Resolver) availablePools(ctx context.Context, subject Subject) ([]*ResolvedPool, error) {
	pools, bindings, healthySuppliers, err := r.loadInventory(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]*ResolvedPool, 0, len(pools))
	for _, pool := range pools {
		binding := effectiveBinding(bindings, pool.Name, subject)
		if binding == nil || !binding.GrantsUse() || !binding.Enabled || !pool.Enabled || healthySuppliers[pool.Name] == 0 {
			continue
		}
		result = append(result, &ResolvedPool{Pool: pool, Binding: binding})
	}
	return result, nil
}

func (r *Resolver) AvailablePools(ctx context.Context, subject Subject) ([]*LogicalPool, error) {
	available, err := r.availablePools(ctx, subject)
	if err != nil {
		return nil, err
	}
	result := make([]*LogicalPool, 0, len(available))
	for _, resolved := range available {
		result = append(result, resolved.Pool)
	}
	return result, nil
}

func (r *Resolver) Resolve(ctx context.Context, subject Subject, requestedPool string, tags map[string]string) (*ResolvedPool, error) {
	resolved, _, err := r.ResolveWithTrace(ctx, subject, requestedPool, tags)
	return resolved, err
}

// ResolveRoute is the single authorization and routing entry point for new
// workloads. It prefers an enabled bound pool with a healthy supplier, then
// optionally returns the local route when no weighted pool is eligible. Otherwise it fails closed.
func (r *Resolver) ResolveRoute(ctx context.Context, subject Subject, request RouteRequest) (AuthorizedRoute, error) {
	requestedPool := strings.TrimSpace(request.RequestedPool)
	managerID := strings.TrimSpace(request.RequiredManagerID)
	var resolved *ResolvedPool
	var trace *ResolutionTrace
	var err error
	if managerID == "" || requestedPool != "" {
		resolved, trace, err = r.ResolveWithTrace(ctx, subject, requestedPool, request.Tags)
	} else {
		// A manager may supply several logical pools; its install pool is not an
		// authorization boundary. Resolve each supplied pool through the normal
		// binding checks and select using the same weighted policy as automatic routing.
		suppliers, listErr := r.store.ListPoolSuppliers(ctx)
		if listErr != nil {
			return nil, listErr
		}
		candidates := make([]*ResolvedPool, 0)
		for _, supplier := range suppliers {
			if supplier == nil || supplier.ManagerID != managerID || !supplier.Enabled || supplier.Draining {
				continue
			}
			candidate, resolveErr := r.Resolve(ctx, subject, supplier.Pool, request.Tags)
			if resolveErr != nil {
				return nil, resolveErr
			}
			if candidate != nil {
				candidates = append(candidates, candidate)
			}
		}
		if len(candidates) > 0 {
			resolved = r.weightedPool(candidates)
		}
	}
	if err != nil || resolved == nil {
		if err != nil {
			return nil, err
		}
		if managerID == "" && r.localFallback && requestedPool == "" && trace != nil && !trace.isolationRequired && len(allocatorLabels(request.Tags)) == 0 {
			return &authorizedRoute{kind: RouteKindLocal}, nil
		}
		return nil, nil
	}
	managers, err := r.store.ListManagers(ctx)
	if err != nil {
		return nil, err
	}
	suppliers, err := r.store.ListPoolSuppliers(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]*PoolSupplier)
	for _, supplier := range suppliers {
		if supplier != nil && supplier.Pool == resolved.Pool.Name && supplier.Enabled && !supplier.Draining {
			allowed[supplier.ManagerID] = supplier
		}
	}
	route := &authorizedRoute{kind: RouteKindPool, poolName: resolved.Pool.Name, bindingID: resolved.Binding.ID, maxConcurrent: resolved.Binding.MaxConcurrent}
	type managerCandidate struct {
		manager  *Manager
		supplier *PoolSupplier
	}
	candidates := make([]managerCandidate, 0, len(allowed))
	for _, manager := range managers {
		if manager == nil {
			continue
		}
		supplier := allowed[manager.ID]
		if supplier == nil || !NativeIsolationMatches(resolved.Pool.Labels, manager) || !managerSupportsDirectRuntime(manager) {
			continue
		}
		available, err := r.managerAvailable(ctx, manager)
		if err != nil {
			return nil, err
		}
		if available && (managerID == "" || manager.ID == managerID) {
			candidates = append(candidates, managerCandidate{manager: manager, supplier: supplier})
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].manager.ID < candidates[j].manager.ID })
	selected := candidates[0]
	if managerID == "" && len(candidates) > 1 {
		total := 0.0
		for _, candidate := range candidates {
			total += float64(normalizedWeight(candidate.supplier.Weight))
		}
		pick := r.randomFloat64() * total
		for _, candidate := range candidates {
			selected = candidate
			pick -= float64(normalizedWeight(candidate.supplier.Weight))
			if pick < 0 {
				break
			}
		}
	}
	for _, candidate := range candidates {
		route.managers = append(route.managers, candidate.manager)
	}
	route.selected = selected.manager
	route.tags = maps.Clone(request.Tags)
	route.policy = routePolicy{subject: subject, isolation: resolved.Pool.Labels[NativeIsolationLabel], managerID: selected.manager.ID, managerScope: selected.manager.Scope, managerOwner: selected.manager.OwnerID, managerCreated: selected.manager.CreatedAt, poolCreated: resolved.Pool.CreatedAt, poolUpdated: resolved.Pool.UpdatedAt, bindingCreated: resolved.Binding.CreatedAt, bindingUpdated: resolved.Binding.UpdatedAt, supplierCreated: selected.supplier.CreatedAt, supplierUpdated: selected.supplier.UpdatedAt}
	return route, nil
}

func managerSupportsDirectRuntime(manager *Manager) bool {
	if manager == nil {
		return false
	}
	hasRunnerClaim, hasDirectRuntime := false, false
	for _, capability := range manager.Capabilities {
		switch capability {
		case CapabilityRunnerClaimV1:
			hasRunnerClaim = true
		case CapabilityDirectRuntimeV1:
			hasDirectRuntime = true
		}
	}
	return hasRunnerClaim && hasDirectRuntime
}

// ResolveWithTrace applies the same scheduling algorithm as Resolve and also
// returns stable reason codes suitable for dry-run assertions.
func (r *Resolver) ResolveWithTrace(ctx context.Context, subject Subject, requestedPool string, tags map[string]string) (*ResolvedPool, *ResolutionTrace, error) {
	pools, bindings, healthySuppliers, err := r.loadInventory(ctx)
	if err != nil {
		return nil, nil, err
	}
	requested := strings.TrimSpace(requestedPool)
	trace := &ResolutionTrace{RequestedPool: requested, Reason: "no_eligible_pool", Candidates: []PoolCandidateResolution{}}
	var candidates []*ResolvedPool
	for _, pool := range pools {
		binding := effectiveBinding(bindings, pool.Name, subject)
		// Do not expose the existence or state of pools the caller cannot use.
		if binding == nil || !binding.GrantsUse() || !binding.Enabled {
			continue
		}
		// An unavailable isolated binding must not silently become local execution.
		if _, pinned := pool.Labels[NativeIsolationLabel]; pinned && pool.Enabled && !binding.ExplicitOnly {
			trace.isolationRequired = true
		}
		candidate := PoolCandidateResolution{Pool: pool.Name, BindingID: binding.ID, Weight: normalizedWeight(binding.Weight), ExplicitOnly: binding.ExplicitOnly, HealthySuppliers: healthySuppliers[pool.Name], RequiredLabels: allocatorLabels(tags)}
		if !pool.Enabled {
			candidate.ExcludedBy = append(candidate.ExcludedBy, "pool_disabled")
		}
		if candidate.HealthySuppliers == 0 {
			candidate.ExcludedBy = append(candidate.ExcludedBy, "no_healthy_supplier")
		}
		if requested == "" && binding.ExplicitOnly {
			candidate.ExcludedBy = append(candidate.ExcludedBy, "explicit_selection_required")
		}
		if !poolMatchesTags(pool, tags) {
			candidate.ExcludedBy = append(candidate.ExcludedBy, "allocator_labels_mismatch")
		}
		if requested != "" && pool.Name != requested {
			candidate.ExcludedBy = append(candidate.ExcludedBy, "not_requested_pool")
		}
		candidate.Eligible = len(candidate.ExcludedBy) == 0
		trace.Candidates = append(trace.Candidates, candidate)
		if !candidate.Eligible {
			continue
		}
		resolved := &ResolvedPool{Pool: pool, Binding: binding}
		candidates = append(candidates, resolved)
	}
	sort.Slice(trace.Candidates, func(i, j int) bool { return trace.Candidates[i].Pool < trace.Candidates[j].Pool })
	if requested != "" {
		if len(candidates) == 0 {
			trace.Reason = "requested_pool_not_eligible"
			return nil, trace, fmt.Errorf("no authorized and healthy session pool matches %q", requested)
		}
		selected := r.weightedPool(candidates)
		trace.SelectedPool, trace.Reason = selected.Pool.Name, "requested_pool_selected"
		return selected, trace, nil
	}
	if len(candidates) == 0 {
		return nil, trace, nil
	}
	selected := r.weightedPool(candidates)
	trace.SelectedPool, trace.Reason = selected.Pool.Name, "weighted_eligible_binding"
	return selected, trace, nil
}

func (r *Resolver) loadInventory(ctx context.Context) ([]*LogicalPool, []*Binding, map[string]int, error) {
	var pools []*LogicalPool
	var managers []*Manager
	var bindings []*Binding
	var suppliers []*PoolSupplier
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) { pools, err = r.store.ListLogicalPools(groupCtx); return err })
	group.Go(func() (err error) { managers, err = r.store.ListManagers(groupCtx); return err })
	group.Go(func() (err error) { bindings, err = r.store.ListBindings(groupCtx, ""); return err })
	group.Go(func() (err error) { suppliers, err = r.store.ListPoolSuppliers(groupCtx); return err })
	if err := group.Wait(); err != nil {
		return nil, nil, nil, err
	}

	availability := make([]bool, len(managers))
	liveness, livenessCtx := errgroup.WithContext(ctx)
	liveness.SetLimit(8)
	for i, manager := range managers {
		i, manager := i, manager
		liveness.Go(func() error {
			available, err := r.managerAvailable(livenessCtx, manager)
			availability[i] = available
			return err
		})
	}
	if err := liveness.Wait(); err != nil {
		return nil, nil, nil, err
	}
	healthy := make(map[string]*Manager, len(managers))
	for i, manager := range managers {
		if availability[i] {
			healthy[manager.ID] = manager
		}
	}
	byName := make(map[string]*LogicalPool, len(pools))
	for _, pool := range pools {
		byName[pool.Name] = pool
	}
	counts := make(map[string]int)
	for _, supplier := range suppliers {
		if supplier != nil && supplier.Enabled && !supplier.Draining && byName[supplier.Pool] != nil && NativeIsolationMatches(byName[supplier.Pool].Labels, healthy[supplier.ManagerID]) {
			counts[supplier.Pool]++
		}
	}
	return pools, bindings, counts, nil
}

func allocatorLabels(tags map[string]string) map[string]string {
	result := map[string]string{}
	for key, value := range tags {
		if strings.HasPrefix(key, "allocator.") && key != "allocator.pool" {
			result[strings.TrimPrefix(key, "allocator.")] = value
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func (r *Resolver) weightedPool(pools []*ResolvedPool) *ResolvedPool {
	sort.Slice(pools, func(i, j int) bool {
		return pools[i].Pool.Name < pools[j].Pool.Name
	})
	total := 0.0
	for _, pool := range pools {
		total += float64(normalizedWeight(pool.Binding.Weight))
	}
	pick := r.randomFloat64() * total
	for _, pool := range pools {
		pick -= float64(normalizedWeight(pool.Binding.Weight))
		if pick < 0 {
			return pool
		}
	}
	return pools[len(pools)-1]
}

func normalizedWeight(weight int) int {
	if weight <= 0 {
		return 1
	}
	return weight
}

func (r *Resolver) managerAvailable(ctx context.Context, manager *Manager) (bool, error) {
	if manager == nil || !manager.Enabled || manager.Draining {
		return false, nil
	}
	if r.liveness != nil {
		return AllocationReady(ctx, r.liveness, manager.ID)
	}
	return ManagerAvailable(manager, r.heartbeatTTL, r.now()), nil
}

// AllocationReady permits legacy liveness providers that only track connectivity.
func AllocationReady(ctx context.Context, live ManagerLiveness, id string) (bool, error) {
	if readiness, ok := live.(interface {
		IsManagerReady(context.Context, string) (bool, error)
	}); ok {
		return readiness.IsManagerReady(ctx, id)
	}
	return live.IsManagerConnected(ctx, id)
}

const UnreadyRunnerInstance = "runner-unready"

// ManagerAvailable reports whether a manager may participate in scheduling.
// Heartbeat health is derived at scheduling time so a recovered manager becomes
// eligible again without mutating its configured weight or enabled state.
func ManagerAvailable(manager *Manager, heartbeatTTL time.Duration, now time.Time) bool {
	return manager != nil && manager.Enabled && !manager.Draining && !manager.AllocationBlocked && ManagerHeartbeatFresh(manager, heartbeatTTL, now)
}

// ManagerHeartbeatFresh checks the persisted lease independently of scheduling eligibility.
func ManagerHeartbeatFresh(manager *Manager, heartbeatTTL time.Duration, now time.Time) bool {
	if manager == nil {
		return false
	}
	if heartbeatTTL <= 0 {
		return true
	}
	if manager.LastHeartbeatAt.IsZero() {
		return false
	}
	return now.Sub(manager.LastHeartbeatAt) <= heartbeatTTL
}

func bindingScope(kind SubjectType, id string) authzscope.ScopeID {
	switch kind {
	case SubjectUser:
		return authzscope.UserScope(id)
	case SubjectTeam:
		return authzscope.TeamScope(id)
	default:
		return authzscope.ScopeID{}
	}
}

func effectiveBinding(bindings []*Binding, pool string, subject Subject) *Binding {
	if pool == "" || strings.TrimSpace(subject.ID) == "" || (subject.Type != SubjectUser && subject.Type != SubjectTeam) {
		return nil
	}
	var all *Binding
	for _, binding := range bindings {
		if binding == nil || binding.Pool != pool {
			continue
		}
		if authzscope.Allows(bindingScope(binding.SubjectType, binding.SubjectID), bindingScope(subject.Type, subject.ID)) {
			// Opting back in must share the current global policy and quota.
			if binding.GlobalOverride && binding.Enabled {
				continue
			}
			return binding
		}
		if binding.Enabled && binding.SubjectType == SubjectAll && binding.SubjectID == "" {
			copy := *binding
			copy.NormalizeRoles()
			if copy.Role == BindingRoleUse {
				all = binding
			}
		}
	}
	return all
}

func poolMatchesTags(pool *LogicalPool, tags map[string]string) bool {
	for key, value := range tags {
		if !strings.HasPrefix(key, "allocator.") || key == "allocator.pool" {
			continue
		}
		label := strings.TrimPrefix(key, "allocator.")
		if (label == NativeIsolationLabel && !validNativePolicy(value)) || pool.Labels[label] != value {
			return false
		}
	}
	return true
}

// routePolicy snapshots the selected binding, supplier, and manager identity.
// Heartbeats update liveness independently of the configuration versions.
type routePolicy struct {
	isolation                                                                                  string
	subject                                                                                    Subject
	managerID                                                                                  string
	managerScope                                                                               ManagerScope
	managerOwner                                                                               string
	managerCreated                                                                             time.Time
	poolCreated, poolUpdated, bindingCreated, bindingUpdated, supplierCreated, supplierUpdated time.Time
}

func (r *Resolver) RevalidateRoute(ctx context.Context, subject Subject, route AuthorizedRoute) error {
	issued, ok := route.(*authorizedRoute)
	if !ok || issued == nil || ctx.Err() != nil || issued.kind != RouteKindPool || issued.policy.subject != subject || issued.policy.managerID == "" || issued.selected == nil || issued.selected.ID != issued.policy.managerID {
		return ErrUnauthorized
	}
	current, err := r.ResolveRoute(ctx, subject, RouteRequest{RequestedPool: issued.poolName, RequiredManagerID: issued.policy.managerID, Tags: issued.tags})
	if err != nil {
		return fmt.Errorf("%w: pool placement no longer eligible", ErrUnauthorized)
	}
	next, ok := current.(*authorizedRoute)
	if !ok || next.policy != issued.policy || next.bindingID != issued.bindingID || next.maxConcurrent != issued.maxConcurrent || ctx.Err() != nil {
		return ErrUnauthorized
	}
	return nil
}

const NativeIsolationLabel = "native_isolation"

func NativeIsolationForOS(goos string) string {
	switch goos {
	case "linux", "darwin":
		return goos + "-v1"
	default:
		return ""
	}
}

func validNativePolicy(policy string) bool {
	return policy == NativeIsolationForOS("linux") || policy == NativeIsolationForOS("darwin")
}

func ValidNativeIsolationLabels(labels map[string]string) bool {
	policy, present := labels[NativeIsolationLabel]
	os, specified := labels["os"]
	return !present || validNativePolicy(policy) && (!specified || NativeIsolationForOS(os) == policy)
}

// NativeIsolationMatches uses the admin pool and manager records only.
// A supplier label or a runner-provided capability cannot opt into isolation.
func NativeIsolationMatches(labels map[string]string, manager *Manager) bool {
	if manager == nil {
		return false
	}
	required, requested := labels[NativeIsolationLabel]
	advertised := manager.Labels[NativeIsolationLabel]
	if !ValidNativeIsolationLabels(manager.Labels) || !ValidNativeIsolationLabels(labels) {
		return false
	}
	return !requested || advertised == required
}
