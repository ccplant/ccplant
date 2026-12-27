package sessionrunner

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

func TestClaimAndRetirementAreMutuallyExclusive(t *testing.T) {
	for range 50 {
		s := newVersionedTestStore(t)
		ctx := context.Background()
		require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
		require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))
		ready := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var claimed bool
		var claimErr, retireErr error
		go func() {
			defer wg.Done()
			<-ready
			_, claimed, claimErr = s.ClaimNext(testRunnerClaim(ctx, s, "runner"), "pool", "runner", time.Minute)
		}()
		go func() { defer wg.Done(); <-ready; retireErr = s.RetireRunner(ctx, "manager", "runner") }()
		close(ready)
		wg.Wait()
		require.NoError(t, claimErr)
		if claimed {
			require.ErrorIs(t, retireErr, core.ErrConflict)
		} else {
			require.NoError(t, retireErr)
		}
		runner, err := s.GetRunner(ctx, "runner")
		require.NoError(t, err)
		if claimed {
			require.Equal(t, core.RunnerClaiming, runner.Status)
		} else {
			require.Equal(t, core.RunnerDraining, runner.Status)
		}
		require.NoError(t, s.TouchRunner(ctx, "runner", time.Now()))
		after, err := s.GetRunner(ctx, "runner")
		require.NoError(t, err)
		require.Equal(t, runner.Status, after.Status)
	}
}

func TestConcurrentRunnerTouchesPersistOncePerInterval(t *testing.T) {
	s := newVersionedTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
	var runner core.Runner
	initial, err := s.get(ctx, runnerName("runner"), &runner)
	require.NoError(t, err)
	next := runner.LastSeen.Add(core.RunnerLivenessWriteInterval)

	require.NoError(t, s.TouchRunner(ctx, runner.ID, next.Add(-time.Nanosecond)))
	unchanged, err := s.get(ctx, runnerName("runner"), &runner)
	require.NoError(t, err)
	require.Equal(t, initial.Version, unchanged.Version)

	results := make(chan error, 2)
	runnerID := runner.ID
	for range cap(results) {
		go func() { results <- s.TouchRunner(ctx, runnerID, next) }()
	}
	for range cap(results) {
		require.NoError(t, <-results)
	}
	refreshed, err := s.get(ctx, runnerName("runner"), &runner)
	require.NoError(t, err)
	require.Equal(t, initial.Version+1, refreshed.Version)
	require.True(t, next.Equal(runner.LastSeen))
}

func TestRetirementFencesDelayedRegistration(t *testing.T) {
	s := newVersionedTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.RetireRunner(ctx, "manager", "runner"))
	require.ErrorIs(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}), core.ErrConflict)
	require.NoError(t, s.RetireRunner(ctx, "manager", "runner"))
	require.ErrorIs(t, s.RetireRunner(ctx, "other-manager", "runner"), core.ErrUnauthorized)
}

func TestRecoveredRunnerFenceRequiresDetachedAllocation(t *testing.T) {
	s := newVersionedTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
	require.ErrorIs(t, s.FenceRecoveredRunner(ctx, "manager", "runner"), core.ErrConflict)
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))
	a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "runner"), "pool", "runner", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	require.ErrorIs(t, s.FenceRecoveredRunner(ctx, "manager", "runner"), core.ErrConflict)
	_, err = s.RequeueUnstarted(testObservation(ctx, s, a.SessionID, true), a.SessionID, a.RunnerID, a.Generation)
	require.NoError(t, err)
	require.NoError(t, s.FenceRecoveredRunner(ctx, "manager", "runner"))
	require.NoError(t, s.FenceRecoveredRunner(ctx, "manager", "runner"))
	runner, err := s.GetRunner(ctx, "runner")
	require.NoError(t, err)
	require.Equal(t, core.RunnerDraining, runner.Status)
	require.ErrorIs(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}), core.ErrConflict)
	require.ErrorIs(t, s.FenceRecoveredRunner(ctx, "other-manager", "runner"), core.ErrUnauthorized)
}

func TestUnstartedRecoveryRetainsSettingsAndFencesOldRuntime(t *testing.T) {
	s := newVersionedTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"old", "new"} {
		require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: id, ManagerID: "manager", Pool: "pool"}))
	}
	settings := []byte(`{"initial_message":"hello","session":{"agent_type":"codex-acp"}}`)
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool", RuntimeToken: "original-token", ProvisionSettings: settings, BindingID: "binding", Requirements: map[string]string{"agent_type": "codex-acp"}}))
	a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "old"), "pool", "old", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = s.Acknowledge(testRunnerResult(ctx, s, "old", a, core.AllocationClaimed), a.SessionID, "old", a.LeaseID)
	require.NoError(t, err)
	require.ErrorIs(t, s.RetireRunner(ctx, "manager", "old"), core.ErrConflict)
	recovered, err := s.RequeueUnstarted(testObservation(ctx, s, a.SessionID, true), a.SessionID, "old", a.Generation)
	require.NoError(t, err)
	require.Equal(t, a.Generation+1, recovered.Generation)
	require.Equal(t, settings, recovered.ProvisionSettings)
	require.Equal(t, a.CreatedAt, recovered.CreatedAt)
	require.Equal(t, a.Requirements, recovered.Requirements)
	require.Equal(t, "binding", recovered.BindingID)
	require.NotEqual(t, a.RuntimeToken, recovered.RuntimeToken)
	require.Empty(t, recovered.RunnerID)
	require.ErrorIs(t, s.MarkStarted(ctx, a.SessionID, a.Generation), core.ErrConflict)
	next, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "new"), "pool", "new", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, a.SessionID, next.SessionID)
	require.NoError(t, s.MarkStarted(ctx, next.SessionID, next.Generation))
	_, err = s.Acknowledge(testRunnerResult(ctx, s, "new", next, core.AllocationClaimed), next.SessionID, "new", next.LeaseID)
	require.NoError(t, err)
	_, err = s.RequeueUnstarted(testObservation(ctx, s, next.SessionID, true), next.SessionID, "new", next.Generation)
	require.ErrorIs(t, err, core.ErrConflict)
}

