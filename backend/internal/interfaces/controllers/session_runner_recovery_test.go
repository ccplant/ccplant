package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"k8s.io/client-go/kubernetes/fake"
)

func TestMissingRunnerRequeuesUnstartedButPreservesStarted(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(map[bool]string{false: "unstarted", true: "started"}[started], func(t *testing.T) {
			ctx := context.Background()
			client := fake.NewSimpleClientset()
			s := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
			routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
			require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "old", ManagerID: "manager", Pool: "pool"}))
			require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool", RuntimeToken: "token", ProvisionSettings: []byte(`{"initial_message":"hello"}`)}))
			a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "old"), "pool", "old", time.Minute)
			require.NoError(t, err)
			require.True(t, ok)
			_, err = s.Acknowledge(testRunnerResult(ctx, s, "old", a, core.AllocationClaimed), a.SessionID, "old", a.LeaseID)
			require.NoError(t, err)
			if started {
				require.NoError(t, s.MarkStarted(ctx, a.SessionID, a.Generation))
			}
			require.NoError(t, routes.Save(ctx, &ports.SessionRoute{SessionID: a.SessionID, ManagerID: "manager", RemoteSessionID: "old", Generation: a.Generation, UserID: "alice", InitialMessage: "hello"}))
			c := NewSessionPoolController(s, routes)
			c.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
			require.NoError(t, s.DeleteRunner(ctx, "old"))
			require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", []string{}))
			recovered, err := s.GetAllocation(ctx, a.SessionID)
			require.NoError(t, err)
			if started {
				require.Equal(t, core.AllocationRunning, recovered.Status)
				require.Equal(t, a.Generation, recovered.Generation)
				return
			}
			require.Equal(t, core.AllocationPending, recovered.Status)
			require.Equal(t, a.Generation+1, recovered.Generation)
			require.Equal(t, a.ProvisionSettings, recovered.ProvisionSettings)
			require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "new", ManagerID: "manager", Pool: "pool"}))
			next, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "new"), "pool", "new", time.Minute)
			require.NoError(t, err)
			require.True(t, ok)
			runner, err := s.GetRunner(ctx, "new")
			require.NoError(t, err)
			require.NoError(t, c.prepareClaimRoute(ctx, next, runner))
			route, err := routes.Get(ctx, a.SessionID)
			require.NoError(t, err)
			require.Equal(t, "new", route.RemoteSessionID)
			require.Equal(t, next.Generation, route.Generation)
			require.Equal(t, next.RuntimeTokenHash, route.RuntimeTokenHash)
			require.Equal(t, "alice", route.UserID)
			require.Equal(t, "hello", route.InitialMessage)
		})
	}
}

