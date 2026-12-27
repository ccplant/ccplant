package auth

import (
	"context"
	"errors"
	"slices"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type SlackBotCreate struct{}

func (SlackBotCreate) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotCreate
}

type SlackBotList struct{}

func (SlackBotList) slackBotPermission() entities.Permission { return entities.PermissionSlackBotList }

type SlackBotRead struct{}

func (SlackBotRead) slackBotPermission() entities.Permission { return entities.PermissionSlackBotRead }

type SlackBotUpdate struct{}

func (SlackBotUpdate) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotUpdate
}

type SlackBotDelete struct{}

func (SlackBotDelete) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotDelete
}

type SlackBotSimulate struct{}

func (SlackBotSimulate) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotSimulate
}

type SlackBotExecute struct{}

func (SlackBotExecute) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotExecute
}

type SlackBotTransfer struct{}

func (SlackBotTransfer) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotTransfer
}

type SlackBotConnection struct{}

func (SlackBotConnection) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotConnection
}

type SlackBotIdentities struct{}

func (SlackBotIdentities) slackBotPermission() entities.Permission {
	return entities.PermissionSlackBotIdentities
}

type slackBotOp interface{ slackBotPermission() entities.Permission }
type SlackBotGrant[Op slackBotOp] struct {
	op                        Op
	actor                     AuthenticatedPrincipal
	id, owner, team, revision string
	scope                     entities.ResourceScope
	done                      <-chan struct{}
}

func SlackBotActor(ctx context.Context, p entities.Permission) (AuthenticatedPrincipal, bool) {
	a, ok := AuthenticatedPrincipalFromContext(ctx)
	_, service := serviceauth.FromContext(ctx)
	return a, ok && !service && ctx.Err() == nil && a.HasPermission(p) && !a.snapshot.sessionTeamCapability
}

func (p AuthenticatedPrincipal) SlackBotScope(scope entities.ResourceScope, user, team string) bool {
	if p.snapshot == nil {
		return false
	}
	s := p.snapshot
	if scope == entities.ScopeTeam {
		return team != "" && (s.storage.Admin && !s.teamOnly && !s.tokenService && !s.sessionTeamCapability || authzscope.AllowsTeamMembership(team, s.storage.TeamIDs))
	}
	return scope == entities.ScopeUser && team == "" && !s.teamOnly && !s.tokenService && !s.sessionTeamCapability && user != "" && user == s.storage.UserID
}

func IssueSlackBot[Op slackBotOp](ctx context.Context, id string, w *entities.SlackBot) (SlackBotGrant[Op], bool) {
	var g SlackBotGrant[Op]
	a, ok := SlackBotActor(ctx, g.op.slackBotPermission())
	if !ok || !w.ValidOwner() || id != w.ID() || !a.SlackBotScope(w.Scope(), w.UserID(), w.TeamID()) {
		return g, false
	}
	switch any(g.op).(type) {
	case SlackBotCreate:
		if w.UserID() != a.StorageIdentity().ActorID {
			return g, false
		}
	}
	g.actor, g.id, g.owner, g.scope, g.team, g.revision, g.done = a, id, w.UserID(), w.Scope(), w.TeamID(), w.Revision(), ctx.Done()
	return g, true
}

func (g SlackBotGrant[Op]) Matches(ctx context.Context, w *entities.SlackBot) bool {
	select {
	case <-g.done:
		return false
	default:
	}
	other, ok := IssueSlackBot[Op](ctx, g.id, w)
	return ok && other.done == g.done && other.actor == g.actor && g.owner == other.owner && g.scope == other.scope && g.team == other.team && g.revision == other.revision
}

type slackBotGrantKey struct{}

func (g SlackBotGrant[Op]) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, slackBotGrantKey{}, g)
}
func SlackBotCommit[Op slackBotOp](ctx context.Context, w *entities.SlackBot) bool {
	g, ok := ctx.Value(slackBotGrantKey{}).(SlackBotGrant[Op])
	return ok && g.Matches(ctx, w)
}

type slackBotDestinationKey struct{}
type slackBotDestination struct {
	scope       entities.ResourceScope
	owner, team string
}

func BindSlackBotTransfer(ctx context.Context, g SlackBotGrant[SlackBotTransfer], w *entities.SlackBot, scope entities.ResourceScope, owner, team string) (context.Context, bool) {
	if !g.Matches(ctx, w) || g.actor.StorageIdentity().ActorID != owner || !g.actor.SlackBotScope(scope, owner, team) || w.Scope() == entities.ScopeTeam && scope == entities.ScopeUser && !g.actor.StorageIdentity().Admin {
		return ctx, false
	}
	return context.WithValue(g.Bind(ctx), slackBotDestinationKey{}, slackBotDestination{scope, owner, team}), true
}
func SlackBotTransferCommit(ctx context.Context, w *entities.SlackBot, scope entities.ResourceScope, owner, team string) bool {
	dest, ok := ctx.Value(slackBotDestinationKey{}).(slackBotDestination)
	return ok && dest == (slackBotDestination{scope, owner, team}) && SlackBotCommit[SlackBotTransfer](ctx, w)
}

// SlackBotFields rechecks independent permissions against the stored snapshot.
func SlackBotFields(ctx context.Context, old, bot *entities.SlackBot) bool {
	prev := old
	if prev == nil {
		prev = entities.NewSlackBot(bot.ID(), "", bot.UserID())
	}
	if !slices.Equal(prev.AllowedUserIDs(), bot.AllowedUserIDs()) || prev.PersonalFeaturesEnabled() != bot.PersonalFeaturesEnabled() {
		if _, ok := IssueSlackBot[SlackBotIdentities](ctx, bot.ID(), bot); !ok {
			return false
		}
	}
	changedSecret := prev.BotTokenSecretName() != bot.BotTokenSecretName() || prev.BotTokenSecretKey() != bot.BotTokenSecretKey()
	if changedSecret || bot.BotToken() != "" || bot.AppToken() != "" || prev.SettingsSecretID() != bot.SettingsSecretID() || prev.SettingsBotTokenKey() != bot.SettingsBotTokenKey() || prev.SettingsAppTokenKey() != bot.SettingsAppTokenKey() || !slices.Equal(prev.AllowedChannelNames(), bot.AllowedChannelNames()) {
		if _, ok := IssueSlackBot[SlackBotConnection](ctx, bot.ID(), bot); !ok {
			return false
		}
	}

	return true
}

var ErrSlackBotDenied = errors.New("slackbot access denied")

// LoadSlackBot keeps the unverified snapshot inside the authorization boundary.
// No object escapes before the permission, caller, request and owner all match.
func LoadSlackBot[Op slackBotOp](ctx context.Context, id string, get func(context.Context, string) (*entities.SlackBot, error)) (*entities.SlackBot, SlackBotGrant[Op], error) {
	var zero SlackBotGrant[Op]
	actor, ok := SlackBotActor(ctx, zero.op.slackBotPermission())
	if !ok || id == "" {
		return nil, zero, ErrSlackBotDenied
	}
	bot, err := get(ctx, id)
	if err != nil {
		return nil, zero, err
	}
	grant, ok := IssueSlackBot[Op](ctx, id, bot)
	if !ok || actor != grant.actor || !grant.Matches(ctx, bot) {
		return nil, zero, ErrSlackBotDenied
	}
	return bot, grant, nil
}
