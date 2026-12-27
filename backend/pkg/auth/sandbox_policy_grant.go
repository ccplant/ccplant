package auth

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type PolicyCreate struct{}
type PolicyRead struct{}
type PolicyUpdate struct{}
type PolicyList struct{}
type PolicyAssign struct{}

type policyOperation interface {
	PolicyCreate | PolicyRead | PolicyUpdate | PolicyList | PolicyAssign
}
type SandboxPolicyGrant[Op policyOperation] struct {
	_     Op
	grant sandboxDomainGrant
}

func policyPermission[Op policyOperation]() entities.Permission {
	var op Op
	switch any(op).(type) {
	case PolicyCreate:
		return entities.PermissionSandboxPolicyCreate
	case PolicyRead:
		return entities.PermissionSandboxPolicyRead
	case PolicyUpdate:
		return entities.PermissionSandboxPolicyUpdate
	case PolicyList:
		return entities.PermissionSandboxPolicyList
	case PolicyAssign:
		return entities.PermissionSandboxPolicyAssign
	}
	return ""
}

// Each row, including each list result, must pass the same ownership check.
func AuthorizeSandboxPolicy[Op policyOperation](ctx context.Context, p *entities.SandboxPolicy) (SandboxPolicyGrant[Op], bool) {
	var zero SandboxPolicyGrant[Op]
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || p == nil || actor.snapshot.teamOnly && p.Scope() != entities.ScopeTeam {
		return zero, false
	}
	g, ok := authorizeSandboxDomain(ctx, policyPermission[Op](), SandboxPolicyDomainTarget(p))
	return SandboxPolicyGrant[Op]{grant: g}, ok
}
func (g SandboxPolicyGrant[Op]) Matches(ctx context.Context, p *entities.SandboxPolicy) bool {
	return p != nil && ctx.Err() == nil && g.grant.matches(ctx, SandboxPolicyDomainTarget(p), policyPermission[Op]())
}