func TestMissingAcknowledgedRunnerIsFencedAndCollected(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	client := fake.NewSimpleClientset()
	s := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "missing", ManagerID: "manager", Pool: "pool"}))
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))
	a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "missing"), "pool", "missing", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = s.Acknowledge(testRunnerResult(ctx, s, a.RunnerID, a, core.AllocationClaimed), a.SessionID, a.RunnerID, a.LeaseID)
	require.NoError(t, err)

	c := NewSessionPoolController(s, nil)
	c.now = func() time.Time { return now.Add(2 * time.Minute) }
	require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", nil))
	allocation, err := s.GetAllocation(ctx, a.SessionID)
	require.NoError(t, err)
	require.Equal(t, core.AllocationPending, allocation.Status)
	require.Empty(t, allocation.RunnerID)
	runner, err := s.GetRunner(ctx, "missing")
	require.NoError(t, err)
	require.Equal(t, core.RunnerDraining, runner.Status)
	require.ErrorIs(t, s.CreateRunner(ctx, &core.Runner{ID: "missing", ManagerID: "manager", Pool: "pool"}), core.ErrConflict)

	c.now = func() time.Time { return now.Add(9 * time.Minute) }
	require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", nil))
	_, err = s.GetRunner(ctx, "missing")
	require.NoError(t, err)
	c.now = func() time.Time { return now.Add(11 * time.Minute) }
	require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", nil))
	_, err = s.GetRunner(ctx, "missing")
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestLegacyClaimingOrphanRequiresMissingInventoryAndRetention(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	client := fake.NewSimpleClientset()
	s := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "legacy", ManagerID: "manager", Pool: "pool"}))
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))
	a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "legacy"), "pool", "legacy", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = s.RequeueUnstarted(testObservation(ctx, s, a.SessionID, true), a.SessionID, a.RunnerID, a.Generation)
	require.NoError(t, err)

	c := NewSessionPoolController(s, nil)
	c.now = func() time.Time { return now.Add(9 * time.Minute) }
	require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", nil))
	runner, err := s.GetRunner(ctx, "legacy")
	require.NoError(t, err)
	require.Equal(t, core.RunnerClaiming, runner.Status)

	c.now = func() time.Time { return now.Add(11 * time.Minute) }
	require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", []string{"legacy"}))
	runner, err = s.GetRunner(ctx, "legacy")
	require.NoError(t, err)
	require.Equal(t, core.RunnerClaiming, runner.Status)
	require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", nil))
	runner, err = s.GetRunner(ctx, "legacy")
	require.NoError(t, err)
	require.Equal(t, core.RunnerDraining, runner.Status)

	c.now = func() time.Time { return now.Add(22 * time.Minute) }
	require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", nil))
	_, err = s.GetRunner(ctx, "legacy")
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestMissingRunningRunnerMakesStaleResumeRetryable(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     string
		statusAge  time.Duration
		wantStatus string
	}{
		{name: "stale resuming", status: "resuming", statusAge: 3 * time.Minute, wantStatus: "suspended"},
		{name: "fresh resuming", status: "resuming", statusAge: time.Minute, wantStatus: "resuming"},
		{name: "active", status: "active", statusAge: 3 * time.Minute, wantStatus: "active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now().UTC()
			client := fake.NewSimpleClientset()
			s := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
			routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
			require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "missing", ManagerID: "manager", Pool: "pool"}))
			require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))
			a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "missing"), "pool", "missing", time.Minute)
			require.NoError(t, err)
			require.True(t, ok)
			_, err = s.Acknowledge(testRunnerResult(ctx, s, "missing", a, core.AllocationClaimed), a.SessionID, "missing", a.LeaseID)
			require.NoError(t, err)
			require.NoError(t, s.MarkStarted(ctx, a.SessionID, a.Generation))
			require.NoError(t, routes.Save(ctx, &ports.SessionRoute{
				SessionID: a.SessionID, ManagerID: "manager", RemoteSessionID: "missing",
				Status: tc.status, StatusUpdatedAt: now.Add(-tc.statusAge),
			}))
			require.NoError(t, s.DeleteRunner(ctx, "missing"))

			c := NewSessionPoolController(s, routes)
			c.now = func() time.Time { return now }
			require.NoError(t, c.reconcileMissingManagerRunners(ctx, "manager", []string{}))

			route, err := routes.Get(ctx, a.SessionID)
			require.NoError(t, err)
			require.Equal(t, tc.wantStatus, route.Status)
			if tc.wantStatus == "suspended" {
				require.Equal(t, now, route.StatusUpdatedAt)
			}
			allocation, err := s.GetAllocation(ctx, a.SessionID)
			require.NoError(t, err)
			require.Equal(t, core.AllocationRunning, allocation.Status)
			require.Equal(t, "missing", allocation.RunnerID)
		})
	}
}

func TestRetireEndpointRefusesClaimingRunner(t *testing.T) {
	ctx := context.Background()
	s := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, hash, err := newSessionRunnerToken()
	require.NoError(t, err)
	require.NoError(t, s.CreateManager(ctx, &core.Manager{ID: "manager", Enabled: true, ConnectionTokenHash: hash}))
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))
	_, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "runner"), "pool", "runner", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	c := NewSessionPoolController(s, nil)
	params := map[string]string{"id": "manager", "runnerId": "runner"}
	res := callSessionPoolHandler(t, c.RetireRunner, http.MethodPost, "/internal/session-managers/manager/runners/runner/retire", nil, params, map[string]string{"Authorization": "Bearer " + token})
	require.Equal(t, http.StatusConflict, res.Code)
	res = callSessionPoolHandler(t, c.RetireRunner, http.MethodPost, "/internal/session-managers/manager/runners/runner/retire", nil, params, map[string]string{"Authorization": "Bearer invalid"})
	require.Equal(t, http.StatusUnauthorized, res.Code)
}

