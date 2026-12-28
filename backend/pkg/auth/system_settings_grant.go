package auth

import (
	"context"
	"slices"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// Zero version denotes current for reads and initial creation for updates.
type SystemSettingsTarget struct {
	Scope     authzscope.ScopeID
	Namespace string
	Version   int64
}

type SystemSettingsGrant struct {
	actor  AuthenticatedPrincipal
	op     entities.Permission
	target SystemSettingsTarget
}

func AuthorizeSystemSettings(ctx context.Context, op entities.Permission, t SystemSettingsTarget) (SystemSettingsGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.snapshot.systemSettingsAdmin || !actor.HasPermission(op) || !slices.Contains(entities.SystemSettingsPermissions(), op) ||
		!authzscope.Allows(t.Scope, authzscope.SystemScope()) || t.Namespace == "" || t.Version < 0 || op == entities.PermissionSystemSettingsList && t.Version != 0 {
		return SystemSettingsGrant{}, false
	}
	g := SystemSettingsGrant{actor, op, t}
	if !g.Matches(ctx, op, t) {
		return SystemSettingsGrant{}, false
	}
	return g, true
}

// AuthorizeAPITokenRoleCatalog limits shared role administration to
// system administrators acting outside team and session capabilities.
func AuthorizeAPITokenRoleCatalog(ctx context.Context, op entities.Permission, t SystemSettingsTarget) (SystemSettingsGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || actor.snapshot.teamOnly || actor.snapshot.tokenService || actor.snapshot.sessionTeamCapability {
		return SystemSettingsGrant{}, false
	}
	return AuthorizeSystemSettings(ctx, op, t)
}

func (g SystemSettingsGrant) Matches(ctx context.Context, op entities.Permission, t SystemSettingsTarget) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	p, present := authzscope.FromContext(ctx)
	if _, service := serviceauth.FromContext(ctx); service {
		return false
	}
	return ok && present && ctx.Err() == nil && actor == g.actor && g.target == t && g.op == op && p.ActorID == actor.snapshot.storage.ActorID && p.UserID == actor.snapshot.storage.UserID && p.Admin == actor.snapshot.storage.Admin
}
