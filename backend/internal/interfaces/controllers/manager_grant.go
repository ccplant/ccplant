package controllers

import (
	"context"
	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"net/http"
	"slices"
	"strings"
)

type managerGrant struct {
	actor   auth.AuthenticatedPrincipal
	request *http.Request
	op      entities.Permission
	id      string
	scope   core.ManagerScope
	owner   string
}

func managerActor(ctx echo.Context, op entities.Permission) (auth.AuthenticatedPrincipal, error) {
	req := ctx.Request()
	actor, ok := auth.AuthenticatedPrincipalFromContext(req.Context())
	_, worker := serviceauth.FromContext(req.Context())
	if !ok || worker || req.Context().Err() != nil || !slices.Contains(entities.SessionManagerPermissions(), op) || !actor.HasPermission(op) {
		return auth.AuthenticatedPrincipal{}, echo.NewHTTPError(http.StatusForbidden)
	}
	return actor, nil
}
func grantManager(ctx echo.Context, op entities.Permission, m *core.Manager) (managerGrant, error) {
	actor, err := managerActor(ctx, op)
	if err != nil {
		return managerGrant{}, err
	}
	if m == nil || (op != entities.PermissionSessionManagerList && m.ID != ctx.Param("id")) {
		return managerGrant{}, managerMissing()
	}
	p := actor.StorageIdentity()
	allowed := false
	switch m.Scope {
	case core.ManagerScopeUser:
		allowed = p.UserID != "" && p.UserID == m.OwnerID
	case core.ManagerScopeTeam:
		allowed = strings.TrimSpace(m.OwnerID) != "" && (p.Admin || slices.Contains(p.TeamIDs, m.OwnerID))
	case core.ManagerScopeSystem:
		allowed = p.Admin && m.OwnerID == ""
	}
	if op == entities.PermissionSessionManagerAdminLogs {
		allowed = m.Scope == core.ManagerScopeSystem && m.OwnerID == "" && actor.ManagerAdmin()
	}
	if !allowed {
		return managerGrant{}, managerMissing()
	}
	return managerGrant{actor, ctx.Request(), op, m.ID, m.Scope, m.OwnerID}, nil
}
func managerMissing() error {
	return echo.NewHTTPError(http.StatusNotFound, "session manager not found")
}
func (g managerGrant) matches(ctx echo.Context, op entities.Permission, m *core.Manager) bool {
	check, err := grantManager(ctx, op, m)
	return err == nil && g == check
}

type managerCommitter interface {
	CommitManager(context.Context, *core.Manager, *core.Manager) error
}

type enrollmentGrant struct {
	request  *http.Request
	id, hash string
}

func (g enrollmentGrant) matches(ctx echo.Context, before *core.Manager) bool {
	return g.request == ctx.Request() && g.request.Context().Err() == nil && g.id != "" && g.id == before.ID && g.hash != "" && g.hash == before.RegistrationTokenHash
}
func (c *SessionPoolController) commitManager(ctx echo.Context, grant managerGrant, op entities.Permission, before, next *core.Manager) error {
	if !grant.matches(ctx, op, before) {
		return managerMissing()
	}
	return persistManager(ctx, c.store, before, next)
}
func persistManager(ctx echo.Context, source core.Store, before, next *core.Manager) error {
	store, ok := source.(managerCommitter)
	if !ok {
		return echo.NewHTTPError(http.StatusServiceUnavailable)
	}
	if err := store.CommitManager(ctx.Request().Context(), before, next); err != nil {
		return sessionRunnerStoreError(err)
	}
	return nil
}
