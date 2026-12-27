package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	coreallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestNewSessionManagerRuntimeRequiresRedis(t *testing.T) {
	_, err := NewSessionManagerRuntime(context.Background(), &config.Config{}, false)
	if err == nil || err.Error() != "session-manager Redis is required" {
		t.Fatalf("error = %v, want Redis required", err)
	}
}

func TestNewSessionManagerRuntimeRemoteModeDoesNotRequireRedis(t *testing.T) {
	cfg := &config.Config{}
	cfg.SessionManager.UpstreamURL = "https://parent.example.com"
	cfg.SessionManager.ConnectionToken = "connection-token"
	cfg.SessionManager.ID = "manager-id"

	_, err := NewSessionManagerRuntime(context.Background(), cfg, false)
	if err == nil || err.Error() != "session-manager internal API token is required" {
		t.Fatalf("error = %v, want internal API token required after Redis validation is skipped", err)
	}
}

func TestRemoteSessionStateDownloadURLFallsBackToStreamingRoute(t *testing.T) {
	e := echo.New()
	provisioner := controllers.NewProvisionerController(nil, nil, nil, nil)
	registerSessionStateRoutes(e, provisioner, false, true)

	req := httptest.NewRequest(http.MethodGet, "/internal/session-state/runtime-1/download-url?snapshot_id=tpl_snapshot_1", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotImplemented)
	}
}

func TestFetchParentRuntimeProfile(t *testing.T) {
	var gotPath, gotAuthorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuthorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"revision":"revision-a","profile":{"version":1,"kubernetes":{"network_filter_image":"nfa:parent"},"scia":{},"moli":{}}}`))
	}))
	defer server.Close()

	profile, err := fetchParentRuntimeProfile(context.Background(), server.URL, "manager-a", "connection-token")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/internal/session-managers/manager-a/runtime-profile" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuthorization != "Bearer connection-token" {
		t.Fatalf("authorization = %q", gotAuthorization)
	}
	if profile.Kubernetes.NetworkFilterImage != "nfa:parent" {
		t.Fatalf("network filter image = %q", profile.Kubernetes.NetworkFilterImage)
	}
}

func TestFetchParentRuntimeProfileRequiresProfile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"revision":"revision-a"}`))
	}))
	defer server.Close()

	_, err := fetchParentRuntimeProfile(context.Background(), server.URL, "manager-a", "connection-token")
	if err == nil || err.Error() != "runtime profile response did not contain a profile" {
		t.Fatalf("error = %v", err)
	}
}

func TestRemoteSessionManagerStoresDoNotUseRedis(t *testing.T) {
	cfg := &config.Config{}
	cfg.Redis.Addr = "redis.example.invalid:6379"

	statusRepo := buildSessionManagerStatusEventRepository(cfg, true)
	if _, ok := statusRepo.(*repositories.NoopStatusRepository); !ok {
		t.Fatalf("status repository = %T, want *repositories.NoopStatusRepository", statusRepo)
	}
	if controlStore := buildSessionManagerControlStore(cfg, true); controlStore != nil {
		t.Fatalf("control store = %T, want nil", controlStore)
	}
}

func TestUpstreamManagedFilesProxyUsesManagerAuthentication(t *testing.T) {
	var gotPath, gotAuthorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuthorization = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	proxy := newUpstreamManagedFilesProxy(server.URL, "manager-a", "connection-token")
	err := proxy.SaveManagedFiles(context.Background(), "session-a", "alice", "sync-a",
		[]sessionsettings.ManagedFile{{Path: sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth], Content: "updated"}}, map[string]string{"auth": "old"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/internal/session-managers/manager-a/sessions/session-a/managed-files" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuthorization != "Bearer connection-token" {
		t.Fatalf("authorization = %q", gotAuthorization)
	}
}

type fakeLeaderElectionRunner struct {
	run func(context.Context)
}

func (r fakeLeaderElectionRunner) Run(ctx context.Context) { r.run(ctx) }