func TestRuntimeFencingChecksAllocationEvenWithStaleRoute(t *testing.T) {
	ctx := context.Background()
	s := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "pool", RuntimeToken: "secret"}))
	a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "runner"), "pool", "runner", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	route := &ports.SessionRoute{SessionID: "session-a", Transport: ports.SessionRouteTransportDirectRuntime, RemoteSessionID: "runner", Generation: a.Generation, RuntimeTokenHash: runtimeTokenHash("secret")}
	_, err = s.RequeueUnstarted(testObservation(ctx, s, a.SessionID, true), a.SessionID, "runner", a.Generation)
	require.NoError(t, err)
	runtime := &runtimeControllerStore{}
	controller := NewSessionRuntimeController(runtime, &runtimeRouteRepo{route: route}).WithRunnerStore(s)
	request, rec := runtimeControllerContext(http.MethodGet, "/internal/session-runtime/session-a/requests?generation=1", "secret")
	require.NoError(t, controller.WaitRequests(request))
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Empty(t, runtime.touched)
}

// Keep the registration and supply records in the real store, and expose the
// allocation and profile separately so a test can replace either during WIF.
type runnerRecoveryFixture struct {
	*persistenceFixture
	manager    core.Manager
	runner     core.Runner
	pool       core.LogicalPool
	supplier   core.PoolSupplier
	allocation core.Allocation
	route      ports.SessionRoute
	settings   sessionsettings.SessionSettings
	config     core.Configuration
	proof      sessionsettings.RunnerRecovery
	headers    map[string]string
	tunnel     ESMControlTunnel
}

