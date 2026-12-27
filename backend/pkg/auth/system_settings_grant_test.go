package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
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
