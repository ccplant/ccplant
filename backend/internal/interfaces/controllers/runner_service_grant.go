package controllers

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

type registerRunnerOp struct{}
type retireRunnerOp struct{}
type pollRunnerOp struct{}
type heartbeatRunnerOp struct{}
type recoverRunnerOp struct{}
type runnerServiceGrant[O interface {
	registerRunnerOp | retireRunnerOp | pollRunnerOp | heartbeatRunnerOp | recoverRunnerOp
}] struct {
	op                O
	request           *http.Request
	identity          core.RunnerIdentity
	managerCredential string
}

func (g runnerServiceGrant[O]) matches(req *http.Request, r *core.Runner) bool {
	if req == nil || len(req.Header.Values("Authorization")) != 1 || req != g.request || req.Context().Err() != nil || r == nil || r.ID == "" || r.ManagerID == "" || g.identity != core.IdentityOf(r) {
		return false
	}
	switch any(g.op).(type) {
	case registerRunnerOp:
		return req.Method == http.MethodPost && len(req.Header.Values("X-Session-Manager-ID")) == 1 && len(req.Header.Values("X-Session-Runner-ID")) == 0 && req.Header.Get("X-Session-Manager-ID") == r.ManagerID && verifySessionRunnerToken(g.managerCredential, bearerToken(req))
	case retireRunnerOp:
		if req.Method != http.MethodPost {
			return false
		}
		return verifySessionRunnerToken(g.managerCredential, bearerToken(req))
	case pollRunnerOp:
		// Claiming runners may retry delivery of their own lease only.
		if req.Method != http.MethodGet || (r.Status != core.RunnerIdle && r.Status != core.RunnerClaiming) {
			return false
		}
	case heartbeatRunnerOp:
		if r.Status != core.RunnerIdle && r.Status != core.RunnerClaiming && r.Status != core.RunnerRunning {
			return false
		}
	case recoverRunnerOp:
		if req.Method != http.MethodPost || r.Status != core.RunnerRunning {
			return false
		}
	}
	return r.Pool != "" && len(req.Header.Values("X-Session-Runner-ID")) == 1 && len(req.Header.Values("X-Session-Manager-ID")) == 0 && req.Header.Get("X-Session-Runner-ID") == r.ID && verifySessionRunnerToken(r.TokenHash, bearerToken(req))
}

func (c *SessionPoolController) runnerSupply(ctx context.Context, r *core.Runner, credential string, poll bool) bool {
	return c.runnerSupplyForAllocation(ctx, r, credential, poll, nil)
}

func (c *SessionPoolController) runnerSupplyForAllocation(ctx context.Context, r *core.Runner, credential string, poll bool, requirements map[string]string) bool {
	manager, err := c.store.GetManager(ctx, r.ManagerID)
	return err == nil && manager != nil && manager.ConnectionTokenHash == credential &&
		c.checkRunnerSupply(ctx, r, manager, poll, requirements) == nil
}

// Recovery distinguishes a temporary control-plane outage from a revoked
// assignment. Existing registration and claim callers deny either failure.
func (c *SessionPoolController) checkRunnerSupply(ctx context.Context, r *core.Runner, manager *core.Manager, poll bool, requirements map[string]string) error {
	_, err := c.runnerSupplyDecision(ctx, r, manager, poll, requirements)
	return err
}

func (c *SessionPoolController) runnerSupplyDecision(ctx context.Context, r *core.Runner, manager *core.Manager, poll bool, requirements map[string]string) (string, error) {
	if manager.ID != r.ManagerID || !manager.Enabled || manager.Draining {
		return "poll_manager_unavailable", core.ErrUnauthorized
	}
	if poll {
		// Only recovery accepts a running runner. Its existing assignment
		// requires a live manager, even when new allocations are blocked.
		recovering := r.Status == core.RunnerRunning
		available := core.ManagerHeartbeatFresh(manager, sessionManagerHeartbeatTTL, c.now()) && (recovering || !manager.AllocationBlocked)
		if c.liveness != nil {
			var err error
			if recovering {
				available, err = c.liveness.IsManagerConnected(ctx, manager.ID)
			} else {
				available, err = core.AllocationReady(ctx, c.liveness, manager.ID)
			}
			if err != nil {
				return "poll_liveness_lookup_failed", err
			}
		}
		if !available {
			return "poll_manager_not_ready", echo.ErrServiceUnavailable
		}
	}
	pool, err := c.store.GetLogicalPool(ctx, r.Pool)
	if err != nil {
		return "poll_pool_lookup_failed", err
	}
	if pool == nil || pool.Name != r.Pool || !core.NativeIsolationMatches(pool.Labels, manager) || !core.NativeIsolationMatches(requirements, manager) {
		return "poll_pool_unavailable", core.ErrUnauthorized
	}
	if !pool.Enabled {
		return "poll_pool_disabled", core.ErrUnauthorized
	}
	supplier, err := c.store.GetPoolSupplier(ctx, r.ManagerID, r.Pool)
	if err != nil {
		return "poll_supplier_lookup_failed", err
	}
	if supplier == nil || supplier.Pool != r.Pool || supplier.ManagerID != r.ManagerID {
		return "poll_supplier_unavailable", core.ErrUnauthorized
	}
	if !supplier.Enabled {
		return "poll_supplier_disabled", core.ErrUnauthorized
	}
	if supplier.Draining {
		return "poll_supplier_draining", core.ErrUnauthorized
	}
	return "", nil
}

func (c *SessionPoolController) withRunnerPool(ctx context.Context, pool string, action func(context.Context) error) error {
	if locker, ok := c.store.(core.SessionPoolLocker); ok {
		return locker.WithPoolLock(ctx, pool, action)
	}
	return action(ctx)
}

func (c *SessionPoolController) createGrantedRunner(req *http.Request, g runnerServiceGrant[registerRunnerOp], r *core.Runner) error {
	return c.withRunnerPool(req.Context(), r.Pool, func(ctx context.Context) error {
		if !g.matches(req, r) || r.Status != core.RunnerIdle || !c.runnerSupply(ctx, r, g.managerCredential, false) {
			return core.ErrUnauthorized
		}
		return c.store.CreateRunner(ctx, r)
	})
}

func (c *SessionPoolController) retireGrantedRunner(ec echo.Context, g runnerServiceGrant[retireRunnerOp], r *core.Runner) error {
	req := ec.Request()
	if !g.matches(req, r) || ec.Param("id") != r.ManagerID || ec.Param("runnerId") != r.ID {
		return core.ErrUnauthorized
	}
	manager, err := c.store.GetManager(req.Context(), r.ManagerID)
	if err != nil || manager.ID != r.ManagerID || !manager.Enabled || manager.ConnectionTokenHash != g.managerCredential {
		return core.ErrUnauthorized
	}
	return c.store.RetireRunner(core.WithRunnerFence(req.Context(), r), r.ManagerID, r.ID)
}
