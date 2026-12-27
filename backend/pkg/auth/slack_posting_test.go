package auth

import (
	"context"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"testing"
)

func TestSlackPostingConfigurationGrant(t *testing.T) {
	owner := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"team"}}
	p := entities.NewSessionProfile("id", "profile", "alice")
	cfg := p.Config()
	cfg.SetSlackPosting(&entities.SlackPostingPolicy{SlackBotID: "bot", AllowedChannelIDs: []string{"C1"}})
	p.SetConfig(cfg)
	live := true
	check := func(context.Context) bool { return live }
	permission := entities.PermissionSlackPostingConfigure
	for _, ctx := range []context.Context{t.Context(), withAuthenticatedPrincipal(t.Context(), owner, entities.PermissionSessionCreate, entities.PermissionProfileUpdate), withScopedAuthenticatedPrincipal(t.Context(), owner, true, permission)} {
		_, ok := AuthorizePostingConfiguration(ctx, p, cfg, check)
		require.False(t, ok)
	}
	ctx := withAuthenticatedPrincipal(t.Context(), owner, permission)
	g, ok := AuthorizePostingConfiguration(ctx, p, cfg, check)
	require.True(t, ok)
	require.True(t, PostingChangeAllowed(g, p, nil, ""))
	require.False(t, PostingChangeAllowed(withAuthenticatedPrincipal(g, owner, permission), p, nil, ""))
	live = false
	require.False(t, PostingChangeAllowed(g, p, nil, ""))
	live = true
	changed := cfg
	changed.SetSlackPosting(&entities.SlackPostingPolicy{SlackBotID: "bot", AllowedChannelIDs: []string{"C2"}})
	p.SetConfig(changed)
	require.False(t, PostingChangeAllowed(g, p, nil, ""))
	require.True(t, PostingChangeAllowed(ctx, p, changed.SlackPosting(), ""))
	p.SetOwnership(entities.ScopeTeam, "alice", "other")
	_, ok = AuthorizePostingConfiguration(ctx, p, changed, check)
	require.False(t, ok)
	p.SetOwnership(entities.ScopeTeam, "alice", "team")
	g, ok = AuthorizePostingConfiguration(ctx, p, changed, check)
	require.True(t, ok)
	require.True(t, PostingChangeAllowed(g, p, nil, ""))
}