func TestRunRecoveringLeaderElectionRestartsAfterElectionStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runs := 0
	runRecoveringLeaderElection(ctx, time.Millisecond, func() (leaderElectionRunner, error) {
		return fakeLeaderElectionRunner{run: func(context.Context) {
			runs++
			if runs == 3 {
				cancel()
			}
		}}, nil
	})

	if runs != 3 {
		t.Fatalf("leader election runs = %d, want 3", runs)
	}
}

func TestRunRecoveringLeaderElectionRetriesInitialization(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	attempts := 0
	runs := 0
	runRecoveringLeaderElection(ctx, time.Millisecond, func() (leaderElectionRunner, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("temporary initialization failure")
		}
		return fakeLeaderElectionRunner{run: func(context.Context) {
			runs++
			cancel()
		}}, nil
	})

	if attempts != 2 || runs != 1 {
		t.Fatalf("attempts = %d, runs = %d; want 2 and 1", attempts, runs)
	}
}

type fakeSessionManagerStockPurger struct {
	called bool
	err    error
}

func (f *fakeSessionManagerStockPurger) PurgeStockSessions(context.Context) error {
	f.called = true
	return f.err
}

func TestPurgeSessionManagerStockPurgesCompleteInventory(t *testing.T) {
	purger := &fakeSessionManagerStockPurger{}
	if err := purgeSessionManagerStock(context.Background(), purger); err != nil {
		t.Fatal(err)
	}
	if !purger.called {
		t.Fatal("PurgeStockSessions was not called")
	}
}

func TestPurgeSessionManagerStockReturnsPurgeFailure(t *testing.T) {
	want := errors.New("kubernetes unavailable")
	purger := &fakeSessionManagerStockPurger{err: want}
	if err := purgeSessionManagerStock(context.Background(), purger); !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

type fakeRunnerInfrastructure struct {
	mu          sync.Mutex
	idle        map[bool]int
	idleErr     map[bool]error
	total       int
	totalErr    error
	created     int
	createdDinD []bool
	registered  map[string]struct{}
	operations  []string
	purgedPools []string
}

func (f *fakeRunnerInfrastructure) DeleteRunnerSessionsNotRegistered(_ context.Context, registered map[string]struct{}) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registered = registered
	f.operations = append(f.operations, "cleanup")
	return nil
}

func (f *fakeRunnerInfrastructure) CountStockSessionsForPool(_ context.Context, _ string, dind bool) (int, error) {
	return f.idle[dind], f.idleErr[dind]
}

func (f *fakeRunnerInfrastructure) CountRunnerSessionsForPool(context.Context, string) (int, error) {
	return f.total, f.totalErr
}

func (f *fakeRunnerInfrastructure) CreateStockSessionForPool(_ context.Context, _ string, dind bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created++
	f.createdDinD = append(f.createdDinD, dind)
	f.operations = append(f.operations, "create")
	return nil
}

func (f *fakeRunnerInfrastructure) PurgeStockSessionsForPool(_ context.Context, pool string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purgedPools = append(f.purgedPools, pool)
	f.operations = append(f.operations, "purge")
	return nil
}

func TestReconcileSessionRunnerHeartbeatCleansBeforeReplenishing(t *testing.T) {
	manager := &fakeRunnerInfrastructure{}
	registered := []string{"existing-runner"}
	reconcileSessionRunnerHeartbeat(context.Background(), manager, []*sessionrunnercore.PoolSupplier{{
		Pool: "managed", Enabled: true, MinIdle: 1, MaxRunners: 20,
	}}, &registered)

	if len(manager.operations) != 3 || manager.operations[0] != "cleanup" {
		t.Fatalf("operations = %v, want cleanup followed by two creates", manager.operations)
	}
	if manager.created != 2 {
		t.Fatalf("created %d runners, want 2", manager.created)
	}
	if len(manager.createdDinD) != 2 || manager.createdDinD[0] || !manager.createdDinD[1] {
		t.Fatalf("created DinD variants = %v, want [false true]", manager.createdDinD)
	}
}

