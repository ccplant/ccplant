package auth

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func RequireSandboxDomainPermission(permission entities.Permission) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
			if !ok {
				return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
			}
			if !actor.HasPermission(permission) {
				return echo.NewHTTPError(http.StatusForbidden, "Insufficient permissions")
			}
			return next(c)
		}
	}
}

// SandboxDomainTarget is the ownership snapshot read from the target's store.
type SandboxDomainTarget struct {
	ID, Owner, Scope, Team, Runtime string
	CreatedAt, UpdatedAt            time.Time
	RuntimeGeneration               int64
}

func SandboxPolicyDomainTarget(policy *entities.SandboxPolicy) SandboxDomainTarget {
	return SandboxDomainTarget{
		ID: policy.ID(), Owner: policy.OwnerID(), Scope: string(policy.Scope()),
		Team: policy.TeamID(), CreatedAt: policy.CreatedAt(), UpdatedAt: policy.UpdatedAt(),
	}
}

type sandboxDomainGrant struct {
	request   *authenticatedIdentity
	target    SandboxDomainTarget
	operation entities.Permission
}

type SessionSandboxDomainsReadGrant struct{ sandboxDomainGrant }
type SandboxPolicyDomainsReadGrant struct{ sandboxDomainGrant }
type SandboxPolicyDomainsReplaceIgnoredGrant struct{ sandboxDomainGrant }

func (g sandboxDomainGrant) matches(ctx context.Context, target SandboxDomainTarget, operation entities.Permission) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && actor.snapshot == g.request && g.target == target && g.operation == operation
}

func (g SessionSandboxDomainsReadGrant) Matches(ctx context.Context, target SandboxDomainTarget) bool {
	return g.matches(ctx, target, entities.PermissionSandboxDomainReadSession)
}

func (g SandboxPolicyDomainsReadGrant) Matches(ctx context.Context, target SandboxDomainTarget) bool {
	return g.matches(ctx, target, entities.PermissionSandboxDomainReadPolicy)
}

func (g SandboxPolicyDomainsReplaceIgnoredGrant) Matches(ctx context.Context, target SandboxDomainTarget) bool {
	return g.matches(ctx, target, entities.PermissionSandboxDomainReplaceIgnored)
}

func authorizeSandboxDomain(ctx context.Context, permission entities.Permission, target SandboxDomainTarget) (sandboxDomainGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(permission) || target.ID == "" {
		return sandboxDomainGrant{}, false
	}

	identity := actor.snapshot.storage
	session := permission == entities.PermissionSandboxDomainReadSession
	var allowed bool
	switch target.Scope {
	case string(entities.ScopeTeam):
		teams := actor.snapshot.sandboxPolicyTeamIDs
		if session {
			teams = identity.TeamIDs
		}
		allowed = authzscope.AllowsTeamMembership(target.Team, teams)
		if session && identity.Admin {
			scope := authzscope.TeamScope(target.Team)
			allowed = authzscope.Allows(scope, scope)
		}
	case string(entities.ScopeUser):
		owner := identity.ActorID
		if session {
			owner = identity.UserID
		}
		allowed = authzscope.Allows(authzscope.UserScope(target.Owner), authzscope.UserScope(owner))
	case "":
		allowed = session && authzscope.Allows(authzscope.UserScope(target.Owner), authzscope.UserScope(identity.UserID))
	}
	if !allowed {
		return sandboxDomainGrant{}, false
	}
	return sandboxDomainGrant{request: actor.snapshot, target: target, operation: permission}, true
}

func AuthorizeSessionSandboxDomainsRead(ctx context.Context, target SandboxDomainTarget) (SessionSandboxDomainsReadGrant, bool) {
	grant, ok := authorizeSandboxDomain(ctx, entities.PermissionSandboxDomainReadSession, target)
	return SessionSandboxDomainsReadGrant{grant}, ok
}

func AuthorizeSandboxPolicyDomainsRead(ctx context.Context, target SandboxDomainTarget) (SandboxPolicyDomainsReadGrant, bool) {
	grant, ok := authorizeSandboxDomain(ctx, entities.PermissionSandboxDomainReadPolicy, target)
	return SandboxPolicyDomainsReadGrant{grant}, ok
}

func AuthorizeSandboxPolicyDomainsReplaceIgnored(ctx context.Context, target SandboxDomainTarget) (SandboxPolicyDomainsReplaceIgnoredGrant, bool) {
	grant, ok := authorizeSandboxDomain(ctx, entities.PermissionSandboxDomainReplaceIgnored, target)
	return SandboxPolicyDomainsReplaceIgnoredGrant{grant}, ok
}
