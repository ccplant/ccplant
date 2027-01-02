package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// ScheduleProfileDigest binds a manual launch to the owner's explicit profile.
// Only references covered by AuthorizeProfileSettingsSecrets may cross /start.
func ScheduleProfileDigest(p *entities.SessionProfile, cfg entities.SessionProfileConfig, owner, id string) string {
	if p == nil || owner == "" || id == "" || p.ID() != id || p.Scope() != entities.ScopeUser || p.UserID() != owner || len(cfg.APITokenRoles()) == 0 || len(cfg.AuthorizedTeamIDs()) != 0 {
		return ""
	}
	if len(cfg.EffectiveCompatibleAPISecretIDs()) != 0 || (cfg.SlackPosting() != nil && cfg.SlackPosting().SecretID != "") {
		return ""
	}
	refs := cfg.ResolvedSecretReferences()
	if len(refs) == 0 && len(cfg.SecretIDs()) > 0 {
		return ""
	}
	for _, r := range refs {
		if r.SettingsName != owner || r.SecretID == "" {
			return ""
		}
	}
	data, err := json.Marshal([]any{id, p.Version(), owner, cfg.APITokenRoles(), refs})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// AuthorizeManualScheduleProfile checks the actual caller before signing. Custom
// roles could change between reads, so only built-in roles and explicit permissions are accepted.
func AuthorizeManualScheduleProfile(ctx context.Context, p *entities.SessionProfile, cfg entities.SessionProfileConfig, owner, id string) string {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || actor.StorageIdentity().UserID != owner || !actor.HasPermission(entities.PermissionSessionStart) || !AuthorizeProfileSettingsSecrets(ctx, p, cfg) {
		return ""
	}
	for _, role := range cfg.APITokenRoles() {
		perms := entities.APITokenRolePermissions(role)
		if len(perms) == 0 && IsSessionPermission(role) {
			perms = []entities.Permission{entities.Permission(role)}
		}
		if len(perms) == 0 {
			return ""
		}
		for _, perm := range perms {
			if !actor.CanDelegateTokenPermission(perm) {
				return ""
			}
		}
	}
	return ScheduleProfileDigest(p, cfg, owner, id)
}
