package controllers

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

type triggerRolesKey struct{}
type admittedRoles struct {
	claims executiontoken.ExecutionClaims
	digest string
}

// TriggerProfileRolesAuthorized requires one-time admission and an exact
// match with the grants resolved for this session and owner.
func TriggerProfileRolesAuthorized(ctx context.Context, id, user string, req *entities.StartRequest) bool {
	grant, ok := ctx.Value(triggerRolesKey{}).(admittedRoles)
	x := grant.claims
	return ok && ctx.Err() == nil && x.SessionID == id && x.UserID == user && x.Scope == req.Scope && x.TeamID == req.TeamID &&
		grant.digest != "" && grant.digest == executiontoken.WebhookProfileRolesDigest(req.ResolvedSessionProfileID, req.ProfileAPITokenRoles, req.ProfileAuthorizedTeamIDs)
}
