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
