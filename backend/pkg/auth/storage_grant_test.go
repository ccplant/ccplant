package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestStorageGrant(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"red"}}
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionStorageFilePut)
	s := entities.NewStorage("one", "data", "", "alice", entities.ScopeUser, "", entities.StorageKindObjectSnapshot, "", "", "")
	g, ok := AuthorizeStorage[StorageFilePut](ctx, "one", "x")
	require.True(t, ok)
	b, ok := BindStorageFile(ctx, g, s)
	require.True(t, ok)
	file := entities.StorageFile{Path: "x"}
	require.True(t, b.Matches(ctx, s, file))
	require.False(t, b.Matches(ctx, s, entities.StorageFile{Path: "x", Deleted: true}))
	require.False(t, b.Matches(ctx, s, entities.StorageFile{Path: "y"}))
	require.False(t, b.Matches(withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionStorageFilePut), s, file))
	_, ok = AuthorizeStorage[StorageAttach](ctx, "one", "")
	require.False(t, ok)
	s.SetCreatedAt(s.CreatedAt().Add(1))
	require.False(t, b.Matches(ctx, s, file))
	teamCtx := withScopedAuthenticatedPrincipal(context.Background(), identity, true, entities.PermissionStorageAttach)
	attach, ok := AuthorizeStorage[StorageAttach](teamCtx, "one", "")
	require.True(t, ok)
	require.False(t, attach.Allows(teamCtx, s, ""))
	team := entities.NewStorage("one", "data", "", "alice", entities.ScopeTeam, "red", entities.StorageKindObjectSnapshot, "", "", "")
	require.True(t, attach.Allows(teamCtx, team, ""))
	cancelled, cancel := context.WithCancel(teamCtx)
	cancel()
	require.False(t, attach.Allows(cancelled, team, ""))
}

func TestStorageWriteGrantBindsTransition(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice"}
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.StoragePermissions()...)
	old := entities.NewStorage("one", "data", "", "alice", entities.ScopeUser, "", entities.StorageKindObjectSnapshot, "", "", "")
	old.SetVersion("1")
	next := *old
	next.SetFiles(old.Files())
	put, ok := AuthorizeStorage[StorageFilePut](ctx, "one", "x")
	require.True(t, ok)
	file, ok := BindStorageFile(ctx, put, old)
	require.True(t, ok)
	_, err := next.ApplyFiles([]entities.StorageFile{{Path: "x", Digest: "data"}})
	require.NoError(t, err)
	grant := file.BindManifest(ctx, &next)
	require.True(t, grant.AllowsTransition(ctx, old, &next))
	require.False(t, grant.Matches(context.Background(), &next))
	update, ok := AuthorizeStorage[StorageUpdate](ctx, "one", "")
	require.True(t, ok)
	require.False(t, BindStorageUpdate(ctx, update, &next).AllowsTransition(ctx, old, &next))
	old.SetVersion("2")
	require.False(t, grant.AllowsTransition(ctx, old, &next))
	old.SetVersion("1")
	next.SetName("changed")
	require.False(t, grant.Matches(ctx, &next))
	require.False(t, file.BindManifest(ctx, &next).AllowsTransition(ctx, old, &next))
}

func TestStorageNamedTokenDefaults(t *testing.T) {
	u := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	for _, p := range entities.StoragePermissions() {
		require.True(t, u.HasPermission(p))
	}
	u.MarkNamedAPIToken()
	u.SetPermissions([]entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate, entities.PermissionStorageRead})
	for _, p := range entities.StoragePermissions() {
		require.Equal(t, p == entities.PermissionStorageRead, u.HasPermission(p))
	}
}
