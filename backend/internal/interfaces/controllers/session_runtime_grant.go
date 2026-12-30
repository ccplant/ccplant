package controllers

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"golang.org/x/sync/errgroup"
)

type runtimeOperationKind uint8

const (
	readCommands runtimeOperationKind = iota + 1
	postFrames
	reportStatus
	requestCheckpoint
)

type runtimeGrant struct {
	request                                          *http.Request
	operation                                        runtimeOperationKind
	session, manager, runner, pool, allocation, hash string
	generation                                       int64
}

func freshSessionRoute(ctx context.Context, repo repositories.SessionRouteRepository, id string) (*repositories.SessionRoute, error) {
	if fresh, ok := repo.(interface {
		GetFresh(context.Context, string) (*repositories.SessionRoute, error)
	}); ok {
		return fresh.GetFresh(ctx, id)
	}
	return repo.Get(ctx, id)
}

func runtimeAllocationMatches(a *core.Allocation, r *repositories.SessionRoute, now time.Time) bool {
	return a.CurrentRuntime(r.SessionID, r.Pool, r.ManagerID, r.RemoteSessionID, r.RuntimeTokenHash, r.Generation, now) && a.AllocationID != "" && (r.AllocationID == "" || a.AllocationID == r.AllocationID)
}
func runtimeRegistrationMatches(a *core.Allocation, runner *core.Runner) bool {
	return runner != nil && runner.ID == a.RunnerID && runner.ManagerID == a.ManagerID && runner.Pool == a.Pool && (runner.Status == core.RunnerRunning || runner.Status == core.RunnerClaiming) && a.RunnerRegistration != "" && core.RegistrationDigest(runner) == a.RunnerRegistration
}

// Pool routes are projections. Neither a still valid route token nor a
// manager heartbeat establishes that its runner still owns the allocation.
func currentRuntimeAssignment(ctx context.Context, store core.Store, r *repositories.SessionRoute, now time.Time) (string, bool) {
	if r == nil || r.SessionID == "" || r.DeletionRequestID != "" || ctx.Err() != nil {
		return "", false
	}
	if r.Pool == "" {
		return "", r.AllocationID == ""
	}
	if store == nil || r.ManagerID == "" || r.RemoteSessionID == "" {
		return "", false
	}
	// The route already identifies all three records. Read them concurrently
	// on each check and verify their association before issuing a grant.
	var a *core.Allocation
	var m *core.Manager
	var runner *core.Runner
	group, readCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) { a, err = store.GetAllocation(readCtx, r.SessionID); return err })
	group.Go(func() (err error) { m, err = store.GetManager(readCtx, r.ManagerID); return err })
	group.Go(func() (err error) { runner, err = store.GetRunner(readCtx, r.RemoteSessionID); return err })
	if group.Wait() != nil || ctx.Err() != nil || !runtimeAllocationMatches(a, r, now) {
		return "", false
	}
	if m == nil || !m.Enabled || m.ID != a.ManagerID || !runtimeRegistrationMatches(a, runner) {
		return "", false
	}
	return a.AllocationID, true
}
func (c *SessionRuntimeController) runtimeGrant(ctx echo.Context, r *repositories.SessionRoute, op runtimeOperationKind) (runtimeGrant, bool) {
	id, ok := currentRuntimeAssignment(ctx.Request().Context(), c.runners, r, time.Now())
	if !ok {
		return runtimeGrant{}, false
	}
	return runtimeGrant{ctx.Request(), op, r.SessionID, r.ManagerID, r.RemoteSessionID, r.Pool, id, r.RuntimeTokenHash, r.Generation}, true
}
func (g runtimeGrant) current(c *SessionRuntimeController, ctx echo.Context, op runtimeOperationKind) bool {
	if g.request == nil || ctx.Request() != g.request || op != g.operation || ctx.Param("sessionId") != g.session {
		return false
	}
	var r *repositories.SessionRoute
	var code int
	if op == requestCheckpoint && ctx.Request().Header.Get("X-Checkpoint-Token") != "" {
		r, code = c.checkpointRoute(ctx)
	} else {
		r, code = AuthorizeSessionRuntimeCredential(ctx, c.routes)
	}
	if code != http.StatusOK {
		return false
	}
	fresh, ok := c.runtimeGrant(ctx, r, op)
	return ok && fresh == g
}

// AuthorizeAssignedRuntime also fences internal consumers outside the runtime tunnel.
func AuthorizeAssignedRuntime(ctx echo.Context, routes repositories.SessionRouteRepository, store core.Store) (*repositories.SessionRoute, int) {
	r, status := AuthorizeSessionRuntimeCredential(ctx, routes)
	if status != http.StatusOK {
		return nil, status
	}
	if _, ok := currentRuntimeAssignment(ctx.Request().Context(), store, r, time.Now()); !ok {
		return nil, http.StatusForbidden
	}
	return r, http.StatusOK
}
