package controllers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type runnerListOp struct{}
type runnerLogOp struct{}
type runnerAdminLogOp struct{}
type runnerDeleteOp struct{}
type runnerOperation interface {
	runnerListOp | runnerLogOp | runnerAdminLogOp | runnerDeleteOp
}
type runnerAccess[Op runnerOperation] struct {
	op        Op
	actor     auth.AuthenticatedPrincipal
	request   *http.Request
	id, query string
}

func runnerPermit[Op runnerOperation](ec echo.Context) (runnerAccess[Op], bool) {
	var g runnerAccess[Op]
	req := ec.Request()
	actor, ok := auth.AuthenticatedPrincipalFromContext(req.Context())
	if !ok || req.Context().Err() != nil {
		return g, false
	}
	method := http.MethodGet
	id := ec.Param("id")
	var permission entities.Permission
	switch any(g.op).(type) {
	case runnerListOp:
		permission = entities.PermissionRunnerList
	case runnerLogOp:
		permission = entities.PermissionRunnerLogs
	case runnerAdminLogOp:
		permission = entities.PermissionRunnerAdminLogs
	case runnerDeleteOp:
		permission = entities.PermissionRunnerDelete
		method = http.MethodDelete
	}
	if req.Method != method || !actor.HasPermission(permission) || permission != entities.PermissionRunnerLogs && !actor.RunnerAdministrator() {
		return g, false
	}
	if permission != entities.PermissionRunnerList && (id == "" || strings.TrimSpace(id) != id || strings.ContainsAny(id, "/\\") || id == "." || id == "..") {
		return g, false
	}
	g.actor, g.request, g.id, g.query = actor, req, id, req.URL.RawQuery
	return g, true
}

func (g runnerAccess[Op]) matches(ec echo.Context) bool {
	current, ok := runnerPermit[Op](ec)
	return ok && g.actor == current.actor && g.request == current.request && g.id == current.id && g.query == current.query
}

type runnerLogTarget struct {
	allocationID            string
	runner                  core.RunnerIdentity
	manager, session, lease string
	generation              int64
	status                  core.AllocationStatus
}

func (c *SessionPoolController) resolveRunnerLog(ctx context.Context, id, manager, session string, admin bool) (runnerLogTarget, error) {
	var out runnerLogTarget
	r, err := c.store.GetRunner(ctx, id)
	if errors.Is(err, core.ErrNotFound) && admin && (session == "" || session == id) {
		// Direct workloads have no pool row. Their session and runner IDs coincide.
		return runnerLogTarget{manager: manager, session: id}, nil
	}
	if err != nil || r.ID != id || r.Pool == "" || r.ManagerID == "" || r.Status == core.RunnerDraining || admin && manager != r.ManagerID {
		return out, echo.ErrNotFound
	}
	out.runner = core.IdentityOf(r)
	out.manager = r.ManagerID
	allocations, err := c.store.ListAllocations(ctx, r.Pool)
	if err != nil {
		return out, sessionRunnerStoreError(err)
	}
	for _, a := range allocations {
		if a.RunnerID != id {
			continue
		}
		if out.session != "" || a.Pool != r.Pool || a.ManagerID != "" && a.ManagerID != r.ManagerID || a.SessionID == "" {
			return out, echo.ErrConflict
		}
		out.allocationID = a.AllocationID
		out.session, out.lease, out.generation, out.status = a.SessionID, a.LeaseID, a.Generation, a.Status
	}
	if out.session == "" {
		out.session = id
	}
	if session != "" && session != out.session {
		return out, echo.ErrNotFound
	}
	return out, nil
}

func serveRunnerLog[Op interface{ runnerLogOp | runnerAdminLogOp }](c *SessionPoolController, ec echo.Context, g runnerAccess[Op], manager, session string) error {
	_, admin := any(g.op).(runnerAdminLogOp)
	check := func() (runnerLogTarget, error) {
		if !g.matches(ec) {
			return runnerLogTarget{}, echo.ErrForbidden
		}
		ctx := ec.Request().Context()
		target, err := c.resolveRunnerLog(ctx, g.id, manager, session, admin)
		if err != nil {
			return target, err
		}
		if !admin {
			bindings, err := c.store.ListBindings(ctx, target.runner.Pool)
			if err != nil {
				return target, sessionRunnerStoreError(err)
			}
			if !g.actor.CanManagePool(target.runner.Pool, bindings) {
				return target, echo.ErrNotFound
			}
		}
		return target, nil
	}
	target, err := check()
	if err != nil {
		return err
	}
	return c.proxyCheckedLogs(ec, target.manager, g.id, target.session, func() bool {
		now, err := check()
		return err == nil && target == now
	})
}

type runnerDeletionStore interface {
	RunnerConfigurationVersion(context.Context, string) (int64, bool, error)
	DeleteRunnerConfiguration(context.Context, string, int64) error
	DeleteRunnerIfCurrent(context.Context, *core.Runner) error
	DeleteRunnerAllocationIfCurrent(context.Context, *core.Allocation) error
}

func (c *SessionPoolController) runnerRemovalTargets(ec echo.Context, g runnerAccess[runnerDeleteOp], manager string) (*core.Runner, []*core.Allocation, error) {
	if !g.matches(ec) || ec.QueryParam("manager_id") != manager {
		return nil, nil, echo.ErrForbidden
	}
	ctx := ec.Request().Context()
	r, err := c.store.GetRunner(ctx, g.id)
	pool := ""
	if errors.Is(err, core.ErrNotFound) {
		r = nil
	} else if err != nil {
		return nil, nil, sessionRunnerStoreError(err)
	} else {
		if r.ID != g.id || r.ManagerID != manager {
			return nil, nil, echo.ErrNotFound
		}
		pool = r.Pool
	}
	rows, err := c.store.ListAllocations(ctx, pool)
	if err != nil {
		return nil, nil, sessionRunnerStoreError(err)
	}
	var matches []*core.Allocation
	for _, a := range rows {
		if a.RunnerID != g.id {
			continue
		}
		if r == nil && a.ManagerID != manager {
			continue
		}
		if a.ManagerID != "" && a.ManagerID != manager || r != nil && a.Pool != pool {
			return nil, nil, echo.ErrConflict
		}
		matches = append(matches, a)
	}
	return r, matches, nil
}
