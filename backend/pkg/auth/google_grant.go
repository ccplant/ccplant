package auth

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type GoogleOperation interface {
	GoogleList | GoogleRead | GoogleCreate | GoogleUpdate | GoogleSecretSet | GoogleSecretDelete | GoogleDelete | GoogleTest | GoogleListAvailable | GoogleIdentityList | GoogleIdentityLink | GoogleIdentityUnlink
	googlePermission() entities.Permission
}
type GoogleList struct{}

func (GoogleList) googlePermission() entities.Permission { return entities.PermissionGoogleList }

type GoogleRead struct{}

func (GoogleRead) googlePermission() entities.Permission { return entities.PermissionGoogleRead }

type GoogleCreate struct{}

func (GoogleCreate) googlePermission() entities.Permission { return entities.PermissionGoogleCreate }

type GoogleUpdate struct{}

func (GoogleUpdate) googlePermission() entities.Permission { return entities.PermissionGoogleUpdate }

type GoogleDelete struct{}

func (GoogleDelete) googlePermission() entities.Permission { return entities.PermissionGoogleDelete }

type GoogleSecretSet struct{}

func (GoogleSecretSet) googlePermission() entities.Permission {
	return entities.PermissionGoogleSecretSet
}

type GoogleSecretDelete struct{}

func (GoogleSecretDelete) googlePermission() entities.Permission {
	return entities.PermissionGoogleSecretDelete
}

type GoogleTest struct{}

func (GoogleTest) googlePermission() entities.Permission { return entities.PermissionGoogleTest }

type GoogleListAvailable struct{}

func (GoogleListAvailable) googlePermission() entities.Permission {
	return entities.PermissionGoogleListAvailable
}

type GoogleIdentityList struct{}

func (GoogleIdentityList) googlePermission() entities.Permission {
	return entities.PermissionGoogleIdentityList
}

type GoogleIdentityLink struct{}

func (GoogleIdentityLink) googlePermission() entities.Permission {
	return entities.PermissionGoogleIdentityLink
}

type GoogleIdentityUnlink struct{}

func (GoogleIdentityUnlink) googlePermission() entities.Permission {
	return entities.PermissionGoogleIdentityUnlink
}

// GoogleGrant is bound to one authenticated request and an immutable target.
// Mutation targets include the resource version read before the write.
type GoogleTarget struct{ Connection, Identity, Principal, Owner, Version string }
type GoogleGrant[Op GoogleOperation] struct {
	request *authenticatedIdentity
	target  GoogleTarget
	op      Op
}

func googleAllowed(ctx context.Context, p entities.Permission) (AuthenticatedPrincipal, bool) {
	a, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || a.snapshot.teamOnly || !a.HasPermission(p) {
		return a, false
	}
	switch entities.GoogleConnectionLegacyPermission(p) {
	case entities.PermissionAdmin:
		return a, a.snapshot.googleConnectionAdmin
	case entities.PermissionSessionCreate, entities.PermissionSessionRead:
		return a, true
	}
	return a, false
}
func AuthorizeGoogle[Op GoogleOperation](ctx context.Context, target GoogleTarget) (GoogleGrant[Op], bool) {
	var op Op
	a, ok := googleAllowed(ctx, op.googlePermission())
	if !ok {
		return GoogleGrant[Op]{}, false
	}
	switch op.googlePermission() {
	case entities.PermissionGoogleList, entities.PermissionGoogleListAvailable:
		ok = target == (GoogleTarget{})
	case entities.PermissionGoogleIdentityList:
		ok = target.Owner == a.snapshot.storage.ActorID && target.Principal != ""
	case entities.PermissionGoogleIdentityLink:
		ok = target.Owner == a.snapshot.storage.ActorID && target.Principal != "" && target.Connection != ""
	case entities.PermissionGoogleIdentityUnlink:
		ok = target.Owner == a.snapshot.storage.ActorID && target.Principal != "" && target.Identity != "" && target.Connection != ""
	default:
		ok = target.Connection != ""
	}
	if !ok {
		return GoogleGrant[Op]{}, false
	}
	return GoogleGrant[Op]{request: a.snapshot, target: target, op: op}, true
}
func (g GoogleGrant[Op]) Matches(ctx context.Context, target GoogleTarget) bool {
	a, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && g.request == a.snapshot && g.target == target && a.HasPermission(g.op.googlePermission())
}
func GoogleAllowed(ctx context.Context, p entities.Permission) bool {
	_, ok := googleAllowed(ctx, p)
	return ok
}
func RequireGoogleOperation(p entities.Permission) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			ctx := c.Request().Context()
			if _, ok := AuthenticatedPrincipalFromContext(ctx); !ok {
				return echo.NewHTTPError(http.StatusUnauthorized)
			}
			if _, ok := googleAllowed(ctx, p); !ok {
				return echo.NewHTTPError(http.StatusForbidden)
			}
			return next(c)
		}
	}
}
