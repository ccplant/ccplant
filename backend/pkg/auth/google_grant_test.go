package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestGoogleGrantBinding(t *testing.T) {
	principal := authzscope.Principal{ActorID: "alice", UserID: "alice"}
	p := entities.PermissionGoogleIdentityUnlink
	request := func() context.Context { return withAuthenticatedPrincipal(context.Background(), principal, p) }
	ctx, cancel := context.WithCancel(request())
	defer cancel()
	target := GoogleTarget{Owner: "alice", Connection: "c", Identity: "i", Principal: "p", Version: "v"}
	for _, bad := range []context.Context{context.Background(), withScopedAuthenticatedPrincipal(context.Background(), principal, true, p), withAuthenticatedPrincipal(context.Background(), principal, entities.PermissionSessionCreate)} {
		_, ok := AuthorizeGoogle[GoogleIdentityUnlink](bad, target)
		require.False(t, ok)
	}
	grant, ok := AuthorizeGoogle[GoogleIdentityUnlink](ctx, target)
	require.True(t, ok)
	require.True(t, grant.Matches(ctx, target))
	require.False(t, grant.Matches(request(), target))
	for i := range 5 {
		changed := target
		fields := []*string{&changed.Owner, &changed.Identity, &changed.Principal, &changed.Connection, &changed.Version}
		*fields[i] = "other"
		require.False(t, grant.Matches(ctx, changed))
	}
	_, ok = AuthorizeGoogle[GoogleIdentityLink](ctx, target)
	require.False(t, ok)
	cancel()
	require.False(t, grant.Matches(ctx, target))
}
func TestGoogleAdminRequiresRoleAndPermission(t *testing.T) {
	for _, admin := range []bool{true, false} {
		for _, explicit := range []bool{true, false} {
			var perms []entities.Permission
			if explicit {
				perms = append(perms, entities.PermissionGoogleDelete)
			}
			ctx := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "fixture"}, perms...)
			actor, _ := AuthenticatedPrincipalFromContext(ctx)
			actor.snapshot.googleConnectionAdmin = admin
			_, ok := AuthorizeGoogle[GoogleDelete](ctx, GoogleTarget{Connection: "fixture"})
			require.Equal(t, admin && explicit, ok)
		}
	}
}

func TestGoogleFixtureTokenDelegation(t *testing.T) {
	p := authzscope.Principal{ActorID: "manager", Admin: true}
	ctx := withAuthenticatedPrincipal(context.Background(), p, entities.PermissionLocalUserTokenCreate, entities.PermissionGoogleIdentityList, entities.PermissionSessionCreate)
	for _, perm := range []entities.Permission{entities.PermissionGoogleIdentityList, entities.PermissionGoogleIdentityLink, entities.PermissionSessionCreate} {
		_, ok := AuthorizeLocalUser(ctx, "fixture", LocalUserTokenCreate{Permissions: []entities.Permission{perm}})
		require.Equal(t, perm == entities.PermissionGoogleIdentityList, ok)
	}
}
