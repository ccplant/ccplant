package auth

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type WebhookCreate struct{}

func (WebhookCreate) webhookPermission() entities.Permission { return entities.PermissionWebhookCreate }

type WebhookTeamCreate struct{}

func (WebhookTeamCreate) webhookPermission() entities.Permission {
	return entities.PermissionWebhookTeamCreate
}

type WebhookList struct{}

func (WebhookList) webhookPermission() entities.Permission { return entities.PermissionWebhookList }

type WebhookRead struct{}

func (WebhookRead) webhookPermission() entities.Permission { return entities.PermissionWebhookRead }

type WebhookUpdate struct{}

func (WebhookUpdate) webhookPermission() entities.Permission { return entities.PermissionWebhookUpdate }

type WebhookDelete struct{}

func (WebhookDelete) webhookPermission() entities.Permission { return entities.PermissionWebhookDelete }

type WebhookRotate struct{}

func (WebhookRotate) webhookPermission() entities.Permission { return entities.PermissionWebhookRotate }

type WebhookTest struct{}

func (WebhookTest) webhookPermission() entities.Permission { return entities.PermissionWebhookTest }

type WebhookExecute struct{}

func (WebhookExecute) webhookPermission() entities.Permission {
	return entities.PermissionWebhookExecute
}

type WebhookTransfer struct{}

func (WebhookTransfer) webhookPermission() entities.Permission {
	return entities.PermissionWebhookTransfer
}

type webhookOp interface{ webhookPermission() entities.Permission }
type WebhookGrant[Op webhookOp] struct {
	op                        Op
	actor                     AuthenticatedPrincipal
	id, owner, team, revision string
	scope                     entities.ResourceScope
	done                      <-chan struct{}
}

func WebhookActor(ctx context.Context, p entities.Permission) (AuthenticatedPrincipal, bool) {
	a, ok := AuthenticatedPrincipalFromContext(ctx)
	_, service := serviceauth.FromContext(ctx)
	return a, ok && !service && ctx.Err() == nil && a.HasPermission(p)
}

func (p AuthenticatedPrincipal) WebhookScope(scope entities.ResourceScope, user, team string) bool {
	if p.snapshot == nil {
		return false
	}
	s := p.snapshot
	if scope == entities.ScopeTeam {
		return team != "" && (s.storage.Admin && !s.teamOnly && !s.tokenService && !s.sessionTeamCapability || authzscope.AllowsTeamMembership(team, s.storage.TeamIDs))
	}
	return scope == entities.ScopeUser && team == "" && !s.teamOnly && !s.tokenService && !s.sessionTeamCapability && user != "" && user == s.storage.UserID
}

func IssueWebhook[Op webhookOp](ctx context.Context, id string, w *entities.Webhook) (WebhookGrant[Op], bool) {
	var g WebhookGrant[Op]
	a, ok := WebhookActor(ctx, g.op.webhookPermission())
	if !ok || !w.ValidOwner() || id != w.ID() || !a.WebhookScope(w.Scope(), w.UserID(), w.TeamID()) {
		return g, false
	}
	switch any(g.op).(type) {
	case WebhookCreate, WebhookTeamCreate:
		if (w.Scope() == entities.ScopeTeam) != (g.op.webhookPermission() == entities.PermissionWebhookTeamCreate) || w.UserID() != a.StorageIdentity().ActorID {
			return g, false
		}
	}
	g.actor, g.id, g.owner, g.scope, g.team, g.revision, g.done = a, id, w.UserID(), w.Scope(), w.TeamID(), w.Revision(), ctx.Done()
	return g, true
}

func (g WebhookGrant[Op]) Matches(ctx context.Context, w *entities.Webhook) bool {
	select {
	case <-g.done:
		return false
	default:
	}
	other, ok := IssueWebhook[Op](ctx, g.id, w)
	return ok && other.actor == g.actor && g.owner == other.owner && g.scope == other.scope && g.team == other.team && g.revision == other.revision
}

type webhookGrantKey struct{}

func (g WebhookGrant[Op]) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, webhookGrantKey{}, g)
}
func WebhookCommit[Op webhookOp](ctx context.Context, w *entities.Webhook) bool {
	g, ok := ctx.Value(webhookGrantKey{}).(WebhookGrant[Op])
	return ok && g.Matches(ctx, w)
}

type webhookDestinationKey struct{}
type webhookDestination struct {
	scope       entities.ResourceScope
	owner, team string
}

func BindWebhookTransfer(ctx context.Context, g WebhookGrant[WebhookTransfer], w *entities.Webhook, scope entities.ResourceScope, owner, team string) (context.Context, bool) {
	if !g.Matches(ctx, w) || g.actor.StorageIdentity().ActorID != owner || !g.actor.WebhookScope(scope, owner, team) || w.Scope() == entities.ScopeTeam && scope == entities.ScopeUser && !g.actor.StorageIdentity().Admin {
		return ctx, false
	}
	return context.WithValue(g.Bind(ctx), webhookDestinationKey{}, webhookDestination{scope, owner, team}), true
}
func WebhookTransferCommit(ctx context.Context, w *entities.Webhook, scope entities.ResourceScope, owner, team string) bool {
	dest, ok := ctx.Value(webhookDestinationKey{}).(webhookDestination)
	return ok && dest == (webhookDestination{scope, owner, team}) && WebhookCommit[WebhookTransfer](ctx, w)
}
