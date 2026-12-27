package auth

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// personalAPIKeyGrant binds an operation on the actor's own key to the
// authentication snapshot for one request.
type personalAPIKeyGrant struct {
	actor     AuthenticatedPrincipal
	owner     entities.UserID
	operation entities.Permission
}

func authorizePersonalAPIKey(ctx context.Context, operation entities.Permission) (personalAPIKeyGrant, bool) {
	switch operation {
	case entities.PermissionPersonalAPIKeyRead, entities.PermissionPersonalAPIKeyIssue, entities.PermissionPersonalAPIKeyRevoke:
	default:
		return personalAPIKeyGrant{}, false
	}
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	identity := actor.StorageIdentity()
	if !ok || ctx.Err() != nil || identity.UserID == "" || identity.ActorID != identity.UserID || !actor.HasPermission(operation) {
		return personalAPIKeyGrant{}, false
	}
	return personalAPIKeyGrant{actor: actor, owner: entities.UserID(identity.UserID), operation: operation}, true
}

func (grant personalAPIKeyGrant) ownerFor(ctx context.Context, operation entities.Permission) (entities.UserID, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return grant.owner, ok && ctx.Err() == nil && grant.actor == actor && grant.owner != "" && grant.operation == operation
}

type PersonalAPIKeyReadGrant struct{ personalAPIKeyGrant }
type PersonalAPIKeyIssueGrant struct{ personalAPIKeyGrant }
type PersonalAPIKeyRevokeGrant struct{ personalAPIKeyGrant }

func AuthorizePersonalAPIKeyRead(ctx context.Context) (PersonalAPIKeyReadGrant, bool) {
	grant, ok := authorizePersonalAPIKey(ctx, entities.PermissionPersonalAPIKeyRead)
	return PersonalAPIKeyReadGrant{grant}, ok
}

func AuthorizePersonalAPIKeyIssue(ctx context.Context) (PersonalAPIKeyIssueGrant, bool) {
	grant, ok := authorizePersonalAPIKey(ctx, entities.PermissionPersonalAPIKeyIssue)
	return PersonalAPIKeyIssueGrant{grant}, ok
}

func AuthorizePersonalAPIKeyRevoke(ctx context.Context) (PersonalAPIKeyRevokeGrant, bool) {
	grant, ok := authorizePersonalAPIKey(ctx, entities.PermissionPersonalAPIKeyRevoke)
	return PersonalAPIKeyRevokeGrant{grant}, ok
}

func (grant PersonalAPIKeyReadGrant) Owner(ctx context.Context) (entities.UserID, bool) {
	return grant.ownerFor(ctx, entities.PermissionPersonalAPIKeyRead)
}

func (grant PersonalAPIKeyIssueGrant) Owner(ctx context.Context) (entities.UserID, bool) {
	return grant.ownerFor(ctx, entities.PermissionPersonalAPIKeyIssue)
}

func (grant PersonalAPIKeyRevokeGrant) Owner(ctx context.Context) (entities.UserID, bool) {
	return grant.ownerFor(ctx, entities.PermissionPersonalAPIKeyRevoke)
}