func newRunnerRecoveryFixture() *runnerRecoveryFixture {
	hash := runtimeTokenHash("runtime-secret")
	f := &runnerRecoveryFixture{
		persistenceFixture: newPersistenceFixture(infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")),
		manager:            core.Manager{ID: "manager-a", Scope: core.ManagerScopeSystem, Enabled: true, ConnectionTokenHash: runtimeTokenHash("manager-secret"), LastHeartbeatAt: time.Now()},
		pool:               core.LogicalPool{Name: "linux", Enabled: true},
		supplier:           core.PoolSupplier{Pool: "linux", ManagerID: "manager-a", Enabled: true},
		runner:             core.Runner{ID: "runner-a", Pool: "linux", ManagerID: "manager-a", Status: core.RunnerRunning, TokenHash: runtimeTokenHash("runner-secret")},
		allocation: core.Allocation{
			AllocationID: "allocation-a", ManagerID: "manager-a", RunnerID: "runner-a", SessionID: "session-a", Generation: 3,
			Pool: "linux", Status: core.AllocationRunning, RuntimeToken: "runtime-secret", RuntimeTokenHash: hash,
			SettingsID: "settings-a", LeaseID: "old-lease", AuthorizedManagerIDs: []string{"manager-a"},
		},
		route: ports.SessionRoute{
			AllocationID: "allocation-a", ManagerID: "manager-a", RemoteSessionID: "runner-a", SessionID: "session-a", Generation: 3,
			Pool: "linux", Transport: ports.SessionRouteTransportDirectRuntime, RuntimeTokenHash: hash,
			Status: "active", UserID: "alice", Scope: "user", AgentType: "codex-acp",
		},
		settings: sessionsettings.SessionSettings{
			Session:        sessionsettings.SessionMeta{ID: "session-a", UserID: "alice", Scope: "user", AgentType: "codex-acp", ResumeFrom: "old-session"},
			Env:            map[string]string{"API_KEY": "private-bootstrap"},
			InitialMessage: "old-prompt", WebhookPayload: "old-webhook", Startup: sessionsettings.StartupConfig{PreScript: "old-script"},
			ParentRuntime: &sessionsettings.ParentRuntimeConfig{Token: "old-runtime"}, Restart: true, RestartID: "old-restart", RemoveFiles: []string{"old-path"},
		},
		config:  core.Configuration{SessionID: "session-a", UserID: "alice", Scope: "user", Phase: "ready", Version: 1},
		proof:   sessionsettings.RunnerRecovery{AllocationID: "allocation-a", ManagerID: "manager-a", RunnerID: "runner-a", SessionID: "session-a", Generation: 3},
		headers: map[string]string{"Authorization": "Bearer runner-secret", "X-Session-Runner-ID": "runner-a"},
	}
	f.proof.Sign(f.allocation.RuntimeToken)
	return f
}

func (f *runnerRecoveryFixture) GetConfiguration(_ context.Context, id string) (*core.Configuration, error) {
	if f.config.SessionID != id {
		return nil, core.ErrNotFound
	}
	return &f.config, nil
}

func (f *runnerRecoveryFixture) recover(t *testing.T, body any) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, f.CreateManager(ctx, &f.manager))
	require.NoError(t, f.CreateLogicalPool(ctx, &f.pool))
	require.NoError(t, f.CreatePoolSupplier(ctx, &f.supplier))
	require.NoError(t, f.CreateRunner(ctx, &f.runner))
	if f.allocation.RunnerRegistration == "" {
		f.allocation.RunnerRegistration = core.RegistrationDigest(&f.runner)
	}
	if f.allocation.ProvisionSettings == nil {
		raw, err := json.Marshal(&f.settings)
		require.NoError(t, err)
		f.allocation.ProvisionSettings = raw
	}
	f.allocations["session-a"] = &f.allocation
	c := NewSessionPoolController(f, &runtimeRouteRepo{route: &f.route}).WithManagerTunnel(f.tunnel)
	return callSessionPoolHandler(t, c.RecoverRunnerAllocation, http.MethodPost, "/internal/session-runners/allocations/session-a/recover", body, map[string]string{"sessionId": "session-a"}, f.headers)
}

func TestRecoverRunnerAllocationRestoresStatusPush(t *testing.T) {
	for _, status := range []core.AllocationStatus{core.AllocationRunning, core.AllocationClaimed} {
		t.Run(string(status), func(t *testing.T) {
			f := newRunnerRecoveryFixture()
			f.allocation.Status = status
			if status == core.AllocationClaimed {
				f.route.Status = "starting"
				f.config.Phase = ""
			} else {
				raw, err := json.Marshal(f.settings)
				require.NoError(t, err)
				f.config.Settings = raw
			}
			res := f.recover(t, f.proof)
			require.Equal(t, http.StatusOK, res.Code)
			require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
			var payload map[string]json.RawMessage
			decodeRecorder(t, res, &payload)
			require.Len(t, payload, 3)
			require.JSONEq(t, `{"allocation_id":"allocation-a","manager_id":"manager-a","session_id":"session-a","generation":3}`, string(payload["allocation"]))
			var settings sessionsettings.SessionSettings
			require.NoError(t, json.Unmarshal(payload["settings"], &settings))
			require.Equal(t, "private-bootstrap", settings.Env["API_KEY"])
			require.Equal(t, "session-a", settings.Session.ID)
			require.False(t, settings.Restart)
			require.Nil(t, settings.ParentRuntime)
			for _, input := range []string{"old-", "runner-secret", "manager-secret", f.proof.Proof} {
				require.NotContains(t, res.Body.String(), input)
			}
			var token string
			require.NoError(t, json.Unmarshal(payload["runtime_token"], &token))
			require.Equal(t, "runtime-secret", token)

			// The replacement's first status push must pass the runtime's own
			// route, generation, allocation and registration checks.
			recorder := &runtimeStatusRecorder{}
			runtime := NewSessionRuntimeController(&runtimeControllerStore{}, &runtimeRouteRepo{route: &f.route}, recorder).WithRunnerStore(f)
			push := callSessionPoolHandler(t, runtime.UpdateStatus, http.MethodPost, "/internal/session-runtime/session-a/status?generation=3",
				map[string]string{"status": "stable"}, map[string]string{"sessionId": "session-a"}, map[string]string{"Authorization": "Bearer " + token})
			require.Equal(t, http.StatusNoContent, push.Code)
			require.Equal(t, "stable", recorder.status)
		})
	}
}

