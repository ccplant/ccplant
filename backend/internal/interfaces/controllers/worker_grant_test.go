package controllers

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

func TestWorkerGrantBinding(t *testing.T) {
	wc := &WorkerControlController{leaseNamespace: "ns"}
	target := workerTarget{scope: entities.ScopeSystem, namespace: "ns", key: "agentapi:leader:ns:agentapi-schedule-worker", lease: workerLeaseRequest{Action: "acquire", Identity: "one", DurationMS: 1000}}
	control := serviceauth.NewWorkers("test", "").Control
	invoke := func(f func(context.Context)) {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set("Authorization", "Bearer test")
		require.NoError(t, control(func(c echo.Context) error { f(c.Request().Context()); return nil })(echo.New().NewContext(r, httptest.NewRecorder())))
	}
	_, ok := issueWorkerGrant[leaseAcquire](context.Background(), wc, target)
	require.False(t, ok)
	invoke(func(ctx context.Context) {
		g, ok := issueWorkerGrant[leaseAcquire](ctx, wc, target)
		require.True(t, ok)
		require.True(t, g.matches(ctx, wc, target))
		require.False(t, g.matches(ctx, &WorkerControlController{leaseNamespace: "ns"}, target))
		_, ok = issueWorkerGrant[leaseRenew](ctx, wc, target)
		require.False(t, ok)
		invoke(func(other context.Context) { require.False(t, g.matches(other, wc, target)) })
		for _, change := range []func(*workerTarget){
			func(t *workerTarget) { t.lease.Action = "release" }, func(t *workerTarget) { t.lease.Identity = "other" }, func(t *workerTarget) { t.lease.DurationMS++ }, func(t *workerTarget) { t.key += "x" }, func(t *workerTarget) { t.scope = "" }, func(t *workerTarget) { t.namespace = "other" },
		} {
			changed := target
			change(&changed)
			require.False(t, g.matches(ctx, wc, changed))
		}
		stock := workerTarget{namespace: "ns", scope: entities.ScopeSystem}
		sg, ok := issueWorkerGrant[stockCount](ctx, wc, stock)
		require.True(t, ok)
		stock.dind = true
		require.False(t, sg.matches(ctx, wc, stock))
		for _, scope := range []entities.ResourceScope{"", entities.ScopeUser, entities.ScopeTeam, "unknown"} {
			stock.scope = scope
			_, ok = issueWorkerGrant[stockCreate](ctx, wc, stock)
			require.False(t, ok)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		require.False(t, g.matches(cancelled, wc, target))
		_, ok = issueWorkerGrant[leaseAcquire](cancelled, wc, target)
		require.False(t, ok)
	})
}
