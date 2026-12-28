package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestSessionSecretLegacyPermissionParity(t *testing.T) {
	for _, admin := range []bool{false, true} {
		for mask := 0; mask < 4; mask++ {
			var legacy []entities.Permission
			if mask&1 != 0 {
				legacy = append(legacy, entities.PermissionSessionRead)
			}
			if mask&2 != 0 {
				legacy = append(legacy, entities.PermissionSessionCreate)
			}
			for _, kind := range []string{"interactive", "restored", "new", "team"} {
				u := entities.NewUser("alice", entities.UserTypeRegular, "alice")
				u.SetResolvedTeamIDs([]string{"org/dev"})
				u.SetPermissions(legacy)
				if admin {
					require.NoError(t, u.SetRoles([]entities.Role{entities.RoleAdmin}))
				}
				switch kind {
				case "restored":
					u.SetPermissions(entities.InheritLegacyOneTimeSecretPermissions(entities.InheritLegacySessionSecretPermissions(legacy, admin)))
					u.MarkNamedAPIToken()
				case "new":
					u.MarkNamedAPIToken()
				case "team":
					u = entities.NewServiceAccountUser("svc", "org/dev", entities.InheritLegacyOneTimeSecretPermissions(entities.InheritLegacySessionSecretPermissions(legacy, false)))
					u.MarkNamedAPIToken()
				}
				ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
				old := buildAuthorizationContext(u)
				attachStoragePrincipal(ctx, old)
				principal, ok := AuthenticatedPrincipalFromContext(ctx.Request().Context())
				require.True(t, ok)
				for _, target := range [][3]string{{"alice", "", ""}, {"alice", "user", ""}, {"bob", "user", ""}, {"bob", "team", "org/dev"}, {"bob", "team", "org/other"}, {"bob", "team", ""}, {"alice", "unknown", ""}} {
					owner, scope, team := target[0], target[1], target[2]
					require.Equal(t, old.CanAccessResource(owner, scope, team), principal.CanAccessSessionSecret(owner, scope, team))
				}
				for _, op := range entities.OneTimeSecretPermissions() {
					bit := 2
					if op == entities.PermissionOneTimeSecretList {
						bit = 1
					}
					expected := kind != "new" && (u.IsAdmin() || mask&bit != 0)
					called := false
					err := RequireSessionSecret(op)(func(echo.Context) error { called = true; return nil })(ctx)
					require.Equal(t, expected, err == nil)
					require.Equal(t, expected, called)
				}
			}
		}
	}
}
