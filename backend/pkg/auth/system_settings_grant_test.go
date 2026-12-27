package auth

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSystemSettingsGrantBinding(t *testing.T) {
	p := authzscope.Principal{ActorID: "admin", UserID: "admin", Admin: true}
	request := func() context.Context {
		ctx := withAuthenticatedPrincipal(authzscope.WithPrincipal(t.Context(), p), p, entities.SystemSettingsPermissions()...)
		a, _ := AuthenticatedPrincipalFromContext(ctx)
		a.snapshot.systemSettingsAdmin = true
		return ctx
	}
	ctx := request()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, op := range entities.SystemSettingsPermissions() {
		target := SystemSettingsTarget{Scope: authzscope.SystemScope(), Namespace: "one"}
		g, ok := AuthorizeSystemSettings(ctx, op, target)
		require.True(t, ok)
		for _, invalid := range []context.Context{request(), cancelled, t.Context(), authzscope.WithoutPrincipal(ctx), authzscope.WithPrincipal(ctx, authzscope.Principal{ActorID: "other"})} {
			require.False(t, g.Matches(invalid, op, target))
		}
		for _, other := range entities.SystemSettingsPermissions() {
			require.Equal(t, op == other, g.Matches(ctx, other, target))
		}
		changed := target
		changed.Namespace = "two"
		require.False(t, g.Matches(ctx, op, changed))
		changed = target
		changed.Version = 1
		require.False(t, g.Matches(ctx, op, changed))
		for _, scope := range []authzscope.ScopeID{{}, authzscope.UserScope("admin"), authzscope.TeamScope("admin")} {
			changed = target
			changed.Scope = scope
			_, ok := AuthorizeSystemSettings(ctx, op, changed)
			require.False(t, ok)
			require.False(t, g.Matches(ctx, op, changed))
		}
	}
}

func TestSystemSettingsRejectsWorkerEvenWithAdminContext(t *testing.T) {
	p := authzscope.Principal{ActorID: "admin", UserID: "admin", Admin: true}
	op := entities.PermissionSystemSettingsRead
	ctx := withAuthenticatedPrincipal(authzscope.WithPrincipal(t.Context(), p), p, op)
	a, _ := AuthenticatedPrincipalFromContext(ctx)
	a.snapshot.systemSettingsAdmin = true
	target := SystemSettingsTarget{Scope: authzscope.SystemScope(), Namespace: "fixture"}
	g, ok := AuthorizeSystemSettings(ctx, op, target)
	require.True(t, ok)
	workers := serviceauth.NewWorkers("fixture-control", "fixture-slack")
	for token, authenticate := range map[string]echo.MiddlewareFunc{"fixture-control": workers.Control, "fixture-slack": workers.Slack} {
		req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		called := false
		require.NoError(t, authenticate(func(c echo.Context) error {
			called = true
			serviceCtx := c.Request().Context()
			_, ok := AuthorizeSystemSettings(serviceCtx, op, target)
			require.False(t, ok)
			require.False(t, g.Matches(serviceCtx, op, target))
			return nil
		})(c))
		require.True(t, called)
	}
}