func requireRecoveryDenied(t *testing.T, res *httptest.ResponseRecorder) {
	t.Helper()
	require.GreaterOrEqual(t, res.Code, 400)
	require.Less(t, res.Code, 500)
	requireNoRecoverySecrets(t, res)
}

func requireNoRecoverySecrets(t *testing.T, res *httptest.ResponseRecorder) {
	t.Helper()
	for _, field := range []string{"runtime_token", "runtime-secret", "runner-secret", "settings", "private-bootstrap", "old-"} {
		require.NotContains(t, res.Body.String(), field)
	}
}

func TestRecoverRunnerAllocationWhileNewPollsBlocked(t *testing.T) {
	f := newRunnerRecoveryFixture()
	f.manager.AllocationBlocked = true
	recovered := f.recover(t, f.proof)
	require.Equal(t, http.StatusOK, recovered.Code)

	idle := &core.Runner{
		ID: "runner-b", Pool: f.pool.Name, ManagerID: f.manager.ID,
		Status: core.RunnerIdle, TokenHash: runtimeTokenHash("idle-secret"),
	}
	require.NoError(t, f.CreateRunner(t.Context(), idle))
	c := NewSessionPoolController(f, nil)
	c.now = func() time.Time { return f.manager.LastHeartbeatAt.Add(time.Second) }
	require.ErrorIs(t, c.checkRunnerSupply(t.Context(), idle, &f.manager, true, nil), echo.ErrServiceUnavailable)
	headers := map[string]string{"Authorization": "Bearer idle-secret", "X-Session-Runner-ID": idle.ID}
	poll := callSessionPoolHandler(t, c.ClaimRunnerAllocation, http.MethodGet, "/internal/session-runners/allocations/next?wait=0s", nil, nil, headers)
	require.Equal(t, http.StatusServiceUnavailable, poll.Code)
}

func TestRecoverRunnerAllocationManagerOutageIsRetryable(t *testing.T) {
	f := newRunnerRecoveryFixture()
	f.manager.LastHeartbeatAt = time.Time{}
	res := f.recover(t, f.proof)
	require.Equal(t, http.StatusServiceUnavailable, res.Code)
	requireNoRecoverySecrets(t, res)
}

