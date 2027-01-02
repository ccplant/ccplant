package controllers

import (
	"context"
	"time"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/metrics"
)

// The failed receipt is written before the route. Reconciliation can replay
// this projection after a crash without touching a new allocation or deletion.
func failedStartRoute(r *repositories.SessionRoute, a *core.Allocation, now time.Time) *repositories.SessionRoute {
	if r == nil || a == nil || a.Status != core.AllocationFailed || a.Attempts < core.MaxStartAttempts ||
		a.RunnerID != "" || a.ManagerID != "" || a.LeaseID != "" || a.RuntimeTokenHash == "" ||
		r.Transport != repositories.SessionRouteTransportDirectRuntime || r.DeletionRequestID != "" ||
		(r.Status != "starting" && r.Status != "creating") || r.SessionID != a.SessionID ||
		r.Pool != a.Pool || r.AllocationID == "" || r.AllocationID != a.AllocationID || r.Generation+1 != a.Generation {
		return nil
	}
	next := *r
	next.Status, next.StatusUpdatedAt = "error", now
	next.ManagerID, next.RemoteSessionID = "", ""
	next.Generation, next.RuntimeTokenHash = a.Generation, a.RuntimeTokenHash
	return &next
}

func initialPoolRoute(r *repositories.SessionRoute) bool {
	return r.Transport == repositories.SessionRouteTransportDirectRuntime && r.Generation == 1 && r.ManagerID == "" && r.RemoteSessionID == "" && r.Pool != "" && r.RuntimeTokenHash != "" && !r.StartedAt.IsZero() && r.DeletionRequestID == ""
}

func initialAllocationMatches(r *repositories.SessionRoute, a *core.Allocation) bool {
	return a != nil && a.SessionID == r.SessionID && a.Pool == r.Pool && a.Generation == r.Generation && a.RuntimeTokenHash == r.RuntimeTokenHash && a.AllocationID != "" && (r.AllocationID == "" || r.AllocationID == a.AllocationID)
}

func (c *SessionController) stopInitialWait(ctx context.Context, r *repositories.SessionRoute, a *core.Allocation) error {
	if !initialAllocationMatches(r, a) {
		return core.ErrConflict
	}
	if a.Status == core.AllocationFailed && a.Attempts == 0 && a.RunnerID == "" && a.ManagerID == "" && a.LeaseID == "" {
		return nil
	}
	store, ok := c.sessionRunnerStore.(interface {
		FailUnclaimed(context.Context, *core.Allocation) error
	})
	if !ok || !a.InitialWait() {
		return core.ErrConflict
	}
	return store.FailUnclaimed(core.WithCancellation(ctx, a), a)
}

func (c *SessionController) expireInitialWait(ctx context.Context, r *repositories.SessionRoute, a *core.Allocation, now time.Time, dry bool) (bool, error) {
	if !initialPoolRoute(r) || r.Status != "creating" || !initialAllocationMatches(r, a) || (!a.InitialWait() && a.Status != core.AllocationFailed) || now.Before(r.StartedAt.Add(core.InitialClaimWait)) || now.Before(a.CreatedAt.Add(core.InitialClaimWait)) {
		return false, nil
	}
	if dry {
		return true, nil
	}
	if err := c.stopInitialWait(ctx, r, a); err != nil {
		return false, err
	}
	next := *r
	next.Status = "timeout"
	next.StatusUpdatedAt = now
	next.AllocationID = a.AllocationID
	if err := c.sessionRouteRepo.Save(ctx, &next); err != nil {
		return false, err
	}
	metrics.InitialClaimTimeout(now.Sub(r.StartedAt))
	c.recordSessionStatusUsage(ctx, repositories.SessionStatusEvent{SessionID: r.SessionID, Status: next.Status, Timestamp: now})
	return true, nil
}

// A crash between deleting the route and cleaning up the allocation leaves
// a failed receipt. Confirm absence against fresh storage before removing it.
func (c *SessionController) cleanupFailedWaits(ctx context.Context, allocations map[string]*core.Allocation, routes []*repositories.SessionRoute, result *SessionRouteReconcileResult) {
	store, ok := c.sessionRunnerStore.(interface {
		DeleteAllocation(context.Context, string) error
	})
	if !ok {
		return
	}
	failed := map[string]*core.Allocation{}
	for id, a := range allocations {
		if a.Status == core.AllocationFailed && ((a.Generation == 1 && a.Attempts == 0) || a.Attempts >= core.MaxStartAttempts) && a.ManagerID == "" && a.RunnerID == "" && a.LeaseID == "" && a.AllocationID != "" {
			failed[id] = a
		}
	}
	if len(failed) == 0 {
		return
	}
	for _, r := range routes {
		if r != nil {
			delete(failed, r.SessionID)
		}
	}
	for id, a := range failed {
		route, err := freshSessionRoute(ctx, c.sessionRouteRepo, id)
		if err != nil {
			result.Failed++
			continue
		}
		if route != nil {
			continue
		}
		if err := store.DeleteAllocation(core.WithCancellation(ctx, a), id); err != nil {
			result.Failed++
			continue
		}
		result.Finalized["orphaned_initial_wait"]++
	}
}
