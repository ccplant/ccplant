package auth

import (
	"context"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestProfileWriteGrant(t *testing.T) {
	profile := entities.NewSessionProfile("profile-1", "example", "alice")
	target := ProfileUpdateTarget(profile)
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice"}
	legacy := authzscope.WithPrincipal(context.Background(), identity)
	if _, ok := AuthorizeProfileUpdate(legacy, profile); ok {
		t.Fatal("a storage principal issued a profile write grant")
	}
	ctx := withAuthenticatedPrincipal(context.Background(), identity)
	grant, ok := AuthorizeProfileUpdate(ctx, profile)
	if !ok || !grant.Matches(ctx, target) {
		t.Fatal("authenticated owner could not use the grant")
	}
	if (ProfileWriteGrant{}).Matches(ctx, target) {
		t.Fatal("zero grant was accepted")
	}
	if grant.Matches(withAuthenticatedPrincipal(context.Background(), identity), target) {
		t.Fatal("grant was accepted in another authenticated request")
	}

	for _, tc := range []struct {
		name   string
		change func(*ProfileWriteTarget)
	}{
		{"different ID", func(p *ProfileWriteTarget) { p.ID = "profile-2" }},
		{"ownership changed", func(p *ProfileWriteTarget) { p.Scope = authzscope.TeamScope("alice") }},
		{"revision changed", func(p *ProfileWriteTarget) { p.Version++ }},
		{"record recreated", func(p *ProfileWriteTarget) { p.CreatedAt = p.CreatedAt.Add(1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := target
			tc.change(&other)
			if grant.Matches(ctx, other) {
				t.Fatal("grant accepted a different target")
			}
		})
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if grant.Matches(canceled, target) {
		t.Fatal("a canceled request could use its grant")
	}
}

func TestProfileWriteGrantRequiresTeamMembership(t *testing.T) {
	profile := entities.NewSessionProfile("profile-1", "example", "alice")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("org/red")
	creator := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "alice", UserID: "alice"})
	if _, ok := AuthorizeProfileUpdate(creator, profile); ok {
		t.Fatal("creator without team membership obtained a grant")
	}
	member := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "bob", TeamIDs: []string{"org/red"}})
	if _, ok := AuthorizeProfileUpdate(member, profile); !ok {
		t.Fatal("team member could not obtain a grant")
	}
}
