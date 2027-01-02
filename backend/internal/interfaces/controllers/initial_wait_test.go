package controllers_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/metrics"
	"k8s.io/client-go/kubernetes/fake"
)

type initialWaitStore struct {
	*infra.Store
	beforeFail func()
}

func (s *initialWaitStore) FailUnclaimed(ctx context.Context, a *core.Allocation) error {
	if s.beforeFail != nil {
		s.beforeFail()
	}
	return s.Store.FailUnclaimed(ctx, a)
}

type waitRoutes struct {
	*reconcileRouteRepo
	reject bool
}

func (r *waitRoutes) Save(ctx context.Context, route *repositories.SessionRoute) error {
	if r.reject {
		return errors.New("route unavailable")
	}
	return r.reconcileRouteRepo.Save(ctx, route)
}

type waitCreator struct {
	*fakeSessionCreator
	store *initialWaitStore
}

func (w waitCreator) DeleteSessionPoolAllocation(ctx context.Context, id string) error {
	a, err := w.store.GetAllocation(ctx, id)
	if err != nil {
		return err
	}
	return w.store.DeleteAllocation(core.WithCancellation(ctx, a), id)
}

func TestInitialManagerWait(t *testing.T) {
	for _, scenario := range []string{"short", "long", "both-offline", "claim-during-expiry", "cancel", "missing", "orphan", "route-retry", "uncertain"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := &initialWaitStore{Store: infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")}
			a := &core.Allocation{SessionID: "id", Pool: "pool", AuthorizedManagerIDs: []string{"A"}, RuntimeTokenHash: "hash", RuntimeToken: "token"}
			if scenario == "uncertain" {
				a.Attempts = 1
			}
			require.NoError(t, s.Enqueue(ctx, a))
			r := &repositories.SessionRoute{SessionID: a.SessionID, Pool: a.Pool, UserID: "user-1", Scope: "user", Transport: repositories.SessionRouteTransportDirectRuntime, Generation: 1, RuntimeTokenHash: a.RuntimeTokenHash, AllocationID: a.AllocationID, StartedAt: a.CreatedAt, Status: "creating"}
			routes := &waitRoutes{reconcileRouteRepo: &reconcileRouteRepo{routes: map[string]*repositories.SessionRoute{"id": r}}}
			c := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, waitCreator{&fakeSessionCreator{}, s}, controllers.WithSessionRouteRepository(routes), controllers.WithSessionRunnerStore(s))
			search := func() string {
				e, rec := routeContext(echo.New(), http.MethodGet, "/search", "")
				require.NoError(t, c.SearchSessions(e))
				return rec.Body.String()
			}
			deadline := a.CreatedAt.Add(core.InitialClaimWait)
			pass := func(now time.Time) controllers.SessionRouteReconcileResult {
				return c.ReconcileSessionRoutes(ctx, controllers.SessionRouteReconcileOptions{Now: func() time.Time { return now }})
			}
			claim := func(manager string) bool {
				runner := &core.Runner{ID: manager, ManagerID: manager, Pool: a.Pool}
				require.NoError(t, s.CreateRunner(ctx, runner))
				runner, err := s.GetRunner(ctx, manager)
				require.NoError(t, err)
				_, ok, err := s.ClaimNext(core.WithRunnerClaim(ctx, runner), a.Pool, manager, time.Minute)
				require.NoError(t, err)
				return ok
			}
			require.Contains(t, search(), "claim_deadline")
			require.Empty(t, pass(deadline.Add(-time.Nanosecond)).Finalized)
			if scenario != "both-offline" {
				require.False(t, claim("B"))
			}
			switch scenario {
			case "short":
				require.True(t, claim("A"))
			case "claim-during-expiry":
				s.beforeFail = func() { require.True(t, claim("A")) }
			case "orphan":
				require.NoError(t, s.FailUnclaimed(core.WithCancellation(ctx, a), a))
				require.NoError(t, routes.Delete(ctx, "id"))
				require.Equal(t, 1, pass(deadline).Finalized["orphaned_initial_wait"])
				_, err := s.GetAllocation(ctx, "id")
				require.ErrorIs(t, err, core.ErrNotFound)
				return
			case "cancel", "missing":
				if scenario == "missing" {
					require.NoError(t, s.DeleteAllocation(core.WithCancellation(ctx, a), "id"))
				}
				e, rec := routeContext(echo.New(), http.MethodDelete, "/sessions/id", "id")
				require.NoError(t, c.DeleteSession(e))
				require.Equal(t, http.StatusOK, rec.Code)
				require.Empty(t, routes.routes)
				_, err := s.GetAllocation(ctx, "id")
				require.ErrorIs(t, err, core.ErrNotFound)
				require.False(t, claim("A"))
				return
			case "route-retry":
				before := initialWaitSeconds(t)
				routes.reject = true
				require.Equal(t, 1, pass(deadline).Failed)
				require.Equal(t, before, initialWaitSeconds(t))
				routes.reject = false
				require.Equal(t, 1, pass(deadline).Finalized["initial_claim_timeout"])
				require.InDelta(t, core.InitialClaimWait.Seconds(), initialWaitSeconds(t)-before, 1e-6)
			}
			pass(deadline)
			current, err := s.GetAllocation(ctx, "id")
			require.NoError(t, err)
			switch scenario {
			case "short", "claim-during-expiry":
				require.Equal(t, core.AllocationLeased, current.Status)
				require.Equal(t, 1, current.Attempts)
				require.Equal(t, "creating", routes.routes["id"].Status)
			case "uncertain":
				require.Equal(t, core.AllocationPending, current.Status)
			default:
				require.Equal(t, core.AllocationFailed, current.Status)
				require.Empty(t, current.RuntimeToken)
				require.Equal(t, "timeout", routes.routes["id"].Status)
				require.Contains(t, search(), "再試行")
				require.False(t, claim("A"))
				require.Empty(t, pass(deadline).Finalized)
			}
		})
	}
}

