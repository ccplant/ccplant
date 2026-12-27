package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestTeamGrantBoundary(t *testing.T) {
	p := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"A"}}
	request := func() context.Context {
		return withAuthenticatedPrincipal(context.Background(), p, entities.TeamPermissions()...)
	}
	ctx := request()
	team := entities.NewTeamConfig("A", nil, nil)
	team.SetPrincipalID("P")
	team.SetOwnerIDs([]string{"alice"})
	team.SetRevision("1")
	op := entities.PermissionTeamRename
	for _, denied := range []context.Context{context.Background(), authzscope.WithPrincipal(context.Background(), p), withAuthenticatedPrincipal(context.Background(), p, entities.PermissionSessionCreate)} {
		_, ok := IssueTeamGrant(denied, op, "A")
		require.False(t, ok)
	}
	g, ok := IssueTeamGrant(ctx, op, "A")
	require.True(t, ok)
	m, ok := g.Mutation(ctx, op, team)
	require.True(t, ok)
	require.True(t, m.Allows(ctx, op, team))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, ok = IssueTeamGrant(canceled, op, "A")
	require.False(t, ok)
	require.False(t, m.Allows(canceled, op, team))
	require.False(t, m.Allows(request(), op, team))
	require.False(t, m.Allows(ctx, entities.PermissionTeamDelete, team))
	require.False(t, g.Valid(ctx, op, "B"))
	for _, change := range []func(*entities.TeamConfig){
		func(tc *entities.TeamConfig) { tc.SetOwnerIDs([]string{"alice", "bob"}) },
		func(tc *entities.TeamConfig) { tc.SetPrincipalID("Q") },
		func(tc *entities.TeamConfig) { tc.SetRevision("2") },
	} {
		copyTeam := *team
		change(&copyTeam)
		require.False(t, m.Allows(ctx, op, &copyTeam))
	}
	p.Admin = true
	limited := withScopedAuthenticatedPrincipal(context.Background(), p, true, entities.TeamPermissions()...)
	_, ok = IssueTeamGrant(limited, entities.PermissionTeamCreate, "")
	require.False(t, ok)
	list, ok := IssueTeamGrant(limited, entities.PermissionTeamList, "")
	require.True(t, ok)
	require.True(t, list.Allows(limited, entities.PermissionTeamList, team))
	other := entities.NewTeamConfig("B", nil, nil)
	other.SetOwnerIDs([]string{"alice"})
	other.SetExternalTeams([]entities.ExternalTeamBinding{{Organization: "example", TeamSlug: "platform"}})
	require.False(t, list.Allows(limited, entities.PermissionTeamList, other))
	rename, _ := IssueTeamGrant(limited, op, "A")
	require.False(t, rename.Allows(limited, op, team))
	team.SetOwnerIDs(nil)
	require.True(t, rename.Allows(limited, op, team))
	p.Admin = false
	p.TeamIDs = nil
	revoked := request()
	rename, _ = IssueTeamGrant(revoked, op, "A")
	require.False(t, rename.Allows(revoked, op, team))
}

func TestTeamOwnerlessServiceScope(t *testing.T) {
	team := entities.NewTeamConfig("example/a", nil, nil)
	team.SetPrincipalID("P")
	team.SetExternalTeams([]entities.ExternalTeamBinding{{Organization: "example", TeamSlug: "other"}})
	for _, id := range []string{"example/a", "P", "example/other", "example/A", "", "Q"} {
		p := authzscope.Principal{ActorID: "service", TeamIDs: []string{id}}
		for _, op := range []entities.Permission{entities.PermissionTeamRename, entities.PermissionTeamDelete, entities.PermissionTeamBind} {
			ctx := withScopedAuthenticatedPrincipal(context.Background(), p, true, op)
			grant, ok := IssueTeamGrant(ctx, op, team.TeamID())
			require.True(t, ok)
			previous := (&AuthorizationContext{TeamScope: TeamScopeAuth{Teams: p.TeamIDs}}).CanAccessTeam(team.TeamID()) || authzscope.AllowsTeamMembership(team.PrincipalID(), p.TeamIDs)
			require.Equal(t, previous, grant.Allows(ctx, op, team), id)
			require.False(t, grant.CanBind(ctx, team.TeamID(), team.ExternalTeams()[0]))
		}
	}
}
