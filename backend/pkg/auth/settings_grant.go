package auth

import (
	"context"
	"slices"
	"strings"

	"github.com/oklog/ulid/v2"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// SettingsScope resolves the original, unsanitized name only.
func SettingsScope(name string) authzscope.ScopeID {
	if name == "base" {
		return authzscope.SystemScope()
	}
	if raw, ok := strings.CutPrefix(name, "team-"); ok {
		if _, err := ulid.ParseStrict(raw); err == nil {
			return authzscope.TeamScope(name)
		}
	}
	parts := strings.Split(name, "/")
	for _, p := range parts {
		if p == "" || strings.TrimSpace(p) != p || strings.ContainsAny(p, "\x00\r\n") {
			return authzscope.ScopeID{}
		}
	}
	switch len(parts) {
	case 1:
		return authzscope.UserScope(name)
	case 2:
		return authzscope.TeamScope(name)
	}
	return authzscope.ScopeID{}
}

type settingsKey struct{}
type SettingsGrant struct {
	actor    AuthenticatedPrincipal
	name     string
	op       entities.Permission
	revision string
	observed bool
}

func AuthorizeSettings(ctx context.Context, name string, op entities.Permission) (SettingsGrant, bool) {
	if _, service := serviceauth.FromContext(ctx); service {
		return SettingsGrant{}, false
	}
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || !slices.Contains(entities.SettingsPermissions(), op) || !actor.HasPermission(op) {
		return SettingsGrant{}, false
	}
	p := actor.StorageIdentity()
	storage, present := authzscope.FromContext(ctx)
	if !present || storage.ActorID != p.ActorID || storage.UserID != p.UserID || storage.Admin != p.Admin || !slices.Equal(storage.TeamIDs, p.TeamIDs) {
		return SettingsGrant{}, false
	}
	target := SettingsScope(name)
	allowed := !actor.snapshot.teamOnly && authzscope.Allows(target, authzscope.UserScope(p.UserID))
	if authzscope.Allows(target, authzscope.TeamScope(name)) {
		allowed = authzscope.AllowsTeamMembership(name, p.TeamIDs) || (p.Admin && strings.Contains(name, "/") && op != entities.PermissionSettingsList)
	}
	if authzscope.Allows(target, authzscope.SystemScope()) {
		allowed = p.Admin && op != entities.PermissionSettingsList
	}
	if !allowed {
		return SettingsGrant{}, false
	}
	return SettingsGrant{actor: actor, name: name, op: op}, true
}
func (g SettingsGrant) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, settingsKey{}, g)
}
func (g SettingsGrant) Observe(s *entities.Settings) SettingsGrant {
	if s == nil || s.Name() != g.name {
		return SettingsGrant{}
	}
	g.observed = true
	g.revision = s.SettingsRevision()
	return g
}
func SettingsGranted(ctx context.Context, name string, op entities.Permission, revision string) bool {
	g, ok := ctx.Value(settingsKey{}).(SettingsGrant)
	if !ok || g.op != op || g.name != name {
		return false
	}
	fresh, ok := AuthorizeSettings(ctx, name, op)
	return ok && fresh.actor == g.actor && g.observed && revision == g.revision
}
func SettingsLookupAllowed(ctx context.Context, name string) bool {
	g, ok := ctx.Value(settingsKey{}).(SettingsGrant)
	if !ok || g.name != name {
		return false
	}
	fresh, ok := AuthorizeSettings(ctx, name, g.op)
	return ok && fresh.actor == g.actor
}