func TestReconcileSessionRunnerPoolsUsesInfrastructureInventory(t *testing.T) {
	manager := &fakeRunnerInfrastructure{}
	reconcileSessionRunnerPools(context.Background(), manager, []*sessionrunnercore.PoolSupplier{{
		Pool: "managed", Enabled: true, MinIdle: 3, MaxRunners: 20,
		// The upstream registry is deliberately stale. Local infrastructure is
		// authoritative for capacity reconciliation.
		IdleRunners: 3, TotalRunners: 3,
	}})
	if manager.created != 6 {
		t.Fatalf("created %d runners, want 6", manager.created)
	}
}

func TestReconcileSessionRunnerPoolsCreatesOnDemandWhenMinIdleIsZero(t *testing.T) {
	manager := &fakeRunnerInfrastructure{}
	reconcileSessionRunnerPools(context.Background(), manager, []*sessionrunnercore.PoolSupplier{{
		Pool: "managed", Enabled: true, MinIdle: 0, MaxRunners: 20,
		PendingRunners: map[string]int{"false": 1, "true": 2},
	}})
	if manager.created != 3 {
		t.Fatalf("created %d runners, want 3", manager.created)
	}
	if got := manager.createdDinD; len(got) != 3 || got[0] || !got[1] || !got[2] {
		t.Fatalf("created DinD variants = %v, want [false true true]", got)
	}
}

func TestReconcileSessionRunnerPoolsMinIdleZeroWithoutDemandCreatesNothing(t *testing.T) {
	manager := &fakeRunnerInfrastructure{}
	reconcileSessionRunnerPools(context.Background(), manager, []*sessionrunnercore.PoolSupplier{{
		Pool: "managed", Enabled: true, MinIdle: 0, MaxRunners: 20,
	}})
	if manager.created != 0 {
		t.Fatalf("created %d runners without demand", manager.created)
	}
}

func TestReconcileSessionRunnerPoolsReplacesLocallyStaleRunner(t *testing.T) {
	manager := &fakeRunnerInfrastructure{idle: map[bool]int{false: 1}, total: 1}
	reconcileSessionRunnerPools(context.Background(), manager, []*sessionrunnercore.PoolSupplier{{
		Pool: "managed", Enabled: true, MinIdle: 1, MaxRunners: 20,
		IdleRunners: 0, TotalRunners: 0,
	}})
	if manager.created != 1 {
		t.Fatalf("created %d runners, want 1", manager.created)
	}
	if len(manager.createdDinD) != 1 || !manager.createdDinD[0] {
		t.Fatalf("created DinD variants = %v, want [true]", manager.createdDinD)
	}
}

func TestReconcileSessionRunnerPoolKeepsSuccessfulIdleVariantOnPartialCountFailure(t *testing.T) {
	manager := &fakeRunnerInfrastructure{idleErr: map[bool]error{false: errors.New("plain inventory unavailable")}}
	reconcileSessionRunnerPool(context.Background(), manager, &sessionrunnercore.PoolSupplier{
		Pool: "managed", Enabled: true, MinIdle: 1, MaxRunners: 20,
	})
	if manager.created != 1 || len(manager.createdDinD) != 1 || !manager.createdDinD[0] {
		t.Fatalf("created variants = %v, want only DinD after plain inventory failure", manager.createdDinD)
	}
}

func TestReconcileSessionRunnerPoolsPurgesDisabledAndDrainingPools(t *testing.T) {
	manager := &fakeRunnerInfrastructure{}
	reconcileSessionRunnerPools(context.Background(), manager, []*sessionrunnercore.PoolSupplier{
		{Pool: "disabled", Enabled: false, MinIdle: 1},
		{Pool: "draining", Enabled: true, Draining: true, MinIdle: 1},
	})
	if len(manager.purgedPools) != 2 || manager.purgedPools[0] != "disabled" || manager.purgedPools[1] != "draining" {
		sort.Strings(manager.purgedPools)
	}
	if len(manager.purgedPools) != 2 || manager.purgedPools[0] != "disabled" || manager.purgedPools[1] != "draining" {
		t.Fatalf("purged pools = %v, want [disabled draining]", manager.purgedPools)
	}
	if manager.created != 0 {
		t.Fatalf("created %d runners for unavailable pools", manager.created)
	}
}

