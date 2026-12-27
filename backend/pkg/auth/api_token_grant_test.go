package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestAPITokenGrantBoundaries(t *testing.T) {
	p := authzscope.Principal{ActorID: "a", UserID: "a", TeamIDs: []string{"org/a"}}
	request := func() context.Context {
		return withAuthenticatedPrincipal(context.Background(), p, append(entities.APITokenPermissions(), entities.LocalUserPermissions()...)...)
	}
	ctx := request()
	token := func(id, owner, team, creator string) *entities.APIToken {
		scope := entities.APITokenScopeUser
		if team != "" {
			scope = entities.APITokenScopeTeam
		}
		return entities.NewAPIToken(id, "fixture", "prefix", "label", scope, entities.UserID(owner), team, []entities.Permission{entities.PermissionSessionRead}, nil, entities.UserID(creator))
	}
	read, revoke := entities.PermissionAPITokenRead, entities.PermissionAPITokenRevoke
	own := token("id", "a", "", "a")
	for _, c := range []context.Context{context.Background(), authzscope.WithPrincipal(context.Background(), p), withAuthenticatedPrincipal(context.Background(), p, entities.PermissionSessionRead)} {
		_, err := GrantAPIToken(c, read, "", "", "id")
		require.ErrorIs(t, err, ErrAPITokenDenied)
	}
	g, err := GrantAPIToken(ctx, read, "", "", "id")
	require.NoError(t, err)
	require.True(t, g.Allows(ctx, read, own))
	require.False(t, g.Allows(request(), read, own))
	require.False(t, g.Allows(ctx, revoke, own))
	require.False(t, g.Allows(ctx, read, token("x", "a", "", "a")))
	require.False(t, g.Allows(ctx, read, token("id", "b", "", "a")))
	_, ok := g.Revoke(ctx, own)
	require.False(t, ok)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.False(t, g.Allows(canceled, read, own))
	_, err = GrantAPIToken(canceled, read, "", "", "id")
	require.ErrorIs(t, err, ErrAPITokenDenied)
	list, err := GrantAPIToken(ctx, entities.PermissionAPITokenList, "", "org/a", "")
	require.NoError(t, err)
	inside := token("id", "sa-org-a", "org/a", "someone")
	collision := token("other", "sa-org-a", "org-a", "a")
	rows, err := list.Filter(ctx, entities.PermissionAPITokenList, []*entities.APIToken{inside, collision, own, nil})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "org/a", rows[0].TeamID())
	g, err = GrantAPIToken(ctx, revoke, "", "", "id")
	require.NoError(t, err)
	require.False(t, g.Allows(ctx, revoke, inside))
	require.False(t, g.Allows(ctx, revoke, token("id", "sa-org-b", "org/b", "a")))
	require.True(t, g.Allows(ctx, revoke, token("id", "sa-org-a", "org/a", "a")))
	_, err = GrantAPIToken(ctx, entities.PermissionLocalUserTokenDelete, "b", "", "id")
	require.ErrorIs(t, err, ErrAPITokenDenied)
	p.Admin = true
	admin := request()
	g, err = GrantAPIToken(admin, entities.PermissionLocalUserTokenDelete, "b", "", "id")
	require.NoError(t, err)
	require.False(t, g.Allows(admin, entities.PermissionLocalUserTokenDelete, own))
	require.False(t, g.Allows(admin, entities.PermissionLocalUserTokenDelete, token("id", "b", "org/a", "a")))
	require.True(t, g.Allows(admin, entities.PermissionLocalUserTokenDelete, token("id", "b", "", "a")))
}

func TestAPITokenDelegationSnapshot(t *testing.T) {
	u := entities.NewUser("a", entities.UserTypeRegular, "a")
	require.NoError(t, u.SetRoles([]entities.Role{entities.RoleAdmin}))
	u.SetPermissions([]entities.Permission{entities.PermissionAPITokenIssue, entities.PermissionSessionRead})
	u.MarkNamedAPIToken()
	check := u.TokenDelegationCheck()
	u.AddPermission(entities.PermissionSessionCreate)
	require.True(t, check(entities.PermissionSessionRead))
	for _, p := range []entities.Permission{"", "*", entities.PermissionAdmin, entities.PermissionSessionCreate, entities.PermissionLocalUserTokenCreate} {
		require.False(t, check(p))
	}
	require.False(t, u.HasPermission(entities.PermissionLocalUserTokenList))
}

func TestAPITokenSignedSessionBounds(t *testing.T) {
	const master = "fixture"
	for _, tc := range []struct {
		name, teams string
		signed      bool
	}{
		{"ordinary admin", "", false}, {"limited", "org/a", true}, {"cleared", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
			require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
			ec := echo.New().NewContext(httptest.NewRequest("GET", "/api-tokens", nil), httptest.NewRecorder())
			az := buildAuthorizationContext(user)
			if tc.signed {
				mac := hmac.New(sha256.New, []byte(master))
				_, _ = mac.Write([]byte(sessionTeamCapabilityContext + "session\x00" + tc.teams))
				h := ec.Request().Header
				h.Set("X-CCPlant-Session-ID", "session")
				h.Set("X-CCPlant-Authorized-Teams", tc.teams)
				h.Set("X-CCPlant-Session-Control-Token", base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
				applySessionTeamCapability(ec, &config.Config{KubernetesSession: config.KubernetesSessionConfig{ProvisionerToken: master}}, az)
			}
			attachStoragePrincipal(ec, az)
			ctx := ec.Request().Context()
			personal := entities.NewAPIToken("id", "fixture", "prefix", "mine", entities.APITokenScopeUser, user.ID(), "", []entities.Permission{entities.PermissionSessionRead}, nil, user.ID())
			for _, op := range []entities.Permission{entities.PermissionAPITokenIssue, entities.PermissionAPITokenList, entities.PermissionLocalUserTokenList} {
				_, err := GrantAPIToken(ctx, op, user.ID(), "", "")
				require.Equal(t, !tc.signed, err == nil)
			}
			for _, op := range []entities.Permission{entities.PermissionAPITokenRead, entities.PermissionAPITokenRevoke} {
				g, err := GrantAPIToken(ctx, op, "", "", "id")
				require.NoError(t, err)
				require.Equal(t, !tc.signed, g.Allows(ctx, op, personal))
				for _, team := range []string{"org/a", "org/b"} {
					for _, creator := range []entities.UserID{"alice", "bob"} {
						tok := entities.NewAPIToken("id", "fixture", "prefix", "team", entities.APITokenScopeTeam, ServiceAccountTokenUserID(team), team, []entities.Permission{entities.PermissionSessionRead}, nil, creator)
						want := !tc.signed || team == tc.teams && (op == entities.PermissionAPITokenRead || creator == user.ID())
						require.Equal(t, want, g.Allows(ctx, op, tok), "%s %s %s", op, team, creator)
					}
				}
			}
		})
	}
}
