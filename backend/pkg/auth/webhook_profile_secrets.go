package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

// WebhookSecretRefsDigest pins inherited settings references across the two
// profile reads. It never includes secret values or grants settings API access.
func WebhookSecretRefsDigest(p *entities.SessionProfile, cfg entities.SessionProfileConfig) string {
	refs := cfg.ResolvedSecretReferences()
	if p == nil || p.ID() == "" || len(refs) == 0 {
		return ""
	}
	data, _ := json.Marshal(struct {
		ID         string
		Version    int
		References []entities.ProfileSecretReference
	}{p.ID(), p.Version(), refs})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// AuthorizeWebhookProfileSecrets is only for /start after one-time webhook
// admission. All references must belong to the same scope as the webhook.
func AuthorizeWebhookProfileSecrets(ctx context.Context, x executiontoken.ExecutionClaims, req entities.StartRequest, p *entities.SessionProfile, cfg entities.SessionProfileConfig) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || x.WebhookID == "" || x.WebhookSecretRefsHash == "" ||
		x.VerifiedGitHubRepository == "" || req.Tags["repository"] != x.VerifiedGitHubRepository ||
		req.Scope != x.Scope || req.TeamID != x.TeamID || p == nil || p.Scope() != x.Scope || p.TeamID() != x.TeamID || p.ID() != req.SessionProfileID ||
		!actor.CanAccessSessionSecret(x.UserID, string(x.Scope), x.TeamID) ||
		len(p.SelectorRepositories()) == 0 || !p.MatchesSelectorTags(req.Tags) ||
		WebhookSecretRefsDigest(p, cfg) != x.WebhookSecretRefsHash {
		return false
	}
	owner := x.UserID
	switch x.Scope {
	case entities.ScopeUser:
		if x.TeamID != "" || p.UserID() != x.UserID {
			return false
		}
	case entities.ScopeTeam:
		if x.TeamID == "" {
			return false
		}
		owner = x.TeamID
	default:
		return false
	}
	// Other settings uses are not covered by the resolved launch references.
	if len(cfg.EffectiveCompatibleAPISecretIDs()) != 0 || (cfg.SlackPosting() != nil && cfg.SlackPosting().SecretID != "") {
		return false
	}
	for _, ref := range cfg.ResolvedSecretReferences() {
		if ref.SettingsName != owner || ref.SecretID == "" {
			return false
		}
	}
	return true
}
