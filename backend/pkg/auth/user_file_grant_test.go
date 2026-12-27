package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestUserFileGrant(t *testing.T) {
	actor := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"team"}, Admin: true}
	request := func() context.Context {
		return withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionUserFileRead)
	}
	ctx, cancel := context.WithCancel(request())
	defer cancel()
	g, ok := AuthorizeUserFile[UserFileRead](ctx, "alice", "file")
	require.True(t, ok)
	require.True(t, g.Matches(ctx, "alice", "file"))
	require.False(t, g.Matches(ctx, "alice", "other"))
	require.False(t, g.Matches(request(), "alice", "file"))
	for _, owner := range []string{"bob", "team", ""} {
		_, ok = AuthorizeUserFile[UserFileRead](ctx, owner, "file")
		require.False(t, ok)
		require.False(t, g.Matches(ctx, owner, "file"))
	}
	_, ok = AuthorizeUserFile[UserFileList](ctx, "alice", "")
	require.False(t, ok)
	_, ok = AuthorizeUserFile[UserFileRead](withScopedAuthenticatedPrincipal(context.Background(), actor, true, entities.PermissionUserFileRead), "alice", "file")
	require.False(t, ok)
	_, ok = AuthorizeUserFile[UserFileRead](withAuthenticatedPrincipal(context.Background(), actor, entities.PermissionSessionRead), "alice", "file")
	require.False(t, ok)
	cancel()
	require.False(t, g.Matches(ctx, "alice", "file"))
}

func TestUserFileSessionGrant(t *testing.T) {
	req := &entities.RunServerRequest{UserID: "alice", Scope: entities.ScopeUser, CredentialSource: "none"}
	allocation := &sessionallocation.AllocationRequest{SessionID: "session", Status: sessionallocation.StatusAllocating, Request: req}
	ctx := WithCredentialAllocation(context.Background(), allocation)
	g, ok := AuthorizeUserFileUse(ctx, "session", req)
	require.True(t, ok)
	require.True(t, g.Matches(ctx, "session", "alice"))
	require.False(t, g.Matches(ctx, "session", "bob"))
	require.False(t, g.Matches(ctx, "another", "alice"))
	require.False(t, g.Matches(WithCredentialAllocation(context.Background(), allocation), "session", "alice"))
	req.OmitUserFiles = true
	_, ok = AuthorizeUserFileUse(WithCredentialAllocation(context.Background(), allocation), "session", req)
	require.False(t, ok)
	req.OmitUserFiles = false
	req.Scope = entities.ScopeTeam
	_, ok = AuthorizeUserFileUse(ctx, "session", req)
	require.False(t, ok)
}
