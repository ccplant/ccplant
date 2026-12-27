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
	merge, ok := collect.Complete(ctx, observe, nil, nil)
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

	runtimeCtx, ok := collect.RuntimeRead(ctx, source)
	require.True(t, ok)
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

func TestSandboxDomainRuntimeBinding(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice"}
	request := func() context.Context {
		return withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionSandboxDomainReadSession)
	}
	ctx, cancel := context.WithCancel(request())
	defer cancel()
	target := SandboxDomainTarget{ID: "s", Scope: "user", Owner: "alice"}
	require.False(t, SandboxDomainRuntimeReadAuthorized(ctx, target.ID))
	grant, ok := AuthorizeSessionSandboxDomainsRead(ctx, target)
	require.True(t, ok)
	_, ok = grant.RuntimeRead(request(), target)
	require.False(t, ok)
	runtime, ok := grant.RuntimeRead(ctx, target)
	require.True(t, ok)
	require.True(t, SandboxDomainRuntimeMatches(runtime, target))
	target.RuntimeGeneration++
	require.False(t, SandboxDomainRuntimeMatches(runtime, target))
	_, ok = grant.RuntimeRead(ctx, target)
	require.False(t, ok)
	cancel()
	require.False(t, SandboxDomainRuntimeReadAuthorized(runtime, target.ID))
}

func TestSandboxDomainObservationSnapshot(t *testing.T) {
	ctx := WithSandboxDomainCollection(context.Background())
	p := entities.NewSandboxPolicy("p", "p", "", nil, nil, entities.ScopeUser, "alice", "")
	s := SandboxDomainSource{Runtime: SandboxDomainTarget{ID: "s"}, PolicyID: p.ID(), PolicyVersion: p.DomainVersion()}
	g, ok := AuthorizeSandboxDomainCollection(ctx, s, p)
	require.True(t, ok)
	mixed := withAuthenticatedPrincipal(ctx, authzscope.Principal{ActorID: "alice", UserID: "alice"}, entities.PermissionSandboxDomainReadSession)
	_, ok = AuthorizeSandboxDomainCollection(mixed, s, p)
	require.False(t, ok)
	_, ok = g.RuntimeRead(mixed, s)
	require.False(t, ok)
	allowed, denied := []string{"one"}, []string{"two"}
	m, ok := g.Complete(ctx, func(context.Context) SandboxDomainSource { return s }, allowed, denied)
	require.True(t, ok)
	allowed[0], denied[0] = "bad", "bad"
	for range 2 {
		a, d := m.Observations()
		require.Equal(t, []string{"one"}, a)
		require.Equal(t, []string{"two"}, d)
		a[0], d[0] = "bad", "bad"
	}
	require.False(t, m.Matches(mixed, SandboxPolicyDomainTarget(p)))
	s.Runtime.RuntimeGeneration++
	_, ok = g.RuntimeRead(ctx, s)
	require.False(t, ok)
}
