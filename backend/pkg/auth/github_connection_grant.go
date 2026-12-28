package auth

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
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
	if !ok || ctx.Err() != nil || legacy == "" || !actor.HasPermission(operation) {
		return GitHubConnectionGrant{}, false
	}
	if actor.snapshot.teamOnly && operation != entities.PermissionGitHubListAvailable && operation != entities.PermissionGitHubUse {
		return GitHubConnectionGrant{}, false
	}
	if legacy == entities.PermissionAdmin && !actor.snapshot.githubConnectionAdmin {
		return GitHubConnectionGrant{}, false
	}
	return GitHubConnectionGrant{request: actor.snapshot, operation: operation, target: target}, true
}

func (g GitHubConnectionGrant) allows(ctx context.Context, operation entities.Permission, target string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && g.request == actor.snapshot && g.operation == operation && g.target == target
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
			c.SetRequest(c.Request().WithContext(context.WithValue(ctx, githubGrantKey{}, grant)))
			return next(c)
		}
	}
}

type githubGrantKey struct{}

// GitHubOperation checks the middleware-issued capability at the resource boundary.
func GitHubOperation(ctx context.Context, op entities.Permission, target string) bool {
	g, ok := ctx.Value(githubGrantKey{}).(GitHubConnectionGrant)
	if !ok || !g.allows(ctx, op, target) {
		return false
	}
	p, present := authzscope.FromContext(ctx)
	_, service := serviceauth.FromContext(ctx)
	return !service && present && p.ActorID == g.request.storage.ActorID && p.UserID == g.request.storage.UserID
}

func CheckGitHubActor(c echo.Context, op entities.Permission, target string) bool {
	user := GetUserFromContext(c)
	actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
	return ok && user != nil && string(user.ID()) == actor.snapshot.storage.ActorID && GitHubOperation(c.Request().Context(), op, target)
}

// AllowsGitHubReference checks only newly selected connections and destinations.
func AllowsGitHubReference(ctx context.Context, old, next *entities.SessionParams) bool {
	if next == nil {
		return true
	}
	if old == nil {
		old = &entities.SessionParams{}
	}
	if (next.ConnectionID == "" || old.ConnectionID == next.ConnectionID) && (next.RepoFullName == "" || old.RepoFullName == next.RepoFullName) {
		return true
	}
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	p, present := authzscope.FromContext(ctx)
	_, service := serviceauth.FromContext(ctx)
	return ok && present && !service && ctx.Err() == nil && actor.StorageIdentity().ActorID == p.ActorID && actor.HasPermission(entities.PermissionGitHubUse)
}
