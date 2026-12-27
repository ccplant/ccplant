package auth

import (
	"context"
	"reflect"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type postingKey struct{}
type postingConfigurationGrant struct {
	actor        AuthenticatedPrincipal
	target       ProfileWriteTarget
	policy       *entities.SlackPostingPolicy
	settingsTeam string
	current      func(context.Context) bool
}

func PostingChanged(old *entities.SlackPostingPolicy, oldTeam string, next entities.SessionProfileConfig) bool {
	p := next.SlackPosting()
	return p != nil && (!reflect.DeepEqual(old, p) || p.SecretID != "" && oldTeam != next.SettingsTeamID())
}

func AuthorizePostingConfiguration(ctx context.Context, profile *entities.SessionProfile, next entities.SessionProfileConfig, current func(context.Context) bool) (context.Context, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(entities.PermissionSlackPostingConfigure) || profile == nil || next.SlackPosting() == nil || ctx.Err() != nil || current == nil || !current(ctx) {
		return ctx, false
	}
	identity := actor.StorageIdentity()
	if profile.Scope() == entities.ScopeTeam {
		if !authzscope.AllowsTeamMembership(profile.TeamID(), identity.TeamIDs) {
			return ctx, false
		}
	} else if actor.snapshot.teamOnly || profile.UserID() == "" || profile.UserID() != identity.UserID {
		return ctx, false
	}
	g := postingConfigurationGrant{actor, ProfileUpdateTarget(profile), next.SlackPosting(), next.SettingsTeamID(), current}
	return context.WithValue(ctx, postingKey{}, g), true
}

// PostingChangeAllowed is checked alongside the create/update/rollback grant
// against the actual predecessor read for the repository CAS.
func PostingChangeAllowed(ctx context.Context, profile *entities.SessionProfile, old *entities.SlackPostingPolicy, oldTeam string) bool {
	if profile == nil {
		return false
	}
	cfg := profile.Config()
	if !PostingChanged(old, oldTeam, cfg) {
		return true
	}
	g, ok := ctx.Value(postingKey{}).(postingConfigurationGrant)
	actor, authenticated := AuthenticatedPrincipalFromContext(ctx)
	return ok && authenticated && actor == g.actor && ctx.Err() == nil && g.target == ProfileUpdateTarget(profile) && g.settingsTeam == cfg.SettingsTeamID() && reflect.DeepEqual(g.policy, cfg.SlackPosting()) && g.current(ctx)
}
