package auth

import (
	"context"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type WorkspaceRead struct{}
type WorkspaceCreate struct{}
type WorkspaceImport struct{}
type WorkspaceUpdate struct{}
type WorkspaceDelete struct{}
type WorkspaceUse struct{}

type workspaceOperation interface {
	WorkspaceRead | WorkspaceCreate | WorkspaceImport | WorkspaceUpdate | WorkspaceDelete | WorkspaceUse
}

type workspaceTarget struct {
	id, owner, team, version, uid, source, snapshot, status string
	scope                                                   entities.ResourceScope
	created                                                 time.Time
}

func workspaceIdentity(template *entities.SessionContextTemplate) workspaceTarget {
	return workspaceTarget{
		id: template.ID, owner: template.OwnerUserID, team: template.TeamID,
		version: template.ResourceVersion, uid: template.StorageUID, source: template.SourceSessionID,
		status: template.Status, snapshot: template.SnapshotID, scope: template.Scope, created: template.CreatedAt.UTC(),
	}
}

// WorkspaceGrant binds an operation to the request identity and the exact
// workspace revision. A creation grant binds the proposed workspace identity.
type WorkspaceGrant[Operation workspaceOperation] struct {
	_      Operation
	actor  AuthenticatedPrincipal
	target workspaceTarget
}

func AuthorizeWorkspace[Operation workspaceOperation](ctx context.Context, template *entities.SessionContextTemplate) (WorkspaceGrant[Operation], bool) {
	var grant WorkspaceGrant[Operation]
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || template == nil || template.ID == "" {
		return grant, false
	}
	var operation Operation
	switch any(operation).(type) {
	case WorkspaceRead:
		ok = actor.HasPermission(entities.PermissionWorkspaceRead)
	case WorkspaceCreate:
		ok = actor.HasPermission(entities.PermissionWorkspaceCreate)
	case WorkspaceImport:
		ok = actor.HasPermission(entities.PermissionWorkspaceImport)
	case WorkspaceUpdate:
		ok = actor.HasPermission(entities.PermissionWorkspaceUpdate)
	case WorkspaceDelete:
		ok = actor.HasPermission(entities.PermissionWorkspaceDelete)
	case WorkspaceUse:
		ok = actor.HasPermission(entities.PermissionWorkspaceUse) && template.Status == entities.SessionContextTemplateReady
	}
	if !ok || !canAccessWorkspace(workspacePrincipal(actor), template) {
		return grant, false
	}
	return WorkspaceGrant[Operation]{actor: actor, target: workspaceIdentity(template)}, true
}

func (grant WorkspaceGrant[Operation]) Matches(ctx context.Context, template *entities.SessionContextTemplate) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == grant.actor && template != nil && grant.target == workspaceIdentity(template)
}

func workspacePrincipal(actor AuthenticatedPrincipal) authzscope.Principal {
	identity := actor.StorageIdentity()
	if actor.snapshot.teamOnly {
		identity.UserID = ""
		identity.Admin = false
	}
	return identity
}

func canAccessWorkspace(identity authzscope.Principal, template *entities.SessionContextTemplate) bool {
	switch template.Scope {
	case "", entities.ScopeUser:
		return template.TeamID == "" && authzscope.Allows(authzscope.UserScope(template.OwnerUserID), authzscope.UserScope(identity.UserID))
	case entities.ScopeTeam:
		target := authzscope.TeamScope(template.TeamID)
		return (identity.Admin && authzscope.Allows(target, target)) ||
			authzscope.AllowsTeamMembership(template.TeamID, identity.TeamIDs)
	default:
		return false
	}
}

type WorkspaceListGrant struct {
	actor AuthenticatedPrincipal
	use   bool
}

func AuthorizeWorkspaceList(ctx context.Context, use bool) (WorkspaceListGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	permission := entities.PermissionWorkspaceList
	if use {
		permission = entities.PermissionWorkspaceUse
	}
	if !ok || ctx.Err() != nil || !actor.HasPermission(permission) {
		return WorkspaceListGrant{}, false
	}
	return WorkspaceListGrant{actor: actor, use: use}, true
}

func (grant WorkspaceListGrant) Scope(ctx context.Context) (userID string, teamIDs []string, ok bool) {
	actor, verified := AuthenticatedPrincipalFromContext(ctx)
	if !verified || ctx.Err() != nil || actor != grant.actor {
		return "", nil, false
	}
	identity := workspacePrincipal(actor)
	return identity.UserID, identity.TeamIDs, true
}

func (grant WorkspaceListGrant) Allows(ctx context.Context, template *entities.SessionContextTemplate) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == grant.actor && template != nil && canAccessWorkspace(workspacePrincipal(actor), template) &&
		(!grant.use || template.Status == entities.SessionContextTemplateReady)
}

// WorkspaceLaunchGrant also binds the destination of the restore. The
// caller independently authorizes creation of the destination session.
type WorkspaceLaunchGrant struct {
	workspace WorkspaceGrant[WorkspaceUse]
	scope     entities.ResourceScope
	team      string
	personal  bool
}

func AuthorizeWorkspaceLaunch(ctx context.Context, template *entities.SessionContextTemplate, scope entities.ResourceScope, team string) (WorkspaceLaunchGrant, bool) {
	grant, ok := AuthorizeWorkspace[WorkspaceUse](ctx, template)
	if !ok {
		return WorkspaceLaunchGrant{}, false
	}
	sourceScope := template.Scope
	if sourceScope == "" {
		sourceScope = entities.ScopeUser
	}
	if template.AllowsPersonalRestore(scope, team) {
		if grant.actor.snapshot.teamOnly {
			return WorkspaceLaunchGrant{}, false
		}
	} else if sourceScope != scope || template.TeamID != team {
		return WorkspaceLaunchGrant{}, false
	}
	return WorkspaceLaunchGrant{workspace: grant, scope: scope, team: team, personal: template.AllowPersonalUse}, true
}

func (grant WorkspaceLaunchGrant) Matches(ctx context.Context, template *entities.SessionContextTemplate, scope entities.ResourceScope, team string) bool {
	return grant.workspace.Matches(ctx, template) && grant.scope == scope && grant.team == team &&
		template.Status == entities.SessionContextTemplateReady && grant.personal == template.AllowPersonalUse
}
