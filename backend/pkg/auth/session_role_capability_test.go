package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type profileRoleTestAuth struct {
	services.AuthService
	user *entities.User
}

func (s profileRoleTestAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return s.user, nil
}

func TestSessionAPIRolesNarrowBrokerPermissions(t *testing.T) {
	const master = "test-provisioner-key"
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	user.SetResolvedTeamIDs([]string{"org/ambient"})

	for _, tc := range []struct {
		name, headerSession string
		claims              SessionRoleCapability
		keyUser             *entities.User
		wantDenied          bool
	}{
		{
			name: "personal", headerSession: "one", keyUser: user,
			claims: SessionRoleCapability{SessionID: "one", UserID: "alice", Teams: []string{"org/allowed"}, Permissions: []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionList}},
		},
		{
			name: "team", headerSession: "one", keyUser: entities.NewServiceAccountUser("sa-org-allowed", "org/allowed", []entities.Permission{entities.PermissionSessionStart}),
			claims: SessionRoleCapability{SessionID: "one", TeamID: "org/allowed", Permissions: []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionList}},
		},
		{
			name: "wrong session", headerSession: "two", keyUser: user, wantDenied: true,
			claims: SessionRoleCapability{SessionID: "one", UserID: "alice", Permissions: []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionList}},
		},
		{
			name: "wrong user", headerSession: "one", keyUser: user, wantDenied: true,
			claims: SessionRoleCapability{SessionID: "one", UserID: "bob", Permissions: []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionList}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capability, err := SignSessionRoleCapability(master, tc.claims)
			require.NoError(t, err)
			request := httptest.NewRequest(http.MethodGet, "/search", nil)
			request.Header.Set("X-API-Key", "broker-fixture")
			request.Header.Set("X-CCPlant-Session-Control-Token", capability)
			request.Header.Set("X-CCPlant-Session-ID", tc.headerSession)
			request.Header.Set("X-CCPlant-Authorized-Teams", "org/ambient")
			c := echo.New().NewContext(request, httptest.NewRecorder())
			var reached bool
			err = AuthMiddleware(&config.Config{KubernetesSession: config.KubernetesSessionConfig{ProvisionerToken: master}}, profileRoleTestAuth{user: tc.keyUser})(func(c echo.Context) error {
				reached = true
				actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
				require.True(t, ok)
				require.True(t, actor.UsesSessionAPIRoles())
				require.True(t, actor.HasPermission(entities.PermissionSessionList))
				require.True(t, GetUserFromContext(c).HasPermission(entities.PermissionSessionRead))
				require.False(t, actor.HasPermission(entities.PermissionSessionStart))
				require.False(t, actor.CanDelegateTokenPermission(entities.PermissionAdmin))
				require.Equal(t, []string{"org/allowed"}, actor.StorageIdentity().TeamIDs)
				return nil
			})(c)
			if tc.wantDenied {
				require.ErrorIs(t, err, echo.ErrForbidden)
				require.False(t, reached)
			} else {
				require.NoError(t, err)
				require.True(t, reached)
			}
		})
	}
}
