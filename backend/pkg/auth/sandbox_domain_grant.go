package auth

import (
	"context"
	"net/http"
	"slices"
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
	if policy == nil {
		return SandboxDomainTarget{}
	}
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
	return ok && ctx.Err() == nil && actor.snapshot == g.request && g.target == target && g.operation == operation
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
	if !ok || ctx.Err() != nil || !actor.HasPermission(permission) || target.ID == "" {
		return sandboxDomainGrant{}, false
	}

	identity := actor.snapshot.storage
	session := permission == entities.PermissionSandboxDomainReadSession
	if actor.snapshot.teamOnly && target.Scope != string(entities.ScopeTeam) {
		return sandboxDomainGrant{}, false
	}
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

// Cleanup is a dependent operation authorized by the parent policy delete.
type SandboxPolicyDomainsCleanupGrant struct{ sandboxDomainGrant }

func AuthorizeSandboxPolicyDomainsCleanup(ctx context.Context, policy *entities.SandboxPolicy) (SandboxPolicyDomainsCleanupGrant, bool) {
	grant, ok := authorizeSandboxDomain(ctx, entities.PermissionSandboxPolicyDelete, SandboxPolicyDomainTarget(policy))
	return SandboxPolicyDomainsCleanupGrant{grant}, ok
}

func (g SandboxPolicyDomainsCleanupGrant) Matches(ctx context.Context, target SandboxDomainTarget) bool {
	return g.matches(ctx, target, entities.PermissionSandboxPolicyDelete)
}

// SandboxPolicyDomainsRebindGrant binds the existing parent transfer
// authorization to the destination and the policy snapshot being moved.
type SandboxPolicyDomainsRebindGrant struct {
	request *authenticatedIdentity
	from    SandboxDomainTarget
	scope   entities.ResourceScope
	owner   string
	team    string
}

func AuthorizeSandboxPolicyDomainsRebind(ctx context.Context, policy *entities.SandboxPolicy, scope entities.ResourceScope, owner, team string) (SandboxPolicyDomainsRebindGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || policy == nil || !actor.HasPermission(entities.PermissionSandboxPolicyTransfer) || policy.ID() == "" || (actor.snapshot.teamOnly && (policy.Scope() != entities.ScopeTeam || scope != entities.ScopeTeam)) {
		return SandboxPolicyDomainsRebindGrant{}, false
	}
	identity := actor.snapshot
	owns := func(id string) bool {
		return authzscope.Allows(authzscope.UserScope(id), authzscope.UserScope(identity.storage.ActorID))
	}
	canAccessTeam := func(id string) bool {
		target := authzscope.TeamScope(id)
		return authzscope.AllowsTeamMembership(id, identity.sandboxPolicyTeamIDs) ||
			(identity.sandboxPolicyAdmin && authzscope.Allows(target, target))
	}
	if scope == entities.ScopeUser {
		if !owns(owner) || team != "" {
			return SandboxPolicyDomainsRebindGrant{}, false
		}
	} else if scope != entities.ScopeTeam || !canAccessTeam(team) {
		return SandboxPolicyDomainsRebindGrant{}, false
	}
	if policy.Scope() == entities.ScopeTeam {
		if (scope == entities.ScopeUser && !identity.sandboxPolicyAdmin) ||
			(scope == entities.ScopeTeam && !canAccessTeam(policy.TeamID())) {
			return SandboxPolicyDomainsRebindGrant{}, false
		}
	} else if policy.Scope() != entities.ScopeUser || !owns(policy.OwnerID()) {
		return SandboxPolicyDomainsRebindGrant{}, false
	}
	return SandboxPolicyDomainsRebindGrant{request: identity, from: SandboxPolicyDomainTarget(policy), scope: scope, owner: owner, team: team}, true
}

func (g SandboxPolicyDomainsRebindGrant) Matches(ctx context.Context, policy *entities.SandboxPolicy, scope entities.ResourceScope, owner, team string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor.snapshot == g.request && g.from == SandboxPolicyDomainTarget(policy) &&
		g.scope == scope && g.owner == owner && g.team == team
}

// SandboxDomainSource binds a collector read to a runtime incarnation and
// the policy version applied by the control plane.
type SandboxDomainSource struct {
	Runtime       SandboxDomainTarget
	PolicyID      string
	PolicyVersion string
}

type sandboxDomainCollectionKey struct{}
type sandboxDomainCollection struct{ marker byte }

func WithSandboxDomainCollection(ctx context.Context) context.Context {
	if _, public := AuthenticatedPrincipalFromContext(ctx); public || ctx.Err() != nil {
		return ctx
	}
	return context.WithValue(ctx, sandboxDomainCollectionKey{}, &sandboxDomainCollection{})
}

type SandboxDomainCollectGrant struct {
	collection *sandboxDomainCollection
	source     SandboxDomainSource
	policy     SandboxDomainTarget
}

type SandboxDomainMergeGrant struct {
	collection      SandboxDomainCollectGrant
	current         func(context.Context) SandboxDomainSource
	allowed, denied []string
}

func AuthorizeSandboxDomainCollection(ctx context.Context, source SandboxDomainSource, policy *entities.SandboxPolicy) (SandboxDomainCollectGrant, bool) {
	collection, ok := sandboxCollection(ctx)
	if !ok || ctx.Err() != nil || policy == nil || source.PolicyID == "" || source.Runtime.ID == "" || source.PolicyID != policy.ID() {
		return SandboxDomainCollectGrant{}, false
	}
	if source.PolicyVersion != "" {
		if source.PolicyVersion != policy.DomainVersion() {
			return SandboxDomainCollectGrant{}, false
		}
	} else if source.Runtime.CreatedAt.IsZero() || policy.CreatedAt().After(source.Runtime.CreatedAt) ||
		policy.UpdatedAt().After(source.Runtime.CreatedAt) {
		// Old runtimes have no version. Only accept a policy that existed and
		// has remained unchanged since the runtime was started.
		return SandboxDomainCollectGrant{}, false
	}
	return SandboxDomainCollectGrant{collection: collection, source: source, policy: SandboxPolicyDomainTarget(policy)}, true
}

func (g SandboxDomainCollectGrant) Complete(ctx context.Context, current func(context.Context) SandboxDomainSource, allowed, denied []string) (SandboxDomainMergeGrant, bool) {
	collection, ok := sandboxCollection(ctx)
	if !ok || ctx.Err() != nil || collection != g.collection || current == nil || current(ctx) != g.source {
		return SandboxDomainMergeGrant{}, false
	}
	return SandboxDomainMergeGrant{collection: g, current: current, allowed: slices.Clone(allowed), denied: slices.Clone(denied)}, true
}

func (g SandboxDomainMergeGrant) Matches(ctx context.Context, policy SandboxDomainTarget) bool {
	collection, ok := sandboxCollection(ctx)
	return ok && ctx.Err() == nil && g.current != nil && collection == g.collection.collection && g.collection.policy == policy && g.current(ctx) == g.collection.source
}

// Observations returns copies of the verdicts captured for this runtime.
// A caller cannot attach an independent batch to the publication grant.
func (g SandboxDomainMergeGrant) Observations() (allowed, denied []string) {
	return slices.Clone(g.allowed), slices.Clone(g.denied)
}

func sandboxCollection(ctx context.Context) (*sandboxDomainCollection, bool) {
	collection, ok := ctx.Value(sandboxDomainCollectionKey{}).(*sandboxDomainCollection)
	_, public := AuthenticatedPrincipalFromContext(ctx)
	return collection, ok && !public && ctx.Err() == nil
}