func TestRuntimeStartAndRecoveryAreMutuallyExclusive(t *testing.T) {
	for range 30 {
		s := newVersionedTestStore(t)
		ctx := context.Background()
		require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
		require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))
		a, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "runner"), "pool", "runner", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		var startErr, retryErr error
		ready := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); <-ready; startErr = s.MarkStarted(ctx, a.SessionID, a.Generation) }()
		go func() {
			defer wg.Done()
			<-ready
			_, retryErr = s.RequeueUnstarted(testObservation(ctx, s, a.SessionID, true), a.SessionID, "runner", a.Generation)
		}()
		close(ready)
		wg.Wait()
		require.True(t, (startErr == nil && errors.Is(retryErr, core.ErrConflict)) || (retryErr == nil && errors.Is(startErr, core.ErrConflict)))
	}
}

func TestStaleRecoveryCannotRequeueNewGenerationForSameRunner(t *testing.T) {
	s := newVersionedTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "session", Pool: "pool"}))

	first, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "runner"), "pool", "runner", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	requeued, err := s.RequeueUnstarted(testObservation(ctx, s, first.SessionID, true), first.SessionID, first.RunnerID, first.Generation)
	require.NoError(t, err)
	require.Equal(t, first.Generation+1, requeued.Generation)
	require.NoError(t, s.DeleteRunner(ctx, "runner"))
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))

	second, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "runner"), "pool", "runner", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, requeued.Generation, second.Generation)

	_, err = s.RequeueUnstarted(testObservation(ctx, s, first.SessionID, true), first.SessionID, first.RunnerID, first.Generation)
	require.ErrorIs(t, err, core.ErrConflict)
	current, err := s.GetAllocation(ctx, first.SessionID)
	require.NoError(t, err)
	require.Equal(t, core.AllocationLeased, current.Status)
	require.Equal(t, second.Generation, current.Generation)
	require.Equal(t, second.LeaseID, current.LeaseID)
}

func TestRunnerRegistrationAndGenerationFence(t *testing.T) {
	s := newVersionedTestStore(t)
	ctx := context.Background()
	r := &core.Runner{ID: "r", ManagerID: "m", Pool: "p", TokenHash: "first"}
	require.NoError(t, s.CreateRunner(ctx, r))
	old := core.WithRunnerFence(ctx, r)
	require.NoError(t, s.DeleteRunner(ctx, r.ID))
	next := &core.Runner{ID: r.ID, ManagerID: r.ManagerID, Pool: r.Pool, TokenHash: "second"}
	require.NoError(t, s.CreateRunner(ctx, next))
	require.ErrorIs(t, s.TouchRunner(old, r.ID, time.Now().Add(time.Hour)), core.ErrUnauthorized)
	require.ErrorIs(t, s.RetireRunner(old, r.ManagerID, r.ID), core.ErrUnauthorized)
	require.ErrorIs(t, s.DeleteRunnerIfCurrent(ctx, r), core.ErrConflict)
	require.NoError(t, s.Enqueue(ctx, &core.Allocation{SessionID: "s", Pool: "p"}))
	_, _, err := s.ClaimNext(core.WithRunnerClaim(old, next), "p", "r", time.Minute)
	require.ErrorIs(t, err, core.ErrUnauthorized)
	claimed, found, err := s.ClaimNext(core.WithRunnerClaim(core.WithRunnerFence(ctx, next), next), "p", "r", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	stale := *claimed
	stale.Generation++
	require.ErrorIs(t, s.DeleteRunnerAllocationIfCurrent(ctx, &stale), core.ErrConflict)
	stale = *claimed
	stale.ManagerID = "other"
	require.ErrorIs(t, s.DeleteRunnerAllocationIfCurrent(ctx, &stale), core.ErrConflict)
	require.NoError(t, s.DeleteRunnerAllocationIfCurrent(ctx, claimed))
}

func TestRunnerHeartbeatBeatsCapturedExpiry(t *testing.T) {
	s := newVersionedTestStore(t)
	ctx := context.Background()
	r := &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}
	require.NoError(t, s.CreateRunner(ctx, r))
	expiry := core.WithStaleRunnerFence(ctx, r)
	require.NoError(t, s.TouchRunner(core.WithRunnerFence(ctx, r), r.ID, r.LastSeen.Add(time.Hour)))
	require.ErrorIs(t, s.RetireRunner(expiry, r.ManagerID, r.ID), core.ErrConflict)
}
