package auth

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestMembershipGrantScopeAndRevision(t *testing.T) {
	owner, id := uuid.NewString(), uuid.NewString()
	team := entities.NewTeamConfig("team-A", nil, nil)
	team.SetPrincipalID(team.TeamID())
	team.SetRevision("r1")
	team.SetOwnerIDs([]string{owner})
	a := authzscope.Principal{ActorID: owner, UserID: owner}
	request := func() context.Context {
		return withAuthenticatedPrincipal(t.Context(), a, entities.PermissionMembershipGrant)
	}
	ctx := request()
	s := &entities.TeamMembershipSnapshot{TeamPrincipalID: team.TeamID()}
	g, ok := AuthorizeMembership[MembershipAdd](ctx, team, s)
	require.True(t, ok)
	_, ok = AuthorizeMembership[MembershipRole](ctx, team, s)
	require.False(t, ok)
	_, ok = BindMembershipChange(ctx, g, team, s, owner, "member", 0)
	require.False(t, ok)
	change, ok := BindMembershipChange(ctx, g, team, s, id, "member", 0)
	require.True(t, ok)
	require.False(t, change.Apply(request(), team, s))
	team.SetRevision("r2")
	require.False(t, change.Apply(ctx, team, s))
	team.SetRevision("r1")
	s.TeamPrincipalID = "team-B"
	require.False(t, change.Apply(ctx, team, s))
	s.TeamPrincipalID = team.TeamID()
	require.True(t, change.Apply(ctx, team, s))
	require.False(t, change.Apply(ctx, team, s))
	require.Equal(t, "member", s.DirectRole(id))
	for _, tc := range []struct {
		ids                 []string
		service, read, sync bool
	}{
		{nil, false, false, false}, {[]string{"team-A"}, false, true, false}, {[]string{"team-B"}, false, false, false}, {[]string{"team-A"}, true, true, false},
	} {
		p := authzscope.Principal{ActorID: id, UserID: id, TeamIDs: tc.ids}
		other := withScopedAuthenticatedPrincipal(t.Context(), p, tc.service, entities.MembershipPermissions()...)
		_, read := AuthorizeMembership[MembershipRead](other, team, s)
		_, syncAllowed := AuthorizeMembership[MembershipSync](other, team, s)
		require.Equal(t, tc.read, read)
		require.Equal(t, tc.sync, syncAllowed)
		_, allowed := AuthorizeMembership[MembershipAdd](other, team, s)
		require.False(t, allowed)
	}
	legacy := withAuthenticatedPrincipal(t.Context(), a, entities.PermissionSessionRead, entities.PermissionSessionCreate)
	_, ok = AuthorizeMembership[MembershipRead](legacy, team, s)
	require.False(t, ok)
	_, ok = AuthorizeMembership[MembershipSync](legacy, team, s)
	require.False(t, ok)
}