func TestRecoverRunnerAllocationDeniesUnassignedOrStaleRequests(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*runnerRecoveryFixture)
	}{
		{"missing runner credential", func(f *runnerRecoveryFixture) { delete(f.headers, "Authorization") }},
		{"revoked runner credential", func(f *runnerRecoveryFixture) { f.runner.TokenHash = runtimeTokenHash("rotated") }},
		{"wrong runner header", func(f *runnerRecoveryFixture) { f.headers["X-Session-Runner-ID"] = "runner-b" }},
		{"mixed manager and runner headers", func(f *runnerRecoveryFixture) { f.headers["X-Session-Manager-ID"] = "manager-a" }},
		{"manager credential reused", func(f *runnerRecoveryFixture) { f.manager.ConnectionTokenHash = f.runner.TokenHash }},
		{"registration replaced", func(f *runnerRecoveryFixture) { f.allocation.RunnerRegistration = "stale" }},
		{"idle runner", func(f *runnerRecoveryFixture) { f.runner.Status = core.RunnerIdle }},
		{"retired runner", func(f *runnerRecoveryFixture) { f.runner.Status = core.RunnerDraining }},
		{"credential without proof", func(f *runnerRecoveryFixture) { f.proof.Proof = "" }},
		{"obsolete proof", func(f *runnerRecoveryFixture) { f.proof.Sign("revoked") }},
		{"different session", func(f *runnerRecoveryFixture) {
			f.proof.SessionID = "session-b"
			f.proof.Sign(f.allocation.RuntimeToken)
		}},
		{"different manager", func(f *runnerRecoveryFixture) {
			f.proof.ManagerID = "manager-b"
			f.proof.Sign(f.allocation.RuntimeToken)
		}},
		{"old allocation", func(f *runnerRecoveryFixture) {
			f.proof.AllocationID = "allocation-b"
			f.proof.Sign(f.allocation.RuntimeToken)
		}},
		{"old generation", func(f *runnerRecoveryFixture) { f.proof.Generation--; f.proof.Sign(f.allocation.RuntimeToken) }},
		{"revoked runtime", func(f *runnerRecoveryFixture) { f.allocation.RuntimeToken = "" }},
		{"runtime digest mismatch", func(f *runnerRecoveryFixture) {
			f.route.RuntimeTokenHash = runtimeTokenHash("another")
			f.allocation.RuntimeTokenHash = f.route.RuntimeTokenHash
		}},
		{"manager no longer authorized", func(f *runnerRecoveryFixture) { f.allocation.AuthorizedManagerIDs = []string{"manager-b"} }},
		{"disabled manager", func(f *runnerRecoveryFixture) { f.manager.Enabled = false }},
		{"disabled pool", func(f *runnerRecoveryFixture) { f.pool.Enabled = false }},
		{"disabled supplier", func(f *runnerRecoveryFixture) { f.supplier.Enabled = false }},
		{"draining supplier", func(f *runnerRecoveryFixture) { f.supplier.Draining = true }},
		{"privilege mismatch", func(f *runnerRecoveryFixture) { f.runner.Capabilities = map[string]string{"dind": "true"} }},
		{"runner reassigned", func(f *runnerRecoveryFixture) { f.allocation.RunnerID = "runner-b" }},
		{"completed allocation", func(f *runnerRecoveryFixture) { f.allocation.Status = core.AllocationCompleted }},
		{"unacknowledged lease", func(f *runnerRecoveryFixture) {
			f.allocation.Status = core.AllocationLeased
			f.allocation.LeaseExpiresAt = time.Now().Add(time.Minute)
		}},
		{"indirect route", func(f *runnerRecoveryFixture) { f.route.Transport = "" }},
		{"stale route allocation", func(f *runnerRecoveryFixture) { f.route.AllocationID = "allocation-b" }},
		{"stale route generation", func(f *runnerRecoveryFixture) { f.route.Generation-- }},
		{"stale route token", func(f *runnerRecoveryFixture) { f.route.RuntimeTokenHash = runtimeTokenHash("stale") }},
		{"wrong route pool", func(f *runnerRecoveryFixture) { f.route.Pool = "pool-b" }},
		{"wrong route manager", func(f *runnerRecoveryFixture) { f.route.ManagerID = "manager-b" }},
		{"wrong route runner", func(f *runnerRecoveryFixture) { f.route.RemoteSessionID = "runner-b" }},
		{"pending deletion", func(f *runnerRecoveryFixture) { f.route.DeletionRequestID = "delete-a" }},
		{"suspending", func(f *runnerRecoveryFixture) { f.route.Status = "suspending" }},
		{"suspended", func(f *runnerRecoveryFixture) { f.route.Status = "suspended" }},
		{"resuming", func(f *runnerRecoveryFixture) { f.route.Status = "resuming" }},
		{"terminating", func(f *runnerRecoveryFixture) { f.route.Status = "terminating" }},
		{"terminated", func(f *runnerRecoveryFixture) { f.route.Status = "terminated" }},
		{"missing settings", func(f *runnerRecoveryFixture) { f.allocation.ProvisionSettings = []byte{} }},
		{"other session settings", func(f *runnerRecoveryFixture) { f.settings.Session.ID = "session-b" }},
		{"other owner", func(f *runnerRecoveryFixture) { f.settings.Session.UserID = "bob" }},
		{"other team", func(f *runnerRecoveryFixture) { f.settings.Session.TeamID = "other" }},
		{"other scope", func(f *runnerRecoveryFixture) { f.settings.Session.Scope = "team" }},
		{"other agent", func(f *runnerRecoveryFixture) { f.settings.Session.AgentType = "claude-acp" }},
		{"paused settings", func(f *runnerRecoveryFixture) { f.settings.Paused = true }},
		{"profile restarting", func(f *runnerRecoveryFixture) { f.config.Phase = "restarting" }},
		{"profile owner changed", func(f *runnerRecoveryFixture) { f.config.UserID = "bob" }},
		{"profile settings changed", func(f *runnerRecoveryFixture) { f.config.Settings = []byte(`{}`) }},
		{"missing workload grant", func(f *runnerRecoveryFixture) { f.route.WorkloadIdentityProfile = "profile-a" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRunnerRecoveryFixture()
			tc.change(f)
			requireRecoveryDenied(t, f.recover(t, f.proof))
		})
	}
	t.Run("caller supplied settings", func(t *testing.T) {
		f := newRunnerRecoveryFixture()
		body := struct {
			sessionsettings.RunnerRecovery
			Settings sessionsettings.SessionSettings `json:"settings"`
		}{f.proof, f.settings}
		requireRecoveryDenied(t, f.recover(t, body))
	})
}

