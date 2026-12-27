package auth

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// GitHubConnectionGrant binds a single operation to the authenticated request
// and the route target. Identity ownership is resolved by the controller.
type GitHubConnectionGrant struct {
	request   *authenticatedIdentity
	operation entities.Permission
	target    string
}

func authorizeGitHubConnection(ctx context.Context, operation entities.Permission, target string) (GitHubConnectionGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	legacy := entities.GitHubConnectionLegacyPermission(operation)
	if !ok || legacy == "" || !actor.HasPermission(operation) {
		return GitHubConnectionGrant{}, false
	}
	if legacy == entities.PermissionAdmin && !actor.snapshot.githubConnectionAdmin {
		return GitHubConnectionGrant{}, false
	}
	return GitHubConnectionGrant{request: actor.snapshot, operation: operation, target: target}, true
}

func (g GitHubConnectionGrant) allows(ctx context.Context, operation entities.Permission, target string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && g.request == actor.snapshot && g.operation == operation && g.target == target
}

// RequireGitHubConnectionOperation enforces the grant at the route dispatch
// boundary before the handler can expose credentials or mutate a resource.
func RequireGitHubConnectionOperation(operation entities.Permission, targetParam string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			ctx := c.Request().Context()
			if _, ok := AuthenticatedPrincipalFromContext(ctx); !ok {
				return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
			}
			target := c.Param(targetParam)
			grant, ok := authorizeGitHubConnection(ctx, operation, target)
			if !ok || !grant.allows(ctx, operation, target) {
				return echo.NewHTTPError(http.StatusForbidden, "Insufficient permissions")
			}
			return next(c)
		}
	}
}
