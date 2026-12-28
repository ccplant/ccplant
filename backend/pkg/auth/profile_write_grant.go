package auth

import (
	"context"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// ProfileWriteTarget identifies one revision of a profile in its owner scope.
type ProfileWriteTarget struct {
	ID        string
	OwnerID   string
	Scope     authzscope.ScopeID
	Version   int
	CreatedAt time.Time
}

func ProfileUpdateTarget(profile *entities.SessionProfile) ProfileWriteTarget {
	return ProfileWriteTarget{
		ID: profile.ID(), OwnerID: profile.UserID(), Scope: authzscope.ResourceScope(string(profile.Scope()), profile.UserID(), profile.TeamID()),
		Version: profile.Version(), CreatedAt: profile.CreatedAt(),
	}
}

// ProfileWriteGrant authorizes replacing one profile revision in the request
// that authenticated the actor. Its zero value grants no access.
type ProfileWriteGrant struct {
	actor  AuthenticatedPrincipal
	target ProfileWriteTarget
}

func AuthorizeProfileUpdate(ctx context.Context, profile *entities.SessionProfile) (ProfileWriteGrant, bool) {
	return authorizeProfileMutation(ctx, profile, entities.PermissionProfileUpdate)
}

func authorizeProfileMutation(ctx context.Context, profile *entities.SessionProfile, permission entities.Permission) (ProfileWriteGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(permission) || ctx.Err() != nil || profile == nil {
		return ProfileWriteGrant{}, false
	}

	target := ProfileUpdateTarget(profile)
	identity := actor.StorageIdentity()
	var allowed bool
	switch profile.Scope() {
	case "", entities.ScopeUser:
		allowed = authzscope.Allows(target.Scope, authzscope.UserScope(identity.UserID))
	case entities.ScopeTeam:
		allowed = authzscope.AllowsTeamMembership(profile.TeamID(), identity.TeamIDs)
	}
	// The profile API has historically granted administrator access. The
	// separate storage check still applies its own narrower ownership policy.
	if identity.Admin {
		allowed = authzscope.Allows(target.Scope, target.Scope)
	}
	if !allowed || target.ID == "" {
		return ProfileWriteGrant{}, false
	}
	return ProfileWriteGrant{actor: actor, target: target}, true
}

func (g ProfileWriteGrant) Matches(ctx context.Context, target ProfileWriteTarget) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && actor == g.actor && ctx.Err() == nil &&
		g.target.Matches(target)
}

func (t ProfileWriteTarget) Matches(other ProfileWriteTarget) bool {
	return t.ID == other.ID && t.OwnerID == other.OwnerID && t.Scope == other.Scope &&
		t.Version == other.Version && t.CreatedAt.Equal(other.CreatedAt)
}

// ProfileDeleteGrant authorizes deleting the observed profile revision.
type ProfileDeleteGrant struct{ binding ProfileWriteGrant }

func AuthorizeProfileDelete(ctx context.Context, profile *entities.SessionProfile) (ProfileDeleteGrant, bool) {
	binding, ok := authorizeProfileMutation(ctx, profile, entities.PermissionProfileDelete)
	return ProfileDeleteGrant{binding: binding}, ok
}

func (g ProfileDeleteGrant) Matches(ctx context.Context, target ProfileWriteTarget) bool {
	return g.binding.Matches(ctx, target)
}

// ProfileRollbackGrant binds both the observed current revision and the revision to restore.
type ProfileRollbackGrant struct {
	binding ProfileWriteGrant
	version int
}

func AuthorizeProfileRollback(ctx context.Context, profile *entities.SessionProfile, version int) (ProfileRollbackGrant, bool) {
	binding, ok := authorizeProfileMutation(ctx, profile, entities.PermissionProfileRollback)
	return ProfileRollbackGrant{binding: binding, version: version}, ok && version > 0
}

func (g ProfileRollbackGrant) Matches(ctx context.Context, target ProfileWriteTarget, version int) bool {
	return g.version == version && g.binding.Matches(ctx, target)
}

// ProfileCreateGrant authorizes creating one profile in its destination scope.
type ProfileCreateGrant struct{ binding ProfileWriteGrant }

func AuthorizeProfileCreate(ctx context.Context, profile *entities.SessionProfile) (ProfileCreateGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(entities.PermissionProfileCreate) || ctx.Err() != nil || profile == nil ||
		!canCreateProfile(actor, profile.Scope(), profile.UserID(), profile.TeamID()) {
		return ProfileCreateGrant{}, false
	}
	return ProfileCreateGrant{binding: ProfileWriteGrant{actor: actor, target: ProfileUpdateTarget(profile)}}, true
}

func (g ProfileCreateGrant) Matches(ctx context.Context, profile *entities.SessionProfile) bool {
	return profile != nil && g.binding.Matches(ctx, ProfileUpdateTarget(profile))
}

