package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSettingsGrant(t *testing.T) {
	team, err := entities.NewTeamPrincipalID()
	require.NoError(t, err)
	p := authzscope.Principal{UserID: "alice", ActorID: "alice", TeamIDs: []string{team, "org/dev"}}
	for _, op := range entities.SettingsPermissions() {
		ctx := withScopedAuthenticatedPrincipal(authzscope.WithPrincipal(t.Context(), p), p, false, op)
		for _, owner := range []string{"alice", team, "org/dev"} {
			g, ok := AuthorizeSettings(ctx, owner, op)
			require.True(t, ok)
			s := entities.NewSettings(owner)
			s.SetSettingsRevision("one")
			g = g.Observe(s)
			require.True(t, SettingsGranted(g.Bind(ctx), owner, op, "one"))
			require.False(t, SettingsGranted(authzscope.WithoutPrincipal(g.Bind(ctx)), owner, op, "one"))
			require.False(t, SettingsGranted(g.Bind(ctx), owner, op, "two"))
			require.False(t, SettingsGranted(g.Bind(ctx), "other", op, "one"))
			require.False(t, SettingsGranted(g.Bind(withScopedAuthenticatedPrincipal(authzscope.WithPrincipal(t.Context(), p), p, false, op)), owner, op, "one"))
			for _, other := range entities.SettingsPermissions() {
				require.Equal(t, op == other, SettingsGranted(g.Bind(ctx), owner, other, "one"))
			}
			cancelled, cancel := context.WithCancel(g.Bind(ctx))
			cancel()
			require.False(t, SettingsLookupAllowed(cancelled, owner))
		}
		for _, owner := range []string{"", "base", "bob", "org/dev/test", "/dev", "org/", "org/other"} {
			_, ok := AuthorizeSettings(ctx, owner, op)
			require.False(t, ok)
		}
		_, ok := AuthorizeSettings(withScopedAuthenticatedPrincipal(authzscope.WithPrincipal(t.Context(), p), p, true, op), "alice", op)
		require.False(t, ok)
		admin := p
		admin.Admin = true
		for _, owner := range []string{"base", "org/other", "bob"} {
			_, ok = AuthorizeSettings(withScopedAuthenticatedPrincipal(authzscope.WithPrincipal(t.Context(), admin), admin, false, op), owner, op)
			require.Equal(t, owner != "bob" && op != entities.PermissionSettingsList, ok)
			_, ok = AuthorizeSettings(withScopedAuthenticatedPrincipal(authzscope.WithPrincipal(t.Context(), admin), admin, false, entities.PermissionSessionCreate, entities.PermissionSessionRead), owner, op)
			require.False(t, ok)
		}
	}
}
