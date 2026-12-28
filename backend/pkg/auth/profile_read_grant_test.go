package auth

import (
	"context"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestProfileReadGrant(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"red"}}
	owner := entities.NewSessionProfile("p", "Personal", "alice")
	team := entities.NewSessionProfile("team", "Shared", "alice")
	team.SetScope(entities.ScopeTeam)
	team.SetTeamID("red")
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionProfileRead)
	detail, ok := AuthorizeProfileRead[ProfileDetail](ctx, "p")
	other := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionProfileRead)
	if !ok || !detail.Allows(ctx, owner) || detail.Allows(ctx, team) || detail.Allows(other, owner) {
		t.Fatal("detail grant must bind request and profile")
	}
	list, ok := AuthorizeProfileCollection[ProfileList](ctx)
	if !ok || !list.Allows(ctx, owner) || !list.Allows(ctx, team) {
		t.Fatal("missing owner or team access")
	}
	service := withScopedAuthenticatedPrincipal(context.Background(), identity, true, entities.PermissionProfileRead)
	preview, ok := AuthorizeProfileCollection[ProfilePreview](service)
	if !ok || preview.Allows(service, owner) || !preview.Allows(service, team) {
		t.Fatal("incorrect team-only scope")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if list.Allows(cancelled, owner) || detail.Allows(cancelled, owner) {
		t.Fatal("cancelled request retained read access")
	}
	removed := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "alice", UserID: "alice"}, entities.PermissionProfileRead)
	fresh, ok := AuthorizeProfileCollection[ProfileList](removed)
	if !ok || fresh.Allows(removed, team) || list.Allows(removed, team) {
		t.Fatal("removed membership retained team access")
	}
	team.SetTeamID("blue")
	if list.Allows(ctx, team) || preview.Allows(service, team) {
		t.Fatal("creator bypassed team ownership")
	}
	if _, ok := AuthorizeProfileCollection[ProfileList](withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionSessionRead)); ok {
		t.Fatal("generic permission authorized profile list")
	}
}

func TestProfileHistoryGrant(t *testing.T) {
	ctx := withAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "alice", UserID: "alice", Admin: true}, entities.PermissionProfileRead)
	grant, ok := AuthorizeProfileRead[ProfileHistory](ctx, "p")
	head := entities.NewSessionProfile("p", "Current", "alice")
	head.SetVersion(2)
	old := entities.NewSessionProfile("p", "Previous", "alice")
	old.SetCreatedAt(head.CreatedAt())
	old.SetVersion(1)
	history := []*entities.SessionProfile{head, old}
	if !ok || !AllowsProfileHistory(ctx, grant, head, history) {
		t.Fatal("valid history rejected")
	}
	if AllowsProfileHistory(ctx, grant, head, history[1:]) {
		t.Fatal("changed head accepted")
	}
	old.SetCreatedAt(head.CreatedAt().Add(1))
	if AllowsProfileHistory(ctx, grant, head, history) {
		t.Fatal("another incarnation accepted")
	}
	old.SetCreatedAt(head.CreatedAt())
	old.SetScope(entities.ScopeTeam)
	old.SetTeamID("red")
	if AllowsProfileHistory(ctx, grant, head, history) {
		t.Fatal("previous owner's history accepted")
	}
}
