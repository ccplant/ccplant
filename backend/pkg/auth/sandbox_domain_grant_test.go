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

func TestSandboxDomainCollectionGrantFencesRuntimeAndPolicy(t *testing.T) {
	ctx := WithSandboxDomainCollection(context.Background())
	policy := entities.NewSandboxPolicy("policy", "policy", "", nil, nil, entities.ScopeUser, "alice", "")
	source := SandboxDomainSource{
		Runtime:  SandboxDomainTarget{ID: "session", Runtime: "manager/remote", RuntimeGeneration: 1},
		PolicyID: policy.ID(), PolicyVersion: policy.DomainVersion(),
	}
	collect, allowed := AuthorizeSandboxDomainCollection(ctx, source, policy)
	require.True(t, allowed)
	current := source
	observe := func(context.Context) SandboxDomainSource { return current }
	merge, ok := collect.Complete(ctx, observe)
	require.True(t, ok)
	require.True(t, merge.Matches(ctx, SandboxPolicyDomainTarget(policy)))
	require.False(t, merge.Matches(WithSandboxDomainCollection(context.Background()), SandboxPolicyDomainTarget(policy)))
	current.Runtime.RuntimeGeneration++
	require.False(t, merge.Matches(ctx, SandboxPolicyDomainTarget(policy)))
	current = source
	policy.SetOwnership(entities.ScopeTeam, "alice", "org/team")
	require.False(t, merge.Matches(ctx, SandboxPolicyDomainTarget(policy)))
	_, allowed = AuthorizeSandboxDomainCollection(ctx, source, policy)
	require.False(t, allowed)

	runtimeCtx := WithSandboxDomainRuntimeRead(ctx, "session")
	require.True(t, SandboxDomainRuntimeReadAuthorized(runtimeCtx, "session"))
	require.False(t, SandboxDomainRuntimeReadAuthorized(runtimeCtx, "other-session"))
	require.False(t, SandboxDomainRuntimeReadAuthorized(ctx, "session"))
}

func TestSandboxDomainTransferRequiresAdministratorForPersonalDestination(t *testing.T) {
	policy := entities.NewSandboxPolicy("team-policy", "test", "", nil, nil, entities.ScopeTeam, "alice", "org/team")
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/team"}}
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionSandboxPolicyTransfer)
	_, allowed := AuthorizeSandboxPolicyDomainsRebind(ctx, policy, entities.ScopeUser, "alice", "")
	require.False(t, allowed)
	identity.Admin = true
	ctx = withAuthenticatedPrincipal(context.Background(), identity)
	_, allowed = AuthorizeSandboxPolicyDomainsRebind(ctx, policy, entities.ScopeUser, "alice", "")
	require.False(t, allowed)
	ctx = withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionSandboxPolicyTransfer)
	grant, allowed := AuthorizeSandboxPolicyDomainsRebind(ctx, policy, entities.ScopeUser, "alice", "")
	require.True(t, allowed)
	require.True(t, grant.Matches(ctx, policy, entities.ScopeUser, "alice", ""))
	require.False(t, grant.Matches(ctx, policy, entities.ScopeUser, "bob", ""))
}
