package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestWebhookGrantBoundaries(t *testing.T) {
	p := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/a"}}
	fresh := func() context.Context {
		return withAuthenticatedPrincipal(t.Context(), p, entities.PermissionWebhookRead, entities.PermissionWebhookTransfer)
	}
	w := entities.NewWebhook("w", "hook", "alice", entities.WebhookTypeCustom)
	w.SetRevision("a")
	ctx, cancel := context.WithCancel(fresh())
	defer cancel()
	grant, ok := IssueWebhook[WebhookRead](ctx, "w", w)
	require.True(t, ok)
	require.True(t, WebhookCommit[WebhookRead](grant.Bind(ctx), w))
	require.False(t, WebhookCommit[WebhookDelete](grant.Bind(ctx), w))
	require.False(t, grant.Matches(fresh(), w))
	_, ok = IssueWebhook[WebhookRead](ctx, "wrong", w)
	require.False(t, ok)
	_, ok = IssueWebhook[WebhookExecute](ctx, "w", w)
	require.False(t, ok)
	_, ok = IssueWebhook[WebhookRead](withScopedAuthenticatedPrincipal(t.Context(), p, true, entities.PermissionWebhookRead), "w", w)
	require.False(t, ok)
	x, ok := IssueWebhook[WebhookTransfer](ctx, "w", w)
	require.True(t, ok)
	dest, ok := BindWebhookTransfer(ctx, x, w, entities.ScopeTeam, "alice", "org/a")
	require.True(t, ok)
	require.False(t, WebhookTransferCommit(dest, w, entities.ScopeTeam, "alice", "org/b"))
	require.True(t, WebhookTransferCommit(dest, w, entities.ScopeTeam, "alice", "org/a"))
	w.SetRevision("b")
	require.False(t, grant.Matches(ctx, w))
	w.SetRevision("a")
	cancel()
	require.False(t, grant.Matches(context.WithoutCancel(ctx), w))
	_, ok = IssueWebhook[WebhookRead](ctx, "w", w)
	require.False(t, ok)
	for _, u := range []string{"", "anonymous", "bob"} {
		other := entities.NewWebhook("w", "hook", u, entities.WebhookTypeCustom)
		_, ok = IssueWebhook[WebhookRead](fresh(), "w", other)
		require.False(t, ok)
	}
	w.SetOwnership(entities.ScopeTeam, "alice", "org/b")
	_, ok = IssueWebhook[WebhookRead](fresh(), "w", w)
	require.False(t, ok)
}
