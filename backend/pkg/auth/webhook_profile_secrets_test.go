package auth

import (
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"testing"
)

func TestWebhookProfileSecretUse(t *testing.T) {
	ctx := withAuthenticatedPrincipal(t.Context(), authzscope.Principal{ActorID: "alice", UserID: "alice"}, entities.PermissionSessionStart)
	p := entities.NewSessionProfile("profile", "test", "alice")
	p.SetSelectorRepositories([]string{"example/repo"})
	cfg := entities.NewSessionProfileConfig()
	cfg.SetResolvedSecretReferences([]entities.ProfileSecretReference{{SettingsName: "alice", SecretID: "a"}})
	r := entities.StartRequest{Scope: entities.ScopeUser, SessionProfileID: p.ID(), Tags: map[string]string{"repository": "example/repo"}}
	x := executiontoken.ExecutionClaims{Scope: r.Scope, UserID: "alice", WebhookID: "hook", VerifiedGitHubRepository: "example/repo", WebhookSecretRefsHash: WebhookSecretRefsDigest(p, cfg)}
	require.True(t, AuthorizeWebhookProfileSecrets(ctx, x, r, p, cfg))
	require.False(t, AuthorizeProfileSettingsSecrets(ctx, p, cfg))
	_, ok := AuthorizeSettingsSecret(ctx, "alice", "a", entities.PermissionSettingsSecretUse)
	require.False(t, ok)
	unsigned := x
	unsigned.VerifiedGitHubRepository = ""
	require.False(t, AuthorizeWebhookProfileSecrets(ctx, unsigned, r, p, cfg))
	other := x
	other.UserID = "bob"
	require.False(t, AuthorizeWebhookProfileSecrets(ctx, other, r, p, cfg))
	p.SetSelectorRepositories([]string{"example/other"})
	require.False(t, AuthorizeWebhookProfileSecrets(ctx, x, r, p, cfg))
	p.SetSelectorRepositories([]string{"example/repo"})
	cfg.SetResolvedSecretReferences([]entities.ProfileSecretReference{{SettingsName: "alice", SecretID: "b"}})
	require.False(t, AuthorizeWebhookProfileSecrets(ctx, x, r, p, cfg))
	cfg.SetResolvedSecretReferences([]entities.ProfileSecretReference{{SettingsName: "bob", SecretID: "a"}})
	x.WebhookSecretRefsHash = WebhookSecretRefsDigest(p, cfg)
	require.False(t, AuthorizeWebhookProfileSecrets(ctx, x, r, p, cfg))
}

func TestTeamWebhookProfileSecrets(t *testing.T) {
	const team = "org/team"
	// The profile and webhook can have different creators in the same team.
	p := entities.NewSessionProfile("profile", "test", "bob")
	p.SetScope(entities.ScopeTeam)
	p.SetTeamID(team)
	p.SetSelectorRepositories([]string{"example/repo"})
	r := entities.StartRequest{Scope: entities.ScopeTeam, TeamID: team, SessionProfileID: p.ID(), Tags: map[string]string{"repository": "example/repo"}}
	x := executiontoken.ExecutionClaims{Scope: r.Scope, TeamID: team, UserID: "alice", WebhookID: "hook", VerifiedGitHubRepository: "example/repo"}
	ctx := withAuthenticatedPrincipal(t.Context(), authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{team, "org/other"}}, entities.PermissionSessionStart)
	cfg := entities.NewSessionProfileConfig()
	refs := []entities.ProfileSecretReference{{SettingsName: team, SecretID: "mounted"}}
	cfg.SetResolvedSecretReferences(refs)
	x.WebhookSecretRefsHash = WebhookSecretRefsDigest(p, cfg)
	require.True(t, AuthorizeWebhookProfileSecrets(ctx, x, r, p, cfg))
	require.False(t, AuthorizeProfileSettingsSecrets(ctx, p, cfg))
	for _, id := range []string{"mounted", "unmounted"} {
		_, ok := AuthorizeSettingsSecret(ctx, team, id, entities.PermissionSettingsSecretUse)
		require.False(t, ok)
	}
	outsider := withAuthenticatedPrincipal(t.Context(), authzscope.Principal{ActorID: "alice", UserID: "alice"}, entities.PermissionSessionStart)
	require.False(t, AuthorizeWebhookProfileSecrets(outsider, x, r, p, cfg))
	wrong := r
	wrong.TeamID = "org/other"
	require.False(t, AuthorizeWebhookProfileSecrets(ctx, x, wrong, p, cfg))
	p.SetTeamID("org/other")
	require.False(t, AuthorizeWebhookProfileSecrets(ctx, x, r, p, cfg))
	p.SetTeamID(team)
	for _, owner := range []string{"alice", "org/other", "base", ""} {
		cfg.SetResolvedSecretReferences(append(refs, entities.ProfileSecretReference{SettingsName: owner, SecretID: "another"}))
		x.WebhookSecretRefsHash = WebhookSecretRefsDigest(p, cfg)
		require.False(t, AuthorizeWebhookProfileSecrets(ctx, x, r, p, cfg), owner)
	}
}
