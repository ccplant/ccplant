package auth

import (
	"context"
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
		g.target.ID == target.ID && g.target.Scope == target.Scope &&
		g.target.Version == target.Version && g.target.CreatedAt.Equal(target.CreatedAt)
}
