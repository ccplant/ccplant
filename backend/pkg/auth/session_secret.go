package auth

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func RequireSessionSecret(permission entities.Permission) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
			if !ok {
				return echo.NewHTTPError(http.StatusUnauthorized)
			}
			if !actor.HasPermission(permission) {
				return echo.NewHTTPError(http.StatusForbidden)
			}
			return next(c)
		}
	}
}

// CanAccessSessionSecret follows the session's owner, including legacy empty
// personal scopes. A team token never acts as its creator.
func (p AuthenticatedPrincipal) CanAccessSessionSecret(owner, scope, team string) bool {
	if p.snapshot == nil {
		return false
	}
	id := p.snapshot.storage
	switch entities.ResourceScope(scope) {
	case entities.ScopeUser, "":
		return !p.snapshot.teamOnly && authzscope.Allows(authzscope.UserScope(owner), authzscope.UserScope(id.UserID))
	case entities.ScopeTeam:
		target := authzscope.TeamScope(team)
		return (id.Admin && authzscope.Allows(target, target)) || authzscope.AllowsTeamMembership(team, id.TeamIDs)
	}
	return false
}
