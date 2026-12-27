package auth

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type UserFileOperation interface {
	UserFileCreate | UserFileRead | UserFileList | UserFileUpdate | UserFileDelete
	permission() entities.Permission
}
type UserFileCreate struct{}
type UserFileRead struct{}
type UserFileList struct{}
type UserFileUpdate struct{}
type UserFileDelete struct{}

func (UserFileCreate) permission() entities.Permission { return entities.PermissionUserFileCreate }
func (UserFileRead) permission() entities.Permission   { return entities.PermissionUserFileRead }
func (UserFileList) permission() entities.Permission   { return entities.PermissionUserFileList }
func (UserFileUpdate) permission() entities.Permission { return entities.PermissionUserFileUpdate }
func (UserFileDelete) permission() entities.Permission { return entities.PermissionUserFileDelete }

// UserFileGrant is specific to one request, personal namespace and operation.
// Administrator status and team membership never extend that namespace.
type UserFileGrant[Op UserFileOperation] struct {
	_         Op
	actor     AuthenticatedPrincipal
	owner, id string
}

func canAccessUserFiles(actor AuthenticatedPrincipal, owner string, permission entities.Permission) bool {
	return actor.HasPermission(permission) && !actor.snapshot.teamOnly &&
		authzscope.Allows(authzscope.UserScope(owner), authzscope.UserScope(actor.snapshot.storage.UserID))
}

func AuthorizeUserFile[Op UserFileOperation](ctx context.Context, owner, id string) (UserFileGrant[Op], bool) {
	var op Op
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	_, list := any(op).(UserFileList)
	if !ok || ctx.Err() != nil || (id == "") != list || !canAccessUserFiles(actor, owner, op.permission()) {
		return UserFileGrant[Op]{}, false
	}
	return UserFileGrant[Op]{actor: actor, owner: owner, id: id}, true
}

func (g UserFileGrant[Op]) Matches(ctx context.Context, owner, id string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == g.actor && owner == g.owner && id == g.id
}

func RequireUserFile[Op UserFileOperation](next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
		if !ok {
			return echo.NewHTTPError(http.StatusUnauthorized)
		}
		var op Op
		if !canAccessUserFiles(actor, actor.snapshot.storage.UserID, op.permission()) {
			return echo.NewHTTPError(http.StatusForbidden)
		}
		return next(c)
	}
}

// A claimed allocation selects a personal file owner independently of the
// credential source. The private pointer identifies this allocation attempt.
type userFileAllocationKey struct{}
type userFileAllocation struct{ session, owner string }
type UserFileUseGrant struct {
	actor          AuthenticatedPrincipal
	allocation     *userFileAllocation
	owner, session string
}

func AuthorizeUserFileUse(ctx context.Context, session string, req *entities.RunServerRequest) (UserFileUseGrant, bool) {
	if ctx.Err() != nil || session == "" || req == nil || req.OmitUserFiles || req.UserID == "" || (req.Scope != "" && req.Scope != entities.ScopeUser) {
		return UserFileUseGrant{}, false
	}
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	allocation, _ := ctx.Value(userFileAllocationKey{}).(*userFileAllocation)
	if allocation != nil {
		if allocation.session != session || allocation.owner != req.UserID {
			return UserFileUseGrant{}, false
		}
	} else if !ok || !canAccessUserFiles(actor, req.UserID, entities.PermissionUserFileUse) {
		return UserFileUseGrant{}, false
	}
	return UserFileUseGrant{actor, allocation, req.UserID, session}, true
}
func (g UserFileUseGrant) Matches(ctx context.Context, session, owner string) bool {
	actor, _ := AuthenticatedPrincipalFromContext(ctx)
	allocation, _ := ctx.Value(userFileAllocationKey{}).(*userFileAllocation)
	return ctx.Err() == nil && session != "" && owner != "" && session == g.session && owner == g.owner && actor == g.actor && allocation == g.allocation
}