type runnerRecoveryTunnel struct {
	t              *testing.T
	revision       string
	beforeResponse func()
	called         bool
}

func (w *runnerRecoveryTunnel) IsConnected(context.Context, string) bool { return true }
func (w *runnerRecoveryTunnel) Do(_ context.Context, managerID, _, _ string, req *http.Request) (*http.Response, error) {
	require.Equal(w.t, "manager-a", managerID)
	require.Equal(w.t, esmcontrol.WorkloadIdentityPath, req.URL.Path)
	var subject core.WorkloadIdentitySubject
	require.NoError(w.t, json.NewDecoder(req.Body).Decode(&subject))
	require.Equal(w.t, core.WorkloadIdentitySubject{Scope: core.SubjectUser, UserID: "alice", Profile: "profile-a"}, subject)
	w.called = true
	if w.beforeResponse != nil {
		w.beforeResponse()
	}
	body := fmt.Sprintf(`{"revision":%q}`, w.revision)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestRecoverRunnerAllocationRechecksWorkloadIdentityAndBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*runnerRecoveryFixture, *runnerRecoveryTunnel)
	}{
		{"current", nil},
		{"grant revoked", func(_ *runnerRecoveryFixture, w *runnerRecoveryTunnel) { w.revision = "revision-b" }},
		{"deletion requested", func(f *runnerRecoveryFixture, _ *runnerRecoveryTunnel) { f.route.DeletionRequestID = "delete-a" }},
		{"profile revision changed", func(f *runnerRecoveryFixture, _ *runnerRecoveryTunnel) { f.config.Version++ }},
		{"settings ID changed", func(f *runnerRecoveryFixture, _ *runnerRecoveryTunnel) { f.allocation.SettingsID = "settings-b" }},
		{"provision settings replaced", func(f *runnerRecoveryFixture, w *runnerRecoveryTunnel) {
			f.settings.Env["API_KEY"] = "replacement"
			raw, err := json.Marshal(f.settings)
			require.NoError(w.t, err)
			f.allocation.ProvisionSettings = raw
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRunnerRecoveryFixture()
			f.route.WorkloadIdentityProfile = "profile-a"
			f.runner.WorkloadIdentity = &core.WorkloadIdentityRunner{Profile: "profile-a", Revision: "revision-a"}
			f.allocation.WorkloadIdentity = &core.WorkloadIdentityGrant{ManagerID: "manager-a", Revision: "revision-a", Subject: core.WorkloadIdentitySubject{Profile: "profile-a", Scope: core.SubjectUser, UserID: "alice"}}
			w := &runnerRecoveryTunnel{t: t, revision: "revision-a"}
			if tc.change != nil {
				w.beforeResponse = func() { tc.change(f, w) }
			}
			f.tunnel = w
			res := f.recover(t, f.proof)
			require.True(t, w.called)
			if tc.change == nil {
				require.Equal(t, http.StatusOK, res.Code)
				return
			}
			requireRecoveryDenied(t, res)
		})
	}
}
