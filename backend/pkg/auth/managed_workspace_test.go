package auth

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestManagedWorkspaceReadRequiresPersonalLink(t *testing.T) {
	p := authzscope.Principal{ActorID: "alice", UserID: "alice", Admin: true}
	ctx := withAuthenticatedPrincipal(t.Context(), p, entities.PermissionSlackIdentityLink)
	read, ok := AuthorizeManagedWorkspace[ManagedWorkspaceRead](ctx, ManagedWorkspaceTarget{})
	require.True(t, ok)
	require.True(t, read.Matches(ctx, ManagedWorkspaceTarget{}))
	require.False(t, read.Matches(withAuthenticatedPrincipal(t.Context(), p, entities.PermissionSlackIdentityLink), ManagedWorkspaceTarget{}))
	for _, other := range []context.Context{t.Context(), withAuthenticatedPrincipal(t.Context(), p, entities.PermissionSessionCreate, entities.PermissionSessionRead), withScopedAuthenticatedPrincipal(t.Context(), p, true, entities.PermissionSlackIdentityLink)} {
		_, ok = AuthorizeManagedWorkspace[ManagedWorkspaceRead](other, ManagedWorkspaceTarget{})
		require.False(t, ok)
	}
	_, ok = AuthorizeManagedWorkspace[ManagedWorkspaceRegister](ctx, ManagedWorkspaceTarget{Workspace: "T1"})
	require.False(t, ok)
}

func TestManagedWorkspaceWorkerGrant(t *testing.T) {
	workers := serviceauth.NewWorkers("control", "slack")
	withWorker := func(token string, fn func(context.Context)) {
		req := httptest.NewRequest("POST", "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		authenticate := workers.Slack
		if token == "control" {
			authenticate = workers.Control
		}
		called := false
		require.NoError(t, authenticate(func(c echo.Context) error { called = true; fn(c.Request().Context()); return nil })(echo.New().NewContext(req, httptest.NewRecorder())))
		require.True(t, called)
	}
	target := ManagedWorkspaceTarget{Workspace: "T1", Member: "U1", Event: "E1"}
	var saved ManagedWorkspaceGrant[ManagedWorkspaceComplete]
	var expired context.Context
	withWorker("control", func(ctx context.Context) {
		_, ok := AuthorizeManagedWorkspace[ManagedWorkspaceComplete](ctx, target)
		require.False(t, ok)
	})
	withWorker("slack", func(ctx context.Context) {
		g, ok := AuthorizeManagedWorkspace[ManagedWorkspaceComplete](ctx, target)
		require.True(t, ok)
		require.True(t, g.Matches(ctx, target))
		expired, saved = ctx, g
		for _, other := range []ManagedWorkspaceTarget{{Workspace: "T2", Member: "U1", Event: "E1"}, {Workspace: "T1", Member: "U2", Event: "E1"}, {Workspace: "T1", Member: "U1", Event: "E2"}} {
			require.False(t, g.Matches(ctx, other))
		}
		_, ok = AuthorizeManagedWorkspace[ManagedWorkspaceRegister](ctx, target)
		require.False(t, ok)
		withWorker("slack", func(other context.Context) { require.False(t, g.Matches(other, target)) })
	})
	require.False(t, saved.Matches(expired, target))
}
