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
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.ProfilePermissions()...)
	grant, ok := AuthorizeProfileUpdate(ctx, profile)
	if !ok || !grant.Matches(ctx, target) {
		t.Fatal("authenticated owner could not use the grant")
	}
	if (ProfileWriteGrant{}).Matches(ctx, target) {
		t.Fatal("zero grant was accepted")
	}
	if grant.Matches(withAuthenticatedPrincipal(context.Background(), identity, entities.ProfilePermissions()...), target) {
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
	creator := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "alice", UserID: "alice"}, entities.PermissionProfileUpdate)
	if _, ok := AuthorizeProfileUpdate(creator, profile); ok {
		t.Fatal("creator without team membership obtained a grant")
	}
	member := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "bob", TeamIDs: []string{"org/red"}}, entities.PermissionProfileUpdate)
	if _, ok := AuthorizeProfileUpdate(member, profile); !ok {
		t.Fatal("team member could not obtain a grant")
	}
}

func TestProfileDeleteAndRollbackGrants(t *testing.T) {
	profile := entities.NewSessionProfile("profile-1", "example", "alice")
	profile.SetVersion(3)
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice"}
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.ProfilePermissions()...)
	otherRequest := withAuthenticatedPrincipal(context.Background(), identity, entities.ProfilePermissions()...)
	target := ProfileUpdateTarget(profile)

	deleteGrant, ok := AuthorizeProfileDelete(ctx, profile)
	if !ok || !deleteGrant.Matches(ctx, target) || deleteGrant.Matches(otherRequest, target) {
		t.Fatal("delete grant must match only the issuing request")
	}
	rollback, ok := AuthorizeProfileRollback(ctx, profile, 2)
	if !ok || !rollback.Matches(ctx, target, 2) || rollback.Matches(ctx, target, 1) || rollback.Matches(otherRequest, target, 2) {
		t.Fatal("rollback grant must match only the requested revision and request")
	}
	target.Version++
	if deleteGrant.Matches(ctx, target) || rollback.Matches(ctx, target, 2) {
		t.Fatal("grant accepted a profile updated since authorization")
	}

	team := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{
		ActorID: "team-token", UserID: "team-token", TeamIDs: []string{"org/team"},
	}, entities.ProfilePermissions()...)
	if _, ok := AuthorizeProfileDelete(team, profile); ok {
		t.Fatal("team token obtained a grant for a personal profile")
	}
	if _, ok := AuthorizeProfileRollback(team, profile, 2); ok {
		t.Fatal("team token obtained a rollback grant for a personal profile")
	}
}

func TestProfileOperationPermissionsAndGrantBinding(t *testing.T) {
	profile := entities.NewSessionProfile("source", "source", "alice")
	copy := entities.NewSessionProfile("copy", "copy", "alice")
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice"}

	sessionOnly := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionSessionCreate)
	if _, ok := AuthorizeProfileUpdate(sessionOnly, profile); ok {
		t.Fatal("session creation permission authorized profile update")
	}

	updateOnly := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionProfileUpdate)
	if _, ok := AuthorizeProfileDelete(updateOnly, profile); ok {
		t.Fatal("profile update permission authorized deletion")
	}
	if _, ok := AuthorizeProfileRollback(updateOnly, profile, 1); ok {
		t.Fatal("profile update permission authorized rollback")
	}

	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.ProfilePermissions()...)
	create, ok := AuthorizeProfileCreate(ctx, profile)
	if !ok || !create.Matches(ctx, profile) || create.Matches(ctx, copy) || create.Matches(updateOnly, profile) {
		t.Fatal("create grant must bind the request and destination")
	}
	copyGrant, ok := AuthorizeProfileCopy(ctx, profile, copy)
	if !ok || !copyGrant.Matches(ctx, profile, copy) || copyGrant.Matches(ctx, copy, profile) || copyGrant.Matches(updateOnly, profile, copy) {
		t.Fatal("copy grant must bind the request and both profiles")
	}
	teamActor := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{
		ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/team"},
	}, entities.PermissionProfileTransfer)
	transfer, ok := AuthorizeProfileTransfer(teamActor, profile, entities.ScopeTeam, "alice", "org/team")
	if !ok || !transfer.Matches(teamActor, profile, entities.ScopeTeam, "alice", "org/team") ||
		transfer.Matches(teamActor, profile, entities.ScopeTeam, "alice", "org/other") ||
		transfer.Matches(ctx, profile, entities.ScopeTeam, "alice", "org/team") {
		t.Fatal("transfer grant must bind the request, source and destination")
	}
	if _, ok := AuthorizeProfileSecretDetach(sessionOnly, "alice", "secret"); ok {
		t.Fatal("session permission authorized profile secret detach")
	}
	detach, ok := AuthorizeProfileSecretDetach(ctx, "alice", "secret")
	if !ok || !detach.Matches(ctx, "alice", "secret") || detach.Matches(ctx, "alice", "other") || detach.Matches(updateOnly, "alice", "secret") {
		t.Fatal("detach grant must bind the request and the Settings Secret")
	}
}
