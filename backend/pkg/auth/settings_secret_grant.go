package auth

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// SettingsSecretGrant is bound to an authenticated request and one exact
// operation. An empty ID is valid only for a metadata listing.
type SettingsSecretGrant struct {
	actor     AuthenticatedPrincipal
	owner, id string
	op        entities.Permission
}

func AuthorizeSettingsSecret(ctx context.Context, owner, id string, op entities.Permission) (SettingsSecretGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || owner == "" || (id == "") != (op == entities.PermissionSettingsSecretList) ||
		!slices.Contains(entities.SettingsSecretPermissions(), op) || !actor.HasPermission(op) {
		return SettingsSecretGrant{}, false
	}
	identity := actor.StorageIdentity()
	allowed := identity.Admin
	if owner != "base" {
		allowed = (!actor.snapshot.teamOnly && authzscope.Allows(authzscope.UserScope(owner), authzscope.UserScope(identity.UserID))) ||
			authzscope.AllowsTeamMembership(owner, identity.TeamIDs) || (identity.Admin && strings.Contains(owner, "/"))
	}
	if !allowed {
		return SettingsSecretGrant{}, false
	}
	return SettingsSecretGrant{actor, owner, id, op}, true
}

func (g SettingsSecretGrant) Matches(ctx context.Context, owner, id string, op entities.Permission) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == g.actor && g.owner == owner && g.id == id && g.op == op
}

// SettingsSecretMutation binds the revision observed before editing. The store
// applies only the permitted fields to its own fresh copy.
type SettingsSecretMutation struct {
	grant   SettingsSecretGrant
	version int64
	created time.Time
}

func (g SettingsSecretGrant) Observe(secret entities.SecretSetting) SettingsSecretMutation {
	if g.id != secret.ID {
		return SettingsSecretMutation{}
	}
	return SettingsSecretMutation{g, secret.Version, secret.CreatedAt}
}

func (m SettingsSecretMutation) Apply(ctx context.Context, settings *entities.Settings, next entities.SecretSetting) bool {
	g := m.grant
	if !g.Matches(ctx, settings.Name(), next.ID, g.op) {
		return false
	}
	all := settings.SecretSettings()
	for i, old := range all {
		if old.ID != next.ID {
			continue
		}
		if old.Version != m.version || !old.CreatedAt.Equal(m.created) {
			return false
		}
		switch g.op {
		case entities.PermissionSettingsSecretDelete:
			if _, ok := AuthorizeProfileSecretDetach(ctx, settings.Name(), next.ID); !ok {
				return false
			}
			settings.SetSecretSettings(slices.Delete(all, i, i+1))
			settings.SetPendingSecretDetaches(append(settings.PendingSecretDetaches(), next.ID))
			return true
		case entities.PermissionSettingsSecretUpdate:
			next.Values = old.Values
		case entities.PermissionSettingsSecretValues:
			next.Name = old.Name
		default:
			return false
		}
		if next.Version != old.Version+1 || !next.CreatedAt.Equal(old.CreatedAt) {
			return false
		}
		all[i] = next
		settings.SetSecretSettings(all)
		return true
	}
	if slices.Contains(settings.PendingSecretDetaches(), next.ID) || g.op != entities.PermissionSettingsSecretCreate || next.Version != 1 || !next.CreatedAt.Equal(m.created) {
		return false
	}
	settings.SetSecretSettings(append(all, next))
	return true
}

// AuthorizeProfileSettingsSecrets checks each reference against its actual
// owner, including inherited references resolved from a team parent.
func AuthorizeProfileSettingsSecrets(ctx context.Context, profile *entities.SessionProfile, cfg entities.SessionProfileConfig) bool {
	owner := entities.SlackPostingSettingsOwner(profile, cfg)
	refs := cfg.ResolvedSecretReferences()
	if len(refs) == 0 {
		for _, id := range cfg.SecretIDs() {
			refs = append(refs, entities.ProfileSecretReference{SettingsName: owner, SecretID: id})
		}
	}
	for _, id := range cfg.EffectiveCompatibleAPISecretIDs() {
		refs = append(refs, entities.ProfileSecretReference{SettingsName: owner, SecretID: id})
	}
	if posting := cfg.SlackPosting(); posting != nil && posting.SecretID != "" {
		refs = append(refs, entities.ProfileSecretReference{SettingsName: owner, SecretID: posting.SecretID})
	}
	for _, ref := range refs {
		if _, ok := AuthorizeSettingsSecret(ctx, ref.SettingsName, ref.SecretID, entities.PermissionSettingsSecretUse); !ok {
			return false
		}
	}
	return true
}

// SettingsSecretListGrant cannot authorize reading a value or a mutation.
type SettingsSecretListGrant struct{ binding SettingsSecretGrant }

func AuthorizeSettingsSecretList(ctx context.Context, owner string) (SettingsSecretListGrant, bool) {
	g, ok := AuthorizeSettingsSecret(ctx, owner, "", entities.PermissionSettingsSecretList)
	return SettingsSecretListGrant{g}, ok
}

func (g SettingsSecretListGrant) Matches(ctx context.Context, owner string) bool {
	return g.binding.Matches(ctx, owner, "", entities.PermissionSettingsSecretList)
}
