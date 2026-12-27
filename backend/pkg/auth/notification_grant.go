package auth

import (
	"context"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type NotificationOperation interface {
	NotificationSubscribe | NotificationListSubscriptions | NotificationUnsubscribe | NotificationWebhook | NotificationHistory | NotificationSend | NotificationConfigure | NotificationMarkRead
	permission() entities.Permission
}
type NotificationSubscribe struct{}

func (NotificationSubscribe) permission() entities.Permission {
	return entities.PermissionNotificationSubscribe
}

type NotificationListSubscriptions struct{}

func (NotificationListSubscriptions) permission() entities.Permission {
	return entities.PermissionNotificationListSubscriptions
}

type NotificationUnsubscribe struct{}

func (NotificationUnsubscribe) permission() entities.Permission {
	return entities.PermissionNotificationUnsubscribe
}

type NotificationWebhook struct{}

func (NotificationWebhook) permission() entities.Permission {
	return entities.PermissionNotificationWebhook
}

type NotificationHistory struct{}

func (NotificationHistory) permission() entities.Permission {
	return entities.PermissionNotificationHistory
}

type NotificationSend struct{}

func (NotificationSend) permission() entities.Permission { return entities.PermissionNotificationSend }

type NotificationConfigure struct{}

func (NotificationConfigure) permission() entities.Permission {
	return entities.PermissionNotificationConfigure
}

type NotificationMarkRead struct{}

func (NotificationMarkRead) permission() entities.Permission {
	return entities.PermissionNotificationMarkRead
}

type NotificationGrant[Op NotificationOperation] struct {
	_             Op
	actor         AuthenticatedPrincipal
	owner, target string
}

func AuthorizeNotification[Op NotificationOperation](ctx context.Context, owner, target string) (NotificationGrant[Op], bool) {
	var op Op
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || actor.snapshot.teamOnly || !actor.HasPermission(op.permission()) || owner == "" || owner == "." || owner == ".." || strings.ContainsAny(owner, "/\\") {
		return NotificationGrant[Op]{}, false
	}
	if !authzscope.Allows(SettingsScope(owner), authzscope.UserScope(owner)) {
		return NotificationGrant[Op]{}, false
	}
	id := actor.snapshot.storage
	sendAdmin := op.permission() == entities.PermissionNotificationSend && id.Admin && !actor.snapshot.tokenService
	if !sendAdmin && !authzscope.Allows(authzscope.UserScope(owner), authzscope.UserScope(id.UserID)) {
		return NotificationGrant[Op]{}, false
	}
	return NotificationGrant[Op]{actor: actor, owner: owner, target: target}, true
}
func (g NotificationGrant[Op]) Matches(ctx context.Context, owner, target string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && actor == g.actor && ctx.Err() == nil && owner == g.owner && target == g.target
}
func (g NotificationGrant[Op]) Issuer() string { return g.actor.StorageIdentity().ActorID }

// NotificationRouteGrant permits only the metadata lookup needed to resolve
// the recipient of a manual send. The delivery grant also binds the owner.
type NotificationRouteGrant struct {
	actor   AuthenticatedPrincipal
	session string
}

func AuthorizeNotificationRoute(ctx context.Context, session string) (NotificationRouteGrant, bool) {
	a, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || session == "" || strings.ContainsAny(session, "/\\") || a.snapshot.teamOnly || a.snapshot.tokenService || !a.snapshot.storage.Admin || !a.HasPermission(entities.PermissionNotificationSend) {
		return NotificationRouteGrant{}, false
	}
	return NotificationRouteGrant{a, session}, true
}
func (g NotificationRouteGrant) Matches(ctx context.Context, session string) bool {
	now, ok := AuthorizeNotificationRoute(ctx, session)
	return ok && now == g
}