type concurrentInventoryRunnerInfrastructure struct {
	started chan string
	release chan struct{}
}

func (f *concurrentInventoryRunnerInfrastructure) CountStockSessionsForPool(_ context.Context, _ string, dind bool) (int, error) {
	f.started <- "idle-" + strconv.FormatBool(dind)
	<-f.release
	return 0, nil
}

func (f *concurrentInventoryRunnerInfrastructure) CountRunnerSessionsForPool(context.Context, string) (int, error) {
	f.started <- "total"
	<-f.release
	return 0, nil
}

func (*concurrentInventoryRunnerInfrastructure) CreateStockSessionForPool(context.Context, string, bool) error {
	return nil
}
func (*concurrentInventoryRunnerInfrastructure) PurgeStockSessionsForPool(context.Context, string) error {
	return nil
}

func TestReconcileSessionRunnerPoolSnapshotsInventoryConcurrently(t *testing.T) {
	manager := &concurrentInventoryRunnerInfrastructure{started: make(chan string, 3), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		reconcileSessionRunnerPool(context.Background(), manager, &sessionrunnercore.PoolSupplier{Pool: "managed", Enabled: true})
		close(done)
	}()

	seen := map[string]bool{}
	for range 3 {
		select {
		case operation := <-manager.started:
			seen[operation] = true
		case <-time.After(time.Second):
			t.Fatal("inventory calls did not overlap")
		}
	}
	close(manager.release)
	<-done
	for _, operation := range []string{"total", "idle-false", "idle-true"} {
		if !seen[operation] {
			t.Fatalf("missing concurrent operation %q: %v", operation, seen)
		}
	}
}

func TestReconcileOrphanedSessionRunnersUsesParentInventory(t *testing.T) {
	manager := &fakeRunnerInfrastructure{}
	reconcileOrphanedSessionRunners(context.Background(), manager, []string{"runner-a", "runner-b"})
	if len(manager.registered) != 2 {
		t.Fatalf("registered runner count = %d, want 2", len(manager.registered))
	}
	if _, ok := manager.registered["runner-a"]; !ok {
		t.Fatal("runner-a missing from registered inventory")
	}
}

type durableAllocationQueue struct {
	allocation *coreallocation.AllocationRequest
	getErr     error
	completed  bool
}

func (q *durableAllocationQueue) SubmitExternalSessionAllocation(context.Context, string, string, *sessionsettings.SessionSettings, *entities.RunServerRequest, *coreallocation.RuntimeBootstrap) error {
	return nil
}

func (q *durableAllocationQueue) GetSessionAllocation(context.Context, string) (*coreallocation.AllocationRequest, error) {
	return q.allocation, q.getErr
}

func (q *durableAllocationQueue) NextSessionAllocation(context.Context, time.Duration) (*coreallocation.AllocationRequest, bool, error) {
	return q.allocation, q.allocation != nil, nil
}

func (q *durableAllocationQueue) CompleteSessionAllocation(context.Context, string, coreallocation.AllocationResult) (*coreallocation.AllocationRequest, error) {
	q.completed = true
	return q.allocation, nil
}

func (q *durableAllocationQueue) NextExternalSessionAllocation(context.Context, string, time.Duration) (*coreallocation.AllocationRequest, bool, error) {
	return nil, false, nil
}

func (q *durableAllocationQueue) CompleteExternalSessionAllocation(context.Context, string, coreallocation.AllocationResult) (*coreallocation.AllocationRequest, error) {
	return nil, nil
}

