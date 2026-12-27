package auth

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type SlackRead struct{}
type SlackLink struct{}
type SlackUnlink struct{}
type slackOperation interface {
	SlackRead | SlackLink | SlackUnlink
}

type slackSnapshot struct {
	owner, revision       string
	identity              entities.SlackMemberIdentity
	challenge             entities.SlackIdentityChallenge
	linked, pending, home bool
}

func snapshotSlack(s *entities.Settings) slackSnapshot {
	target := slackSnapshot{owner: s.Name(), revision: s.SettingsRevision(), home: s.SlackHomeChannelEnabled()}
	if i := s.SlackIdentity(); i != nil {
		target.linked = true
		target.identity = *i
	}
	if c := s.SlackChallenge(); c != nil {
		target.pending = true
		target.challenge = *c
	}
	return target
}

type SlackIdentityGrant[Op slackOperation] struct {
	_      Op
	actor  AuthenticatedPrincipal
	target slackSnapshot
}

func AuthorizeSlackIdentity[Op slackOperation](ctx context.Context, s *entities.Settings) (SlackIdentityGrant[Op], bool) {
	var zero SlackIdentityGrant[Op]
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || actor.snapshot.teamOnly || s == nil || s.Name() == "" || s.Name() == "base" || !authzscope.Allows(authzscope.UserScope(s.Name()), authzscope.UserScope(actor.snapshot.storage.ActorID)) {
		return zero, false
	}
	var op Op
	var permission entities.Permission
	switch any(op).(type) {
	case SlackRead:
		permission = entities.PermissionSlackIdentityRead
	case SlackLink:
		permission = entities.PermissionSlackIdentityLink
	case SlackUnlink:
		permission = entities.PermissionSlackIdentityUnlink
	}
	if !actor.HasPermission(permission) {
		return zero, false
	}
	return SlackIdentityGrant[Op]{actor: actor, target: snapshotSlack(s)}, true
}
func (g SlackIdentityGrant[Op]) Matches(ctx context.Context, s *entities.Settings) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && g.actor == actor && s != nil && g.target == snapshotSlack(s)
}

// SlackIdentityMutation binds both sides of the change. Generic settings
// saves have no such capability and must preserve the current Slack fields.
type SlackIdentityMutation struct {
	actor         AuthenticatedPrincipal
	before, after slackSnapshot
	unlink        bool
}

func BindSlackLink(ctx context.Context, g SlackIdentityGrant[SlackLink], next *entities.Settings) (SlackIdentityMutation, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || actor != g.actor || next == nil || next.Name() != g.target.owner {
		return SlackIdentityMutation{}, false
	}
	after := snapshotSlack(next)
	if after.linked {
		i := after.identity
		if g.target.linked && (g.target.identity.ConnectionID != i.ConnectionID || g.target.identity.WorkspaceID != i.WorkspaceID || g.target.identity.MemberID != i.MemberID) {
			return SlackIdentityMutation{}, false
		}
		if i.ConnectionID == "managed" {
			if !g.target.linked || i != g.target.identity || i.Assurance != "dm_verified" {
				return SlackIdentityMutation{}, false
			}
		} else if i.ConnectionID == "" || i.WorkspaceID == "" || i.MemberID == "" || i.Assurance != "manual_custom" || after.home {
			return SlackIdentityMutation{}, false
		}
	} else if g.target.linked || after.home {
		return SlackIdentityMutation{}, false
	}
	return SlackIdentityMutation{actor: actor, before: g.target, after: after}, true
}
func BindSlackUnlink(ctx context.Context, g SlackIdentityGrant[SlackUnlink], s *entities.Settings) (SlackIdentityMutation, bool) {
	if !g.Matches(ctx, s) {
		return SlackIdentityMutation{}, false
	}
	return SlackIdentityMutation{actor: g.actor, before: g.target, after: slackSnapshot{owner: s.Name(), revision: s.SettingsRevision()}, unlink: true}, true
}
func (m SlackIdentityMutation) Matches(ctx context.Context, current, next *entities.Settings) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == m.actor && current != nil && m.before == snapshotSlack(current) && next != nil && m.after == snapshotSlack(next)
}
func (m SlackIdentityMutation) CanRelease(ctx context.Context, current *entities.Settings) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == m.actor && m.unlink && current != nil && m.before == snapshotSlack(current)
}
