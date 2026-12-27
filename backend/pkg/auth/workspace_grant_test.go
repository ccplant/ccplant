package auth

import (
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestWorkspaceLaunchGrantBindsRequestDestinationAndVersion(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/team"}}
	ctx := withAuthenticatedPrincipal(t.Context(), identity, entities.PermissionWorkspaceUse)
	template := &entities.SessionContextTemplate{
		ID: "tpl_one", OwnerUserID: "owner", Scope: entities.ScopeTeam, TeamID: "org/team",
		ResourceVersion: "12", SnapshotID: "tpl_one", Status: entities.SessionContextTemplateReady, AllowPersonalUse: true,
	}
	grant, ok := AuthorizeWorkspaceLaunch(ctx, template, entities.ScopeUser, "")
	if !ok || !grant.Matches(ctx, template, entities.ScopeUser, "") {
		t.Fatal("team member could not restore opted-in workspace")
	}
	if grant.Matches(ctx, template, entities.ScopeTeam, "org/team") {
		t.Fatal("grant accepted another destination")
	}
	if grant.Matches(withAuthenticatedPrincipal(t.Context(), identity, entities.PermissionWorkspaceUse), template, entities.ScopeUser, "") {
		t.Fatal("grant accepted another request")
	}
	if _, ok := AuthorizeWorkspace[WorkspaceUpdate](ctx, template); ok {
		t.Fatal("use permission authorized mutation")
	}
	identity.TeamIDs = nil
	if _, ok := AuthorizeWorkspaceLaunch(withAuthenticatedPrincipal(t.Context(), identity, entities.PermissionWorkspaceUse), template, entities.ScopeUser, ""); ok {
		t.Fatal("former team member could restore workspace")
	}
	template.ResourceVersion = "13"
	if grant.Matches(ctx, template, entities.ScopeUser, "") {
		t.Fatal("grant accepted a newer workspace")
	}
}

func TestWorkspaceTeamCredentialIsBoundToTeam(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/team"}, Admin: true}
	ctx := withScopedAuthenticatedPrincipal(t.Context(), identity, true, entities.PermissionWorkspaceRead, entities.PermissionWorkspaceUse)
	workspace := &entities.SessionContextTemplate{
		ID: "tpl_one", Scope: entities.ScopeUser, OwnerUserID: "alice", Status: entities.SessionContextTemplateReady,
	}
	if _, ok := AuthorizeWorkspace[WorkspaceRead](ctx, workspace); ok {
		t.Fatal("team credential read the creator's personal workspace")
	}
	workspace.Scope, workspace.TeamID = entities.ScopeTeam, "org/team"
	workspace.AllowPersonalUse = true
	if _, ok := AuthorizeWorkspaceLaunch(ctx, workspace, entities.ScopeTeam, "org/team"); !ok {
		t.Fatal("team credential could not launch into its own team")
	}
	if _, ok := AuthorizeWorkspaceLaunch(ctx, workspace, entities.ScopeUser, ""); ok {
		t.Fatal("team credential authorized a personal restore")
	}
	workspace.TeamID = "org/other"
	if _, ok := AuthorizeWorkspace[WorkspaceRead](ctx, workspace); ok {
		t.Fatal("a team credential read another team's workspace")
	}
}

func TestWorkspaceUseGrantRejectsChangedIdentity(t *testing.T) {
	ctx := withAuthenticatedPrincipal(t.Context(), authzscope.Principal{ActorID: "alice", UserID: "alice"}, entities.PermissionWorkspaceUse)
	target := entities.SessionContextTemplate{ID: "tpl_a", OwnerUserID: "alice", Status: entities.SessionContextTemplateReady, StorageUID: "a"}
	grant, ok := AuthorizeWorkspace[WorkspaceUse](ctx, &target)
	if !ok || !grant.Matches(ctx, &target) {
		t.Fatal("valid target rejected")
	}
	for _, change := range []func(*entities.SessionContextTemplate){
		func(w *entities.SessionContextTemplate) { w.Status = entities.SessionContextTemplatePreparing },
		func(w *entities.SessionContextTemplate) { w.StorageUID = "b" },
		func(w *entities.SessionContextTemplate) { w.OwnerUserID = "bob" },
		func(w *entities.SessionContextTemplate) { w.ID = "tpl_b" },
	} {
		other := target
		change(&other)
		if grant.Matches(ctx, &other) {
			t.Fatal("changed target accepted")
		}
	}
}