func initialWaitSeconds(t *testing.T) float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	metrics.RegisterResilience(registry)
	families, err := registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "agentapi_resilience_stall_seconds" {
			continue
		}
		for _, sample := range family.Metric {
			require.Len(t, sample.Label, 1)
			require.Equal(t, "reason", sample.Label[0].GetName())
			if sample.Label[0].GetValue() == "initial_claim_timeout" {
				return sample.Histogram.GetSampleSum()
			}
		}
	}
	return 0
}

func TestRunnerAllocationStartFailureReconciliation(t *testing.T) {
	ctx := t.Context()
	s := &initialWaitStore{Store: infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")}
	a := &core.Allocation{SessionID: "id", Pool: "pool", AuthorizedManagerIDs: []string{"A"}, RuntimeTokenHash: "hash", RuntimeToken: "token"}
	require.NoError(t, s.Enqueue(ctx, a))
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "A", Pool: "pool", TokenHash: "credential"}))
	r := &repositories.SessionRoute{SessionID: "id", Pool: "pool", Transport: repositories.SessionRouteTransportDirectRuntime, Status: "starting", ManagerID: "A", RemoteSessionID: "runner", StartedAt: a.CreatedAt}
	for i := 1; i <= core.MaxStartAttempts; i++ {
		runner, err := s.GetRunner(ctx, "runner")
		require.NoError(t, err)
		require.Equal(t, core.RunnerIdle, runner.Status)
		lease, ok, err := s.ClaimNext(core.WithRunnerClaim(ctx, runner), "pool", "runner", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		r.Generation, r.AllocationID, r.RuntimeTokenHash = lease.Generation, lease.AllocationID, lease.RuntimeTokenHash
		grant := core.WithRunnerResult(ctx, runner, core.AllocationPending, "id", lease.AllocationID, lease.LeaseID, lease.Generation)
		result, err := s.Fail(grant, "id", "runner", lease.LeaseID)
		require.NoError(t, err)
		require.NotEqual(t, lease.RuntimeTokenHash, result.RuntimeTokenHash)
		if i < core.MaxStartAttempts {
			require.Equal(t, core.AllocationPending, result.Status)
		} else {
			require.Equal(t, core.AllocationFailed, result.Status)
		}
	}
	runner, err := s.GetRunner(ctx, "runner")
	require.NoError(t, err)
	require.Equal(t, core.RunnerIdle, runner.Status)
	_, ok, err := s.ClaimNext(core.WithRunnerClaim(ctx, runner), "pool", "runner", time.Minute)
	require.NoError(t, err)
	require.False(t, ok)
	routes := &waitRoutes{reconcileRouteRepo: &reconcileRouteRepo{routes: map[string]*repositories.SessionRoute{"id": r}}}
	c := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, waitCreator{&fakeSessionCreator{}, s}, controllers.WithSessionRouteRepository(routes), controllers.WithSessionRunnerStore(s))
	c.ReconcileSessionRoutes(ctx, controllers.SessionRouteReconcileOptions{DryRun: true})
	require.Equal(t, "starting", routes.routes["id"].Status)
	routes.reject = true
	require.Equal(t, 1, c.ReconcileSessionRoutes(ctx, controllers.SessionRouteReconcileOptions{}).Failed)
	routes.reject = false
	c.ReconcileSessionRoutes(ctx, controllers.SessionRouteReconcileOptions{})
	require.Equal(t, "error", routes.routes["id"].Status)
	require.Empty(t, routes.routes["id"].RemoteSessionID)
}
