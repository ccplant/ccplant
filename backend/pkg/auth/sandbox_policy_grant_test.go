package auth

import (
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSandboxPolicyGrant(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", TeamIDs: []string{"org/team"}}
	ctx := withAuthenticatedPrincipal(t.Context(), identity, entities.PermissionSandboxPolicyAssign)
	p := entities.NewSandboxPolicy("p", "policy", "", nil, nil, entities.ScopeTeam, "bob", "org/team")
	grant, ok := AuthorizeSandboxPolicy[PolicyAssign](ctx, p)
	if !ok || !grant.Matches(ctx, p) {
		t.Fatal("member denied")
	}
	if _, ok := AuthorizeSandboxPolicy[PolicyRead](ctx, p); ok {
		t.Fatal("assignment authorized read")
	}
	if grant.Matches(withAuthenticatedPrincipal(t.Context(), identity, entities.PermissionSandboxPolicyAssign), p) {
		t.Fatal("different request accepted")
	}
	if p.MatchesDestination(entities.ScopeTeam, "alice", "other") || p.MatchesDestination(entities.ScopeUser, "alice", "") {
		t.Fatal("different destination accepted")
	}
	identity.TeamIDs = nil
	if _, ok := AuthorizeSandboxPolicy[PolicyAssign](withAuthenticatedPrincipal(t.Context(), identity, entities.PermissionSandboxPolicyAssign), p); ok {
		t.Fatal("former member accepted")
	}
	p.SetUpdatedAt(time.Now().Add(time.Hour))
	if grant.Matches(ctx, p) {
		t.Fatal("stale grant accepted")
	}
}
