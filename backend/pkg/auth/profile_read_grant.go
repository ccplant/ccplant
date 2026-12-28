package auth

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// Profile reads share one token permission. The operation type keeps a list
// grant from authorizing a detail response or a history disclosure.
type ProfileList struct{}
type ProfilePreview struct{}
type ProfileDetail struct{}
type ProfileHistory struct{}

type profileReadOperation interface {
	ProfileList | ProfilePreview | ProfileDetail | ProfileHistory
}

type ProfileReadGrant[Operation profileReadOperation] struct {
	_     Operation
	actor AuthenticatedPrincipal
	id    string
}

func profileReader(ctx context.Context) (AuthenticatedPrincipal, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return actor, ok && ctx.Err() == nil && actor.HasPermission(entities.PermissionProfileRead)
}

func AuthorizeProfileCollection[Operation ProfileList | ProfilePreview](ctx context.Context) (ProfileReadGrant[Operation], bool) {
	actor, ok := profileReader(ctx)
	if !ok {
		return ProfileReadGrant[Operation]{}, false
	}
	return ProfileReadGrant[Operation]{actor: actor}, true
}

func AuthorizeProfileRead[Operation ProfileDetail | ProfileHistory](ctx context.Context, id string) (ProfileReadGrant[Operation], bool) {
	actor, ok := profileReader(ctx)
	if !ok || id == "" {
		return ProfileReadGrant[Operation]{}, false
	}
	return ProfileReadGrant[Operation]{actor: actor, id: id}, true
}

// Allows checks the actual row, including rows returned by a broad or empty
// team filter. An empty team set must not act as a wildcard.
func (g ProfileReadGrant[Operation]) Allows(ctx context.Context, p *entities.SessionProfile) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || actor != g.actor || ctx.Err() != nil || p == nil || p.ID() == "" || (g.id != "" && g.id != p.ID()) {
		return false
	}
	identity := actor.snapshot.storage
	switch p.Scope() {
	case "", entities.ScopeUser:
		return !actor.snapshot.teamOnly && p.UserID() != "" && (identity.Admin || identity.UserID == p.UserID())
	case entities.ScopeTeam:
		return p.TeamID() != "" && ((identity.Admin && !actor.snapshot.teamOnly) || authzscope.AllowsTeamMembership(p.TeamID(), identity.TeamIDs))
	default:
		return false
	}
}

// AllowsProfileHistory binds the second repository read to the head observed before
// loading history. ListVersions returns the current revision first.
func AllowsProfileHistory(ctx context.Context, grant ProfileReadGrant[ProfileHistory], head *entities.SessionProfile, versions []*entities.SessionProfile) bool {
	if !grant.Allows(ctx, head) || len(versions) == 0 {
		return false
	}
	target := ProfileUpdateTarget(head)
	for i, version := range versions {
		if !grant.Allows(ctx, version) {
			return false
		}
		expected := target
		expected.Version -= i
		if expected.Version < 1 || !expected.Matches(ProfileUpdateTarget(version)) {
			return false
		}
	}
	return true
}
