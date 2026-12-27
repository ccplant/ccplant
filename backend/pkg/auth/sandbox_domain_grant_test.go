package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSandboxDomainGrant(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/team"}, Admin: true}
	permission := entities.PermissionSandboxDomainReadPolicy
	ctx := withAuthenticatedPrincipal(context.Background(), identity, permission)
	target := SandboxDomainTarget{ID: "policy", Scope: "team", Team: "org/team"}
	grant, ok := AuthorizeSandboxPolicyDomainsRead(ctx, target)
	require.True(t, ok)
	require.True(t, grant.Matches(ctx, target))
	require.False(t, SandboxPolicyDomainsReplaceIgnoredGrant(grant).Matches(ctx, target))
	require.False(t, grant.Matches(withAuthenticatedPrincipal(context.Background(), identity, permission), target))
	_, ok = AuthorizeSandboxPolicyDomainsReplaceIgnored(ctx, target)
	require.False(t, ok)

	target.Team = "org/other"
	require.False(t, grant.Matches(ctx, target))
	_, ok = AuthorizeSandboxPolicyDomainsRead(ctx, target)
	require.False(t, ok)
	ctx = withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionSandboxDomainReadSession)
	_, ok = AuthorizeSessionSandboxDomainsRead(ctx, target)
	require.True(t, ok)
}

func TestSandboxDomainLegacyPermissions(t *testing.T) {
	for _, permission := range []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate} {
		legacy := entities.InheritLegacySandboxDomainPermissions([]entities.Permission{permission, entities.PermissionSandboxDomainReplaceIgnored}, false)
		user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
		user.MarkNamedAPIToken()
		user.SetPermissions(legacy)
		identity := authzscope.Principal{ActorID: "alice", UserID: "alice"}
		ctx := withAuthenticatedPrincipal(context.Background(), identity, user.SandboxDomainPermissions()...)
		target := SandboxDomainTarget{ID: "policy", Scope: "user", Owner: "alice"}
		_, read := AuthorizeSandboxPolicyDomainsRead(ctx, target)
		_, write := AuthorizeSandboxPolicyDomainsReplaceIgnored(ctx, target)
		require.Equal(t, permission == entities.PermissionSessionRead, read)
		require.Equal(t, permission == entities.PermissionSessionCreate, write)

		user.SetPermissions([]entities.Permission{permission})
		ctx = withAuthenticatedPrincipal(context.Background(), identity, user.SandboxDomainPermissions()...)
		_, read = AuthorizeSandboxPolicyDomainsRead(ctx, target)
		_, write = AuthorizeSandboxPolicyDomainsReplaceIgnored(ctx, target)
		require.False(t, read)
		require.False(t, write)
	}
}
