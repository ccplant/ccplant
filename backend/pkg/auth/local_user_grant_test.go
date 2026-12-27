package auth

import (
	"context"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"testing"
)

func TestLocalUserGrant(t *testing.T) {
	for _, admin := range []bool{true, false} {
		for _, team := range []bool{true, false} {
			p := authzscope.Principal{ActorID: "self", UserID: "self", Admin: admin}
			ctx := withScopedAuthenticatedPrincipal(context.Background(), p, team, entities.PermissionLocalUserRead, entities.PermissionLocalUserSuspend)
			_, ok := AuthorizeLocalUser(ctx, "self", LocalUserRead{})
			require.Equal(t, admin && !team, ok)
			g, ok := AuthorizeLocalUser(ctx, "other", LocalUserTransition{From: entities.UserStatusActive, To: entities.UserStatusSuspended})
			require.Equal(t, admin && !team, ok)
			_, _, ok = g.Command(withScopedAuthenticatedPrincipal(context.Background(), p, team, entities.PermissionLocalUserSuspend))
			require.False(t, ok)
			_, ok = AuthorizeLocalUser(ctx, "other", LocalUserTransition{From: entities.UserStatusSuspended, To: entities.UserStatusActive})
			require.False(t, ok)
			_, ok = AuthorizeLocalUser(ctx, "other", LocalUserDelete{})
			require.False(t, ok)
			_, ok = AuthorizeLocalUser(ctx, "", LocalUserRead{})
			require.False(t, ok)
		}
	}
}

func TestLocalUserNotificationDelegation(t *testing.T) {
	admin := authzscope.Principal{ActorID: "admin", UserID: "admin", Admin: true}
	for _, op := range entities.NotificationPermissions() {
		cmd := LocalUserTokenCreate{Permissions: []entities.Permission{op}}
		for _, allowed := range []bool{true, false} {
			permissions := []entities.Permission{entities.PermissionLocalUserTokenCreate}
			if allowed {
				permissions = append(permissions, op)
			}
			ctx := withAuthenticatedPrincipal(context.Background(), admin, permissions...)
			_, ok := AuthorizeLocalUser(ctx, "fixture", cmd)
			require.Equal(t, allowed, ok)
		}
	}
	ctx := withAuthenticatedPrincipal(context.Background(), admin, entities.PermissionLocalUserTokenCreate, entities.PermissionSettingsWrite)
	_, ok := AuthorizeLocalUser(ctx, "fixture", LocalUserTokenCreate{Permissions: []entities.Permission{entities.PermissionSettingsWrite}})
	require.False(t, ok)
}

func TestLocalUserSessionDelegation(t *testing.T) {
	admin := authzscope.Principal{ActorID: "issuer", UserID: "issuer", Admin: true}
	sets := [][]entities.Permission{
		{entities.PermissionNotificationConfigure, entities.PermissionSettingsWrite},
		{entities.PermissionSessionStart, entities.PermissionSessionPoolUse, entities.PermissionProfileRead, entities.PermissionCredentialsUse},
	}
	for _, op := range entities.SessionPermissions() {
		sets = append(sets, []entities.Permission{op})
	}
	for _, ops := range sets {
		for i := 0; i <= len(ops); i++ {
			ctx := withAuthenticatedPrincipal(context.Background(), admin, append([]entities.Permission{entities.PermissionLocalUserTokenCreate}, ops[:i]...)...)
			_, ok := AuthorizeLocalUser(ctx, "fixture", LocalUserTokenCreate{Permissions: ops})
			require.Equal(t, i == len(ops), ok)
		}
	}
}
