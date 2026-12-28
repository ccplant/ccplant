package controllers

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

func (c *SessionController) SetSandboxPolicies(repo repositories.SandboxPolicyRepository) {
	c.sandboxPolicies = repo
}
func (c *SessionProfileController) SetSandboxPolicies(repo repositories.SandboxPolicyRepository) {
	c.sandboxPolicies = repo
}

type sandboxPolicyBinding struct {
	repo  repositories.SandboxPolicyRepository
	id    string
	grant auth.SandboxPolicyGrant[auth.PolicyAssign]
}

func bindSandboxPolicy(ctx context.Context, repo repositories.SandboxPolicyRepository, id string, scope entities.ResourceScope, team string) (*sandboxPolicyBinding, error) {
	if id == "" {
		return nil, nil
	}
	denied := echo.NewHTTPError(http.StatusForbidden, "sandbox policy assignment denied")
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(entities.PermissionSandboxPolicyAssign) {
		return nil, denied
	}
	if repo == nil {
		return nil, echo.ErrServiceUnavailable
	}
	p, err := repo.GetByID(ctx, id)
	if err != nil || p == nil || p.ID() != id {
		return nil, denied
	}
	grant, ok := auth.AuthorizeSandboxPolicy[auth.PolicyAssign](ctx, p)
	if !ok || !grant.Matches(ctx, p) || !p.MatchesDestination(scope, actor.StorageIdentity().ActorID, team) {
		return nil, denied
	}
	return &sandboxPolicyBinding{repo: repo, id: id, grant: grant}, nil
}

func (b *sandboxPolicyBinding) check(ctx context.Context) error {
	if b == nil {
		return nil
	}
	p, err := b.repo.GetByID(ctx, b.id)
	if err != nil || !b.grant.Matches(ctx, p) {
		return echo.NewHTTPError(http.StatusConflict, "sandbox policy changed during assignment")
	}
	return nil
}

func (c *SessionProfileController) checkPolicyAssignment(ctx echo.Context, profile *entities.SessionProfile) error {
	cfg := profile.Config()
	ids := []string{cfg.SandboxPolicyID()}
	if params := cfg.Params(); params != nil && params.Sandbox != nil && params.Sandbox.PolicyID != ids[0] {
		ids = append(ids, params.Sandbox.PolicyID)
	}
	for _, id := range ids {
		binding, err := bindSandboxPolicy(ctx.Request().Context(), c.sandboxPolicies, id, profile.Scope(), profile.TeamID())
		if err != nil {
			return err
		}
		if err := binding.check(ctx.Request().Context()); err != nil {
			return err
		}
	}
	return nil
}
