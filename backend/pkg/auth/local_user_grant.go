package auth

import (
	"context"
	"slices"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type LocalUserCreate struct{ User entities.LocalUser }
type LocalUserList struct{}
type LocalUserRead struct{}
type LocalUserDelete struct{}
type LocalUserUpdate struct {
	DisplayName, Email       string
	SetDisplayName, SetEmail bool
	Expected                 string
}
type LocalUserTransition struct {
	From, To entities.UserStatus
	Expected string
}
type LocalUserTokenCreate struct {
	Name, ExpiresIn string
	Permissions     []entities.Permission
}
type LocalUserTokenList struct{}
type LocalUserTokenDelete struct{ TokenID string }

type localUserOperation interface {
	LocalUserCreate | LocalUserList | LocalUserRead | LocalUserDelete | LocalUserUpdate | LocalUserTransition | LocalUserTokenCreate | LocalUserTokenList | LocalUserTokenDelete
}

// LocalUserGrant carries a value copy of the command. The repository receives
// no separate mutable payload that could override the authorized operation.
type LocalUserGrant[Op localUserOperation] struct {
	actor   AuthenticatedPrincipal
	id      entities.UserID
	command Op
}

func (g LocalUserGrant[Op]) Command(ctx context.Context) (entities.UserID, Op, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if op, yes := any(g.command).(LocalUserTokenCreate); yes {
		op.Permissions = slices.Clone(op.Permissions)
		g.command = any(op).(Op)
	}
	return g.id, g.command, ok && ctx.Err() == nil && actor == g.actor
}

func AuthorizeLocalUser[Op localUserOperation](ctx context.Context, id entities.UserID, command Op) (LocalUserGrant[Op], bool) {
	var zero LocalUserGrant[Op]
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || actor.snapshot.teamOnly || !actor.snapshot.storage.Admin {
		return zero, false
	}
	var permission entities.Permission
	switch op := any(command).(type) {
	case LocalUserList:
		if id != "" {
			return zero, false
		}
		permission = entities.PermissionLocalUserList
	case LocalUserCreate:
		if op.User.ID != id || string(op.User.CreatedBy) != actor.snapshot.storage.ActorID || op.User.Status != entities.UserStatusActive || op.User.Validate() != nil {
			return zero, false
		}
		permission = entities.PermissionLocalUserCreate
	case LocalUserRead:
		permission = entities.PermissionLocalUserRead
	case LocalUserDelete:
		permission = entities.PermissionLocalUserDelete
	case LocalUserUpdate:
		if !op.SetDisplayName && !op.SetEmail {
			return zero, false
		}
		permission = entities.PermissionLocalUserUpdate
	case LocalUserTransition:
		switch {
		case op.From == entities.UserStatusActive && op.To == entities.UserStatusSuspended:
			permission = entities.PermissionLocalUserSuspend
		case op.From == entities.UserStatusSuspended && op.To == entities.UserStatusActive:
			permission = entities.PermissionLocalUserResume
		case (op.From == entities.UserStatusActive || op.From == entities.UserStatusSuspended) && op.To == entities.UserStatusInactive:
			permission = entities.PermissionLocalUserDeactivate
		default:
			return zero, false
		}
	case LocalUserTokenCreate:
		start := slices.Contains(op.Permissions, entities.PermissionSessionStart)
		configure := slices.Contains(op.Permissions, entities.PermissionNotificationConfigure)
		for _, p := range op.Permissions {
			local := slices.Contains(entities.LocalUserPermissions(), p)
			session := entities.IsSessionOperation(p) || start && (p == entities.PermissionSessionPoolUse || p == entities.PermissionProfileRead || p == entities.PermissionCredentialsUse)
			notification := configure && p == entities.PermissionSettingsWrite || slices.Contains(entities.NotificationPermissions(), p)
			google := entities.GoogleConnectionLegacyPermission(p) != "" && GoogleAllowed(ctx, p)
			if (!local && !session && !notification && !google && !slices.Contains(entities.MembershipPermissions(), p)) || !actor.HasPermission(p) {
				return zero, false
			}
		}
		op.Permissions = slices.Clone(op.Permissions)
		command = any(op).(Op)
		permission = entities.PermissionLocalUserTokenCreate
	case LocalUserTokenList:
		permission = entities.PermissionLocalUserTokenList
	case LocalUserTokenDelete:
		if op.TokenID == "" {
			return zero, false
		}
		permission = entities.PermissionLocalUserTokenDelete
	}
	if (id == "" && permission != entities.PermissionLocalUserList) || !actor.HasPermission(permission) {
		return zero, false
	}
	return LocalUserGrant[Op]{actor, id, command}, true
}
