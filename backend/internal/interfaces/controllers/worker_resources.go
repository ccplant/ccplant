package controllers

import (
	"context"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

type stockCount struct{}
type stockCreate struct{}
type stockPurge struct{}
type leaseAcquire struct{}
type leaseRenew struct{}
type leaseRelease struct{}
type stockOperation interface {
	stockCount | stockCreate | stockPurge
}
type leaseOperation interface {
	leaseAcquire | leaseRenew | leaseRelease
}
type workerOperation interface {
	stockOperation | leaseOperation
}

type workerTarget struct {
	scope     entities.ResourceScope
	namespace string
	dind      bool
	key       string
	lease     workerLeaseRequest
}

type workerGrant[Op workerOperation] struct {
	_          Op
	principal  serviceauth.Principal
	controller *WorkerControlController
	target     workerTarget
}

func (wc *WorkerControlController) WithLeaseNamespace(ns string) *WorkerControlController {
	wc.leaseNamespace = ns
	return wc
}

var socketLease = regexp.MustCompile(`^agentapi-slackbot-socket-[a-z0-9][a-z0-9-]*$`)

func (t workerTarget) allowsLease(kind serviceauth.Kind) bool {
	if strings.Contains(t.namespace, ":") {
		return false
	}
	name, ok := strings.CutPrefix(t.key, "agentapi:leader:"+t.namespace+":")
	if !ok {
		return false
	}
	switch kind {
	case serviceauth.Worker:
		return name == schedule.ScheduleWorkerLeaseName || name == schedule.SessionTTLWorkerLeaseName || name == schedule.StockInventoryWorkerLeaseName
	case serviceauth.SlackWorker:
		return socketLease.MatchString(name)
	}
	return false
}

func issueWorkerGrant[Op workerOperation](ctx context.Context, wc *WorkerControlController, t workerTarget) (workerGrant[Op], bool) {
	var zero workerGrant[Op]
	p, ok := serviceauth.FromContext(ctx)
	if !ok || wc == nil || t.scope != entities.ScopeSystem || t.namespace == "" || t.namespace != wc.leaseNamespace {
		return zero, false
	}
	var op Op
	var allowed bool
	switch any(op).(type) {
	case stockCount, stockCreate, stockPurge:
		allowed = p.Kind() == serviceauth.Worker && t.key == "" && t.lease == (workerLeaseRequest{})
	case leaseAcquire:
		allowed = t.lease.Action == "acquire" && t.allowsLease(p.Kind())
	case leaseRenew:
		allowed = t.lease.Action == "renew" && t.allowsLease(p.Kind())
	case leaseRelease:
		allowed = t.lease.Action == "release" && t.allowsLease(p.Kind())
	}
	if !allowed {
		return zero, false
	}
	return workerGrant[Op]{principal: p, controller: wc, target: t}, true
}

func (g workerGrant[Op]) matches(ctx context.Context, wc *WorkerControlController, t workerTarget) bool {
	return g.principal.Matches(ctx) && wc != nil && wc == g.controller && t == g.target && wc.leaseNamespace == t.namespace
}

func (wc *WorkerControlController) Lease(c echo.Context) error {
	return wc.lease(c, serviceauth.Worker)
}
func (wc *WorkerControlController) SlackLease(c echo.Context) error {
	return wc.lease(c, serviceauth.SlackWorker)
}

func (wc *WorkerControlController) lease(c echo.Context, kind serviceauth.Kind) error {
	p, ok := serviceauth.FromContext(c.Request().Context())
	if !ok || p.Kind() != kind {
		return c.NoContent(http.StatusUnauthorized)
	}
	var req workerLeaseRequest
	if err := c.Bind(&req); err != nil || strings.TrimSpace(req.Identity) == "" {
		return c.NoContent(http.StatusBadRequest)
	}
	if req.Action != "release" && (req.DurationMS <= 0 || req.DurationMS > math.MaxInt64/int64(time.Millisecond)) {
		return c.NoContent(http.StatusBadRequest)
	}
	t := workerTarget{scope: entities.ScopeSystem, namespace: wc.leaseNamespace, key: c.Param("leaseName"), lease: req}
	switch req.Action {
	case "acquire":
		return runLease[leaseAcquire](c, wc, t)
	case "renew":
		return runLease[leaseRenew](c, wc, t)
	case "release":
		return runLease[leaseRelease](c, wc, t)
	default:
		return c.NoContent(http.StatusBadRequest)
	}
}

func runLease[Op leaseOperation](c echo.Context, wc *WorkerControlController, t workerTarget) error {
	g, ok := issueWorkerGrant[Op](c.Request().Context(), wc, t)
	if !ok {
		return c.NoContent(http.StatusForbidden)
	}
	return commitLease(c, wc, t, g)
}

func commitLease[Op leaseOperation](c echo.Context, wc *WorkerControlController, t workerTarget, g workerGrant[Op]) error {
	ctx := c.Request().Context()
	if !g.matches(ctx, wc, t) {
		return c.NoContent(http.StatusForbidden)
	}
	if wc.leases == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	duration := time.Duration(t.lease.DurationMS) * time.Millisecond
	var acquired bool
	var err error
	var op Op
	switch any(op).(type) {
	case leaseAcquire:
		acquired, err = wc.leases.Acquire(ctx, t.key, t.lease.Identity, duration)
	case leaseRenew:
		acquired, err = wc.leases.Renew(ctx, t.key, t.lease.Identity, duration)
	case leaseRelease:
		acquired, err = wc.leases.Release(ctx, t.key, t.lease.Identity)
	}
	if err != nil {
		return c.NoContent(http.StatusBadGateway)
	}
	return c.JSON(http.StatusOK, map[string]bool{"acquired": acquired})
}

func (wc *WorkerControlController) Stock(c echo.Context) error {
	t := workerTarget{scope: entities.ScopeSystem, namespace: wc.leaseNamespace, dind: c.QueryParam("dind") == "true"}
	switch c.Request().Method {
	case http.MethodGet:
		return runStock[stockCount](c, wc, t)
	case http.MethodPost:
		return runStock[stockCreate](c, wc, t)
	case http.MethodDelete:
		return runStock[stockPurge](c, wc, t)
	default:
		return c.NoContent(http.StatusMethodNotAllowed)
	}
}

func runStock[Op stockOperation](c echo.Context, wc *WorkerControlController, t workerTarget) error {
	g, ok := issueWorkerGrant[Op](c.Request().Context(), wc, t)
	if !ok {
		return c.NoContent(http.StatusForbidden)
	}
	return commitStock(c, wc, t, g)
}

func commitStock[Op stockOperation](c echo.Context, wc *WorkerControlController, t workerTarget, g workerGrant[Op]) error {
	ctx := c.Request().Context()
	if !g.matches(ctx, wc, t) {
		return c.NoContent(http.StatusForbidden)
	}
	stock, ok := wc.manager.(workerStockManager)
	if !ok {
		return c.NoContent(http.StatusNotImplemented)
	}
	var op Op
	switch any(op).(type) {
	case stockCount:
		count, err := stock.CountStockSessions(ctx, t.dind)
		if err != nil {
			return c.NoContent(http.StatusBadGateway)
		}
		return c.JSON(http.StatusOK, map[string]int{"count": count})
	case stockCreate:
		if err := stock.CreateStockSession(ctx, t.dind); err != nil {
			return c.NoContent(http.StatusBadGateway)
		}
		return c.NoContent(http.StatusCreated)
	case stockPurge:
		if err := stock.PurgeStaleStockSessions(ctx); err != nil {
			return c.NoContent(http.StatusBadGateway)
		}
		return c.NoContent(http.StatusNoContent)
	}
	return c.NoContent(http.StatusForbidden)
}
