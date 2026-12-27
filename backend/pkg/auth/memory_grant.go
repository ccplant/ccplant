package auth

import (
	"context"
	"slices"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// MemoryTarget includes the search term or the expected revision for writes.
type MemoryTarget struct{ Scope, TeamID, ID, Query, Revision string }

type MemoryGrant struct {
	actor  AuthenticatedPrincipal
	op     entities.Permission
	target MemoryTarget
	owner  string
}

func AuthorizeMemory(ctx context.Context, op entities.Permission, t MemoryTarget) (MemoryGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || !slices.Contains(entities.MemoryPermissions(), op) || !actor.HasPermission(op) {
		return MemoryGrant{}, false
	}
	p := actor.snapshot.storage
	switch t.Scope {
	case "user":
		if t.TeamID != "" || actor.snapshot.teamOnly || !authzscope.Allows(authzscope.UserScope(p.UserID), authzscope.UserScope(p.ActorID)) {
			return MemoryGrant{}, false
		}
	case "team":
		if !authzscope.AllowsTeamMembership(t.TeamID, p.TeamIDs) {
			return MemoryGrant{}, false
		}
	default:
		return MemoryGrant{}, false
	}
	if (op == entities.PermissionMemorySearch) != (t.ID == "") || op != entities.PermissionMemorySearch && t.Query != "" {
		return MemoryGrant{}, false
	}
	if (op == entities.PermissionMemoryUpdate || op == entities.PermissionMemoryDelete) != (t.Revision != "") {
		return MemoryGrant{}, false
	}
	return MemoryGrant{actor, op, t, p.ActorID}, true
}

func (g MemoryGrant) Matches(ctx context.Context, op entities.Permission, t MemoryTarget) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == g.actor && g.op == op && g.target == t
}

func (g MemoryGrant) Owner() string { return g.owner }

func (g MemoryGrant) AllowsRow(ctx context.Context, op entities.Permission, t MemoryTarget, row entities.Memory) bool {
	if !g.Matches(ctx, op, t) || row.ID == "" || row.OwnerID == "" || row.Scope != t.Scope || row.TeamID != t.TeamID || op != entities.PermissionMemorySearch && row.ID != t.ID {
		return false
	}
	if op == entities.PermissionMemorySave && row.OwnerID != g.owner {
		return false
	}
	return authzscope.Allows(authzscope.ResourceScope(row.Scope, row.OwnerID, row.TeamID), authzscope.ResourceScope(t.Scope, g.owner, t.TeamID))
}
