package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestPoolSignedTeamBoundary(t *testing.T) {
	identity := authzscope.Principal{Admin: true, ActorID: "user", UserID: "user", TeamIDs: []string{"signed"}}
	for _, teamOnly := range []bool{false, true} {
		ctx := withScopedAuthenticatedPrincipal(context.Background(), identity, teamOnly, entities.PermissionSessionPoolUse)
		actor, _ := AuthenticatedPrincipalFromContext(ctx)
		actor.snapshot.sessionTeamCapability = !teamOnly
		require.False(t, actor.PoolAdmin())
		team := core.Subject{Type: core.SubjectTeam, ID: "signed"}
		use, ok := AuthorizeSessionPoolUse(ctx, team)
		require.True(t, ok)
		require.True(t, use.Matches(ctx, team))
		for _, bad := range []core.Subject{{Type: core.SubjectTeam, ID: "ambient"}, {Type: core.SubjectUser, ID: "user"}, {Type: core.SubjectAll}, {}} {
			_, ok = AuthorizeSessionPoolUse(ctx, bad)
			require.False(t, ok)
			require.False(t, use.Matches(ctx, bad))
		}
		require.False(t, actor.OwnsPoolManager(&core.Manager{ID: "system", Scope: core.ManagerScopeSystem}))
		require.True(t, actor.OwnsPoolManager(&core.Manager{ID: "team", Scope: core.ManagerScopeTeam, OwnerID: "signed"}))
		b := &core.Binding{Pool: "p", SubjectType: core.SubjectTeam, SubjectID: "signed", Enabled: true, Role: core.BindingRoleManage}
		require.True(t, actor.CanManagePool("p", []*core.Binding{b}))
		b.SubjectID = "ambient"
		require.False(t, actor.CanManagePool("p", []*core.Binding{b}))
		cancelled, cancel := context.WithCancel(ctx)
		issued, ok := AuthorizeSessionPoolUse(cancelled, team)
		require.True(t, ok)
		cancel()
		require.False(t, issued.Matches(context.WithoutCancel(cancelled), team))
		_, ok = AuthorizeSessionPoolUse(cancelled, team)
		require.False(t, ok)
		require.False(t, use.Matches(cancelled, team))
	}
}