func canCreateProfile(actor AuthenticatedPrincipal, scope entities.ResourceScope, userID, teamID string) bool {
	identity := actor.StorageIdentity()
	if !authzscope.Allows(authzscope.UserScope(userID), authzscope.UserScope(identity.UserID)) {
		return false
	}
	switch scope {
	case "", entities.ScopeUser:
		return teamID == ""
	case entities.ScopeTeam:
		target := authzscope.TeamScope(teamID)
		return (identity.Admin && authzscope.Allows(target, target)) ||
			authzscope.AllowsTeamMembership(teamID, identity.TeamIDs)
	default:
		return false
	}
}

// ProfileCopyGrant binds the source revision and the new profile identity.
type ProfileCopyGrant struct {
	source      ProfileWriteGrant
	destination ProfileWriteTarget
}

func AuthorizeProfileCopy(ctx context.Context, source, destination *entities.SessionProfile) (ProfileCopyGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(entities.PermissionProfileCopy) || ctx.Err() != nil || source == nil || destination == nil ||
		!canMoveProfileSource(actor, source, destination.Scope()) ||
		!canCreateProfile(actor, destination.Scope(), destination.UserID(), destination.TeamID()) {
		return ProfileCopyGrant{}, false
	}
	return ProfileCopyGrant{
		source:      ProfileWriteGrant{actor: actor, target: ProfileUpdateTarget(source)},
		destination: ProfileUpdateTarget(destination),
	}, true
}

func (g ProfileCopyGrant) Matches(ctx context.Context, source, destination *entities.SessionProfile) bool {
	return source != nil && destination != nil && g.source.Matches(ctx, ProfileUpdateTarget(source)) &&
		g.destination.Matches(ProfileUpdateTarget(destination))
}

// ProfileTransferGrant binds the current profile revision and both sides of an ownership transfer.
type ProfileTransferGrant struct {
	source      ProfileWriteGrant
	scope       entities.ResourceScope
	owner, team string
}

func AuthorizeProfileTransfer(ctx context.Context, source *entities.SessionProfile, scope entities.ResourceScope, owner, team string) (ProfileTransferGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(entities.PermissionProfileTransfer) || ctx.Err() != nil || source == nil ||
		!canMoveProfileSource(actor, source, scope) || !canCreateProfile(actor, scope, owner, team) {
		return ProfileTransferGrant{}, false
	}
	return ProfileTransferGrant{source: ProfileWriteGrant{actor: actor, target: ProfileUpdateTarget(source)}, scope: scope, owner: owner, team: team}, true
}

func (g ProfileTransferGrant) Matches(ctx context.Context, source *entities.SessionProfile, scope entities.ResourceScope, owner, team string) bool {
	return source != nil && g.source.Matches(ctx, ProfileUpdateTarget(source)) &&
		g.scope == scope && g.owner == owner && g.team == team
}

func canMoveProfileSource(actor AuthenticatedPrincipal, source *entities.SessionProfile, destination entities.ResourceScope) bool {
	identity := actor.StorageIdentity()
	switch source.Scope() {
	case "", entities.ScopeUser:
		return authzscope.Allows(authzscope.UserScope(source.UserID()), authzscope.UserScope(identity.UserID))
	case entities.ScopeTeam:
		target := authzscope.TeamScope(source.TeamID())
		if identity.Admin && authzscope.Allows(target, target) {
			return true
		}
		return destination == entities.ScopeTeam &&
			authzscope.AllowsTeamMembership(source.TeamID(), identity.TeamIDs)
	default:
		return false
	}
}

// ProfileSecretDetachGrant authorizes the cleanup triggered by deleting
// a specific Settings Secret, including references from other scopes.
type ProfileSecretDetachGrant struct {
	actor     AuthenticatedPrincipal
	owner, id string
}

func AuthorizeProfileSecretDetach(ctx context.Context, owner, id string) (ProfileSecretDetachGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(entities.PermissionProfileSecretDetach) || ctx.Err() != nil || id == "" || owner == "" {
		return ProfileSecretDetachGrant{}, false
	}
	identity := actor.StorageIdentity()
	allowed := identity.Admin
	if owner != "base" {
		allowed = (!actor.snapshot.teamOnly && authzscope.Allows(authzscope.UserScope(owner), authzscope.UserScope(identity.UserID))) ||
			authzscope.AllowsTeamMembership(owner, identity.TeamIDs) ||
			(identity.Admin && strings.Contains(owner, "/"))
	}
	if !allowed {
		return ProfileSecretDetachGrant{}, false
	}
	return ProfileSecretDetachGrant{actor: actor, owner: owner, id: id}, true
}

func (g ProfileSecretDetachGrant) Matches(ctx context.Context, owner, id string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == g.actor && owner == g.owner && id == g.id
}
