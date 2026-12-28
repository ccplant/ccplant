package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSlackGrantBoundToRequestAndTarget(t *testing.T) {
	actor := authzscope.Principal{ActorID: "alice", UserID: "alice", Admin: true}
	newRequest := func() context.Context {
		return withAuthenticatedPrincipal(t.Context(), actor, entities.PermissionSlackIdentityLink)
	}
	ctx, cancel := context.WithCancel(newRequest())
	defer cancel()
	before := entities.NewSettings("alice")
	grant, ok := AuthorizeSlackIdentity[SlackLink](ctx, before)
	require.True(t, ok)
	_, ok = AuthorizeSlackIdentity[SlackUnlink](ctx, before)
	require.False(t, ok)
	_, ok = AuthorizeSlackIdentity[SlackLink](ctx, entities.NewSettings("bob"))
	require.False(t, ok)
	next := entities.NewSettings("alice")
	next.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: "custom", WorkspaceID: "T1", MemberID: "U1", Assurance: "manual_custom"})
	m, ok := BindSlackLink(ctx, grant, next)
	require.True(t, ok)
	require.True(t, m.Matches(ctx, before, next))
	require.False(t, m.Matches(newRequest(), before, next))
	before.SetSettingsRevision("new")
	require.False(t, m.Matches(ctx, before, next))
	before.SetSettingsRevision("")
	i := *next.SlackIdentity()
	i.ConnectionID = "managed"
	next.SetSlackIdentity(&i)
	require.False(t, m.Matches(ctx, before, next))
	_, ok = BindSlackLink(ctx, grant, next)
	require.False(t, ok)
	cancel()
	require.False(t, grant.Matches(ctx, before))
}
