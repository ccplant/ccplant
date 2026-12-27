package auth

import (
	"context"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"testing"
)

func TestNotificationGrant(t *testing.T) {
	actor := authzscope.Principal{ActorID: "alice", UserID: "alice", Admin: true}
	ctx := withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionNotificationUnsubscribe)
	g, ok := AuthorizeNotification[NotificationUnsubscribe](ctx, "alice", "a")
	require.True(t, ok)
	require.True(t, g.Matches(ctx, "alice", "a"))
	require.False(t, g.Matches(ctx, "alice", "b"))
	require.False(t, g.Matches(ctx, "bob", "a"))
	require.False(t, g.Matches(withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionNotificationUnsubscribe), "alice", "a"))
	_, ok = AuthorizeNotification[NotificationSubscribe](ctx, "alice", "a")
	require.False(t, ok)
	ctx = withAuthenticatedPrincipal(context.Background(), actor, entities.NotificationPermissions()...)
	_, ok = AuthorizeNotification[NotificationSend](ctx, "bob", "")
	require.True(t, ok)
	send, ok := AuthorizeNotification[NotificationSend](ctx, "bob", "session")
	require.True(t, ok)
	require.False(t, send.Matches(ctx, "bob", "other"))
	_, ok = AuthorizeNotification[NotificationSend](withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionNotificationHistory), "bob", "session")
	require.False(t, ok)
	_, ok = AuthorizeNotification[NotificationConfigure](ctx, "bob", "")
	require.False(t, ok)
	_, ok = AuthorizeNotification[NotificationHistory](ctx, "bob", "")
	require.False(t, ok)
	_, ok = AuthorizeNotification[NotificationMarkRead](ctx, "bob", "id")
	require.False(t, ok)
	actor.Admin = false
	for _, team := range []bool{true, false} {
		ctx = withScopedAuthenticatedPrincipal(context.Background(), actor, team, entities.NotificationPermissions()...)
		_, ok = AuthorizeNotification[NotificationSend](ctx, "bob", "session")
		require.False(t, ok)
		_, ok = AuthorizeNotification[NotificationSend](ctx, "bob", "")
		require.False(t, ok)
		_, ok = AuthorizeNotification[NotificationHistory](ctx, "alice", "")
		require.Equal(t, !team, ok)
	}
}

func TestNotificationRouteGrant(t *testing.T) {
	actor := authzscope.Principal{ActorID: "alice", UserID: "alice", Admin: true}
	ctx := withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionNotificationSend)
	g, ok := AuthorizeNotificationRoute(ctx, "id")
	require.True(t, ok)
	require.True(t, g.Matches(ctx, "id"))
	require.False(t, g.Matches(ctx, "other"))
	require.False(t, g.Matches(withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionNotificationSend), "id"))
	_, ok = AuthorizeNotificationRoute(withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionNotificationWebhook), "id")
	require.False(t, ok)
	actor.Admin = false
	_, ok = AuthorizeNotificationRoute(withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionNotificationSend), "id")
	require.False(t, ok)
}
