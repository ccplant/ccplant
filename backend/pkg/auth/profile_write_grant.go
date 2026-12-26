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
	Scope     authzscope.ScopeID
	Version   int
	CreatedAt time.Time
}

func ProfileUpdateTarget(profile *entities.SessionProfile) ProfileWriteTarget {
	return ProfileWriteTarget{
		ID: profile.ID(), Scope: authzscope.ResourceScope(string(profile.Scope()), profile.UserID(), profile.TeamID()),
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
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || profile == nil {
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
	return t.ID == other.ID && t.Scope == other.Scope &&
		t.Version == other.Version && t.CreatedAt.Equal(other.CreatedAt)
}

// ProfileDeleteGrant authorizes deleting the observed profile revision.
type ProfileDeleteGrant struct{ binding ProfileWriteGrant }

func AuthorizeProfileDelete(ctx context.Context, profile *entities.SessionProfile) (ProfileDeleteGrant, bool) {
	binding, ok := AuthorizeProfileUpdate(ctx, profile)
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
	binding, ok := AuthorizeProfileUpdate(ctx, profile)
	return ProfileRollbackGrant{binding: binding, version: version}, ok && version > 0
}

func (g ProfileRollbackGrant) Matches(ctx context.Context, target ProfileWriteTarget, version int) bool {
	return g.version == version && g.binding.Matches(ctx, target)
}

// AuthorizeProfileCreate checks the destination and creator against the authenticated request.
func AuthorizeProfileCreate(ctx context.Context, profile *entities.SessionProfile) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || profile == nil {
		return false
	}
	identity := actor.StorageIdentity()
	if !authzscope.Allows(authzscope.UserScope(profile.UserID()), authzscope.UserScope(identity.UserID)) {
		return false
	}
	switch profile.Scope() {
	case "", entities.ScopeUser:
		return profile.TeamID() == ""
	case entities.ScopeTeam:
		target := authzscope.TeamScope(profile.TeamID())
		return (identity.Admin && authzscope.Allows(target, target)) ||
			authzscope.AllowsTeamMembership(profile.TeamID(), identity.TeamIDs)
	default:
		return false
	}
}

// AuthorizeProfileCopy checks source ownership independently of destination creation.
func AuthorizeProfileCopy(ctx context.Context, source *entities.SessionProfile, destination entities.ResourceScope) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || source == nil {
		return false
	}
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

// AuthorizeProfileSecretDetach authorizes cleanup through the owning Settings
// scope, including profiles that reference its secret from another scope.
func AuthorizeProfileSecretDetach(ctx context.Context, owner, id string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || id == "" || owner == "" {
		return false
	}
	identity := actor.StorageIdentity()
	if owner == "base" {
		return identity.Admin
	}
	return authzscope.Allows(authzscope.UserScope(owner), authzscope.UserScope(identity.UserID)) ||
		authzscope.AllowsTeamMembership(owner, identity.TeamIDs) ||
		(identity.Admin && strings.Contains(owner, "/"))
}
