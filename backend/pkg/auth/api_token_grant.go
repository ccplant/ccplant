package auth

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

var ErrAPITokenDenied = errors.New("api token access denied")

// APITokenGrant binds an operation to a request, collection or exact token ID.
// Admin endpoints always specify a personal target, even for an admin caller.
type APITokenGrant struct {
	actor    AuthenticatedPrincipal
	op       entities.Permission
	owner    entities.UserID
	team, id string
}

func GrantAPIToken(ctx context.Context, op entities.Permission, owner entities.UserID, team, id string) (APITokenGrant, error) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if ctx.Err() != nil || !ok || !actor.HasPermission(op) {
		return APITokenGrant{}, ErrAPITokenDenied
	}
	s := actor.snapshot
	p := s.storage
	personal := team == "" && owner != ""
	switch op {
	case entities.PermissionLocalUserTokenCreate, entities.PermissionLocalUserTokenList, entities.PermissionLocalUserTokenDelete:
		if !personal || !p.Admin || s.tokenService || s.sessionTeamCapability || (op == entities.PermissionLocalUserTokenDelete) != (id != "") {
			return APITokenGrant{}, ErrAPITokenDenied
		}
	case entities.PermissionAPITokenIssue, entities.PermissionAPITokenList:
		if id != "" || s.sessionTeamCapability && op == entities.PermissionAPITokenIssue {
			return APITokenGrant{}, ErrAPITokenDenied
		}
		if personal {
			if s.tokenService || s.sessionTeamCapability || string(owner) != p.ActorID {
				return APITokenGrant{}, ErrAPITokenDenied
			}
		} else if team == "" || owner != "" || !actor.tokenTeamAccess(team) {
			return APITokenGrant{}, ErrAPITokenDenied
		}
	case entities.PermissionAPITokenRead, entities.PermissionAPITokenRevoke:
		if id == "" || owner != "" || team != "" {
			return APITokenGrant{}, ErrAPITokenDenied
		}
	default:
		return APITokenGrant{}, ErrAPITokenDenied
	}
	return APITokenGrant{actor, op, owner, team, id}, nil
}

func (a AuthenticatedPrincipal) tokenTeamAccess(team string) bool {
	p := a.snapshot.storage
	return team != "" && ((p.Admin && !a.snapshot.tokenService && !a.snapshot.sessionTeamCapability) || authzscope.AllowsTeamMembership(team, p.TeamIDs))
}

func (g APITokenGrant) Valid(ctx context.Context, op entities.Permission) bool {
	current, err := GrantAPIToken(ctx, op, g.owner, g.team, g.id)
	return err == nil && current == g
}

func (g APITokenGrant) Allows(ctx context.Context, op entities.Permission, t *entities.APIToken) bool {
	if t == nil || t.ID() == "" || !g.Valid(ctx, op) || g.id != "" && t.ID() != g.id {
		return false
	}
	s := g.actor.snapshot
	actor := entities.UserID(s.storage.ActorID)
	personal := t.Scope() == entities.APITokenScopeUser && t.TeamID() == "" && t.UserID() != ""
	team := t.Scope() == entities.APITokenScopeTeam && t.TeamID() != ""
	if op == entities.PermissionAPITokenRead || op == entities.PermissionAPITokenRevoke {
		if personal {
			return !s.tokenService && !s.sessionTeamCapability && t.UserID() == actor
		}
		if !team || !g.actor.tokenTeamAccess(t.TeamID()) {
			return false
		}
		return op == entities.PermissionAPITokenRead || t.CreatedBy() == actor || s.storage.Admin && !s.tokenService && !s.sessionTeamCapability
	}
	matchesScope := personal && t.UserID() == g.owner || team && t.TeamID() == g.team
	if !matchesScope {
		return false
	}
	if op == entities.PermissionAPITokenIssue || op == entities.PermissionLocalUserTokenCreate {
		if t.CreatedBy() != actor || team && t.UserID() != ServiceAccountTokenUserID(t.TeamID()) {
			return false
		}
		for _, p := range t.Permissions() {
			if !g.actor.CanDelegateTokenPermission(p) {
				return false
			}
		}
		return len(t.Permissions()) > 0
	}
	return true
}

func ServiceAccountTokenUserID(team string) entities.UserID {
	return entities.UserID("sa-" + strings.ReplaceAll(team, "/", "-"))
}

// Filter checks the full stored scope even when sanitized index labels collide.
func (g APITokenGrant) Filter(ctx context.Context, op entities.Permission, tokens []*entities.APIToken) ([]*entities.APIToken, error) {
	if (op != entities.PermissionAPITokenList && op != entities.PermissionLocalUserTokenList) || !g.Valid(ctx, op) {
		return nil, ErrAPITokenDenied
	}
	return slices.DeleteFunc(slices.Clone(tokens), func(t *entities.APIToken) bool { return !g.Allows(ctx, op, t) }), nil
}

type APITokenRevocation struct {
	grant    APITokenGrant
	token    *entities.APIToken
	revision string
}

func (g APITokenGrant) Revoke(ctx context.Context, t *entities.APIToken) (APITokenRevocation, bool) {
	if (g.op != entities.PermissionAPITokenRevoke && g.op != entities.PermissionLocalUserTokenDelete) || !g.Allows(ctx, g.op, t) {
		return APITokenRevocation{}, false
	}
	return APITokenRevocation{g, t, t.Revision()}, true
}
func (r APITokenRevocation) Matches(ctx context.Context, t *entities.APIToken) bool {
	return r.token != nil && r.grant.Allows(ctx, r.grant.op, t) && r.revision == t.Revision() && r.token.Secret() == t.Secret() && r.token.UserID() == t.UserID() && r.token.Scope() == t.Scope() && r.token.TeamID() == t.TeamID() && r.token.CreatedBy() == t.CreatedBy()
}

// CanDelegateTokenPermission checks the same snapshot for defaults and explicit requests.
func (a AuthenticatedPrincipal) CanDelegateTokenPermission(p entities.Permission) bool {
	return a.snapshot != nil && a.snapshot.tokenDelegation != nil && a.snapshot.tokenDelegation(p)
}
