package controllers

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type poolOperation interface{ permission() entities.Permission }
type poolList struct{}

func (poolList) permission() entities.Permission { return entities.PermissionSessionPoolList }

type poolAvailable struct{}

func (poolAvailable) permission() entities.Permission { return entities.PermissionSessionPoolAvailable }

type poolCapacity struct{}

func (poolCapacity) permission() entities.Permission { return entities.PermissionSessionPoolCapacity }

type poolSupplierList struct{}

func (poolSupplierList) permission() entities.Permission {
	return entities.PermissionSessionPoolSupplierList
}

type poolBindingList struct{}

func (poolBindingList) permission() entities.Permission {
	return entities.PermissionSessionPoolBindingList
}

type poolCreate struct{}

func (poolCreate) permission() entities.Permission { return entities.PermissionSessionPoolCreate }

type poolUpdate struct{}

func (poolUpdate) permission() entities.Permission { return entities.PermissionSessionPoolUpdate }

type poolDelete struct{}

func (poolDelete) permission() entities.Permission { return entities.PermissionSessionPoolDelete }

type poolSupplierCreate struct{}

func (poolSupplierCreate) permission() entities.Permission {
	return entities.PermissionSessionPoolSupplierCreate
}

type poolSupplierUpdate struct{}

func (poolSupplierUpdate) permission() entities.Permission {
	return entities.PermissionSessionPoolSupplierUpdate
}

type poolSupplierDelete struct{}

func (poolSupplierDelete) permission() entities.Permission {
	return entities.PermissionSessionPoolSupplierDelete
}

type poolBindingCreate struct{}

func (poolBindingCreate) permission() entities.Permission {
	return entities.PermissionSessionPoolBindingCreate
}

type poolBindingUpdate struct{}

func (poolBindingUpdate) permission() entities.Permission {
	return entities.PermissionSessionPoolBindingUpdate
}

type poolBindingDelete struct{}

func (poolBindingDelete) permission() entities.Permission {
	return entities.PermissionSessionPoolBindingDelete
}

// A pool capability is usable only within this request and, for mutations,
// while the per-pool policy lock still covers the original target.
type poolGrant[Op poolOperation] struct {
	_                            Op
	actor                        auth.AuthenticatedPrincipal
	controller                   *SessionPoolController
	pool, manager, binding, team string
	request                      *http.Request
	manage                       bool
}

func (g poolGrant[Op]) matches(c *SessionPoolController, ctx echo.Context, pool string) bool {
	r := ctx.Request()
	p, ok := auth.AuthenticatedPrincipalFromContext(r.Context())
	var op Op
	return ok && p.HasPermission(op.permission()) && r.Context().Err() == nil && p == g.actor && g.request == r && g.controller == c && pool == g.pool && g.manager == ctx.Param("id") && g.binding == ctx.Param("bindingId") && g.team == ctx.QueryParam("team_id")
}

func runPoolOperation[Op poolOperation](c *SessionPoolController, ctx echo.Context, pool string, apply func(echo.Context, poolGrant[Op]) error) error {
	var op Op
	r := ctx.Request()
	actor, ok := auth.AuthenticatedPrincipalFromContext(r.Context())
	if !ok || r.Context().Err() != nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	if !actor.HasPermission(op.permission()) {
		return poolDenied()
	}
	g := poolGrant[Op]{actor: actor, controller: c, pool: pool, manager: ctx.Param("id"), binding: ctx.Param("bindingId"), team: ctx.QueryParam("team_id"), request: r}
	switch any(op).(type) {
	case poolBindingDelete, poolBindingUpdate:
		if g.binding == "" {
			return poolDenied()
		}
	case poolSupplierDelete, poolSupplierUpdate, poolSupplierCreate:
		if g.manager == "" {
			return poolDenied()
		}
	case poolList, poolCapacity, poolAvailable:
		return apply(ctx, g)
	}
	if pool == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "pool name is required")
	}
	locked, ok := c.store.(core.SessionPoolLocker)
	if !ok {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "pool policy lock unavailable")
	}
	return locked.WithPoolLock(r.Context(), pool, func(lockCtx context.Context) error {
		if !g.matches(c, ctx, pool) || lockCtx.Err() != nil {
			return poolDenied()
		}
		g.request = r.WithContext(lockCtx)
		ctx.SetRequest(g.request)
		defer ctx.SetRequest(r)
		if _, create := any(op).(poolCreate); !create {
			bindings, err := c.store.ListBindings(lockCtx, pool)
			if err != nil {
				return sessionRunnerStoreError(err)
			}
			g.manage = actor.CanManagePool(pool, bindings)
			switch any(op).(type) {
			case poolBindingList, poolBindingCreate, poolBindingUpdate:
			// The handler narrows self-service to the actor's own use binding.
			default:
				if !g.manage {
					return poolDenied()
				}
			}
		}
		return apply(ctx, g)
	})
}

func poolDenied() error {
	return echo.NewHTTPError(http.StatusForbidden, "session pool operation denied")
}