type recordingSessionRouteRepository struct {
	route   *portrepos.SessionRoute
	saveErr error
}

func (r *recordingSessionRouteRepository) Save(_ context.Context, route *portrepos.SessionRoute) error {
	r.route = route
	return r.saveErr
}

func (r *recordingSessionRouteRepository) Get(context.Context, string) (*portrepos.SessionRoute, error) {
	return nil, nil
}

func (r *recordingSessionRouteRepository) List(context.Context, string) ([]*portrepos.SessionRoute, error) {
	return nil, nil
}

func (r *recordingSessionRouteRepository) Delete(context.Context, string) error { return nil }

func TestLocalAllocationClientCompleteRestoresRouteFromDurableAllocation(t *testing.T) {
	queue := &durableAllocationQueue{allocation: &coreallocation.AllocationRequest{AllocationID: "request", Generation: 1, Status: coreallocation.StatusAllocating,
		SessionID: "public-id",
		Request: &entities.RunServerRequest{
			UserID:         "user-id",
			Scope:          entities.ScopeTeam,
			TeamID:         "org/team",
			Tags:           map[string]string{"source": "webhook"},
			InitialMessage: "review this",
		},
	}}
	routes := &recordingSessionRouteRepository{}
	client := newLocalAllocationClient(queue, routes)

	err := client.Complete(context.Background(), "public-id", coreallocation.AllocationResult{AllocationID: "request", Generation: 1,
		Status:             coreallocation.StatusAssigned,
		AllocatedSessionID: "runtime-id",
	})
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if routes.route == nil {
		t.Fatal("Complete() did not persist a session route")
	}
	if routes.route.SessionID != "public-id" || routes.route.RemoteSessionID != "runtime-id" {
		t.Fatalf("route IDs = %q -> %q", routes.route.SessionID, routes.route.RemoteSessionID)
	}
	if routes.route.UserID != "user-id" || routes.route.Scope != string(entities.ScopeTeam) || routes.route.TeamID != "org/team" {
		t.Fatalf("route owner metadata = %#v", routes.route)
	}
	if routes.route.InitialMessage != "review this" || routes.route.Tags["source"] != "webhook" {
		t.Fatalf("route session metadata = %#v", routes.route)
	}
	if !queue.completed {
		t.Fatal("Complete() did not acknowledge the allocation")
	}
}

func TestLocalAllocationClientCompleteKeepsAllocationWhenRouteSaveFails(t *testing.T) {
	queue := &durableAllocationQueue{allocation: &coreallocation.AllocationRequest{AllocationID: "request", Generation: 1, Status: coreallocation.StatusAllocating, SessionID: "public-id"}}
	routes := &recordingSessionRouteRepository{saveErr: errors.New("route unavailable")}
	client := newLocalAllocationClient(queue, routes)

	err := client.Complete(context.Background(), "public-id", coreallocation.AllocationResult{AllocationID: "request", Generation: 1,
		Status:             coreallocation.StatusAssigned,
		AllocatedSessionID: "runtime-id",
	})
	if err == nil {
		t.Fatal("Complete() error = nil, want route save error")
	}
	if queue.completed {
		t.Fatal("Complete() acknowledged allocation after route save failure")
	}
}

func TestLocalAllocationClientCompleteFailsWhenDurableAllocationIsMissing(t *testing.T) {
	queue := &durableAllocationQueue{getErr: errors.New("not found")}
	client := newLocalAllocationClient(queue, &recordingSessionRouteRepository{})

	err := client.Complete(context.Background(), "public-id", coreallocation.AllocationResult{AllocationID: "request", Generation: 1,
		Status:             coreallocation.StatusAssigned,
		AllocatedSessionID: "runtime-id",
	})
	if err == nil {
		t.Fatal("Complete() error = nil, want durable allocation error")
	}
	if queue.completed {
		t.Fatal("Complete() acknowledged missing allocation")
	}
}
