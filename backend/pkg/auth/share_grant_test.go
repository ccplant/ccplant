package auth

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestShareGrantBinding(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"red"}}
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.SharePermissions()...)
	target := ShareTarget{ID: "one", Owner: "alice", Scope: "user"}
	row := entities.NewSessionShare("one", "alice")
	row.Mode = entities.ShareReadWrite
	row.TeamID = "red"
	write, ok := AuthorizeShareWrite(ctx, target, nil, row)
	require.True(t, ok)
	require.True(t, write.Matches(ctx, row, ""))
	require.False(t, write.Matches(ctx, row, "new"))
	other := withAuthenticatedPrincipal(context.Background(), identity, entities.SharePermissions()...)
	require.False(t, write.Matches(other, row, ""))
	row.Mode = entities.ShareReadOnly
	require.False(t, write.Matches(ctx, row, ""))
	row.Mode = entities.ShareReadWrite
	createOnly := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionShareCreate)
	replacement := entities.NewSessionShare("one", "alice")
	replacement.Mode = entities.ShareReadOnly
	updateOnly := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionShareUpdate)
	_, ok = AuthorizeShareWrite(updateOnly, target, row, replacement)
	require.True(t, ok)
	_, ok = AuthorizeShareWrite(updateOnly, target, nil, replacement)
	require.False(t, ok)
	_, ok = AuthorizeShareWrite(createOnly, target, row, replacement)
	require.False(t, ok)
	lookup, ok := AuthorizeShareSettings(ctx, target, entities.PermissionShareRevoke)
	require.True(t, ok)
	revoke, ok := AuthorizeShareRevoke(ctx, lookup, row)
	require.True(t, ok)
	require.True(t, revoke.Matches(ctx, "one", row.Token()))
	require.False(t, revoke.Matches(other, "one", row.Token()))
	require.False(t, revoke.Matches(ctx, "one", "replacement"))
	target.Owner = "bob"
	_, ok = AuthorizeShareSettings(ctx, target, entities.PermissionShareRead)
	require.False(t, ok)
	read, ok := AuthorizeShareView(ctx, "one")
	require.True(t, ok)
	req := httptest.NewRequest("POST", "/one/message", nil).WithContext(ctx)
	grant, ok := read.Runtime(req, row)
	require.True(t, ok)
	require.True(t, grant.Matches(req, row))
	require.False(t, grant.Matches(req.WithContext(other), row))
	req.URL.Path = "/one/rpc"
	require.False(t, grant.Matches(req, row))
	req.URL.Path = "/one/message"
	expired := time.Now()
	row.SetExpiresAt(&expired)
	require.False(t, grant.Matches(req, row))
	_, ok = read.Runtime(req, row)
	require.False(t, ok)
}
func TestLegacyShareRequest(t *testing.T) {
	req := httptest.NewRequest("GET", "/s/link/status", nil)
	grant, ok := AuthorizeLegacyShare(req, "link")
	require.True(t, ok)
	require.False(t, grant.Matches(req, "other"))
	require.False(t, grant.Matches(req.Clone(req.Context()), "link"))
	req.Method = "POST"
	require.False(t, grant.Matches(req, "link"))
}

func TestShareLookupOperationAndTeamOnly(t *testing.T) {
	ctx := withScopedAuthenticatedPrincipal(context.Background(), authzscope.Principal{ActorID: "service", UserID: "service", TeamIDs: []string{"red"}}, true, entities.SharePermissions()...)
	view, ok := AuthorizeShareView(ctx, "s")
	require.True(t, ok)
	require.False(t, view.Matches(ctx, "s", entities.PermissionShareRead))
	require.False(t, view.Matches(ctx, "s", entities.PermissionShareRevoke))
	target := ShareTarget{ID: "s", Owner: "service", Scope: "user", Team: "red"}
	_, ok = AuthorizeShareSettings(ctx, target, entities.PermissionShareRead)
	require.False(t, ok)
	target.Scope = "team"
	target.Team = "blue"
	_, ok = AuthorizeShareSettings(ctx, target, entities.PermissionShareRead)
	require.False(t, ok)
	target.Team = "red"
	settings, ok := AuthorizeShareSettings(ctx, target, entities.PermissionShareRead)
	require.True(t, ok)
	require.False(t, settings.Matches(ctx, "s", entities.PermissionShareView))
	row := entities.NewSessionShare("s", "service")
	row.Mode = entities.ShareReadOnly
	for _, team := range []string{"", "blue", "red"} {
		row.TeamID = team
		_, ok = AuthorizeShareWrite(ctx, target, nil, row)
		require.Equal(t, team == "red", ok)
		require.Equal(t, team == "red", settings.AllowsSettingsRow(row))
	}
}
