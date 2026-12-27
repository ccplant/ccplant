package addon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

// readGrant is issued for one route and request. Scope is always obtained
// from the authenticated snapshot, never from a caller-provided team list.
type readGrant struct {
	actor    auth.AuthenticatedPrincipal
	op       entities.Permission
	id, team string
}

func authorize(ctx context.Context, op entities.Permission, id, team string) (readGrant, error) {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok {
		return readGrant{}, echo.NewHTTPError(http.StatusUnauthorized)
	}
	g := readGrant{actor: actor, op: op, id: id, team: team}
	if !g.allows(ctx, op) || team != "" && !g.member(team) {
		return readGrant{}, echo.NewHTTPError(http.StatusForbidden)
	}
	return g, nil
}
func (g readGrant) allows(ctx context.Context, ops ...entities.Permission) bool {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == g.actor && slices.Contains(ops, g.op) && slices.Contains(entities.AddonPermissions(), g.op) && actor.HasPermission(g.op)
}
func (g readGrant) member(team string) bool {
	return (g.team == "" || g.team == team) && authzscope.AllowsTeamMembership(team, g.actor.StorageIdentity().TeamIDs)
}
func (g readGrant) teams() []string {
	if g.team != "" {
		return []string{g.team}
	}
	return g.actor.StorageIdentity().TeamIDs
}
func RequireOperation(op entities.Permission) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if _, err := authorize(c.Request().Context(), op, "", ""); err != nil {
				return err
			}
			return next(c)
		}
	}
}

type approvalGrant struct {
	readGrant
	origin, digest string
}

func (g readGrant) approve(ctx context.Context, resolver ManifestResolver, origin, digest string) (*AddonManifest, approvalGrant, error) {
	team := g.allows(ctx, entities.PermissionTeamAddonCreate, entities.PermissionTeamAddonUpdate) && g.member(g.team) && g.actor.HasPermission(entities.PermissionTeamAddonApprove)
	system := g.allows(ctx, entities.PermissionSystemAddonCreate, entities.PermissionSystemAddonUpdate) && g.actor.HasPermission(entities.PermissionSystemAddonApprove)
	if !team && !system {
		return nil, approvalGrant{}, echo.NewHTTPError(http.StatusForbidden)
	}
	m, err := approveManifest(ctx, resolver, origin, digest)
	if err != nil {
		return nil, approvalGrant{}, err
	}
	return m, approvalGrant{g, origin, m.Digest}, nil
}

type createOp struct{}
type updateOp struct{}
type deleteOp struct{}
type mutationOp interface{ createOp | updateOp | deleteOp }
type mutationGrant[Op mutationOp] struct {
	approvalGrant
	version   int64
	payload   [sha256.Size]byte
	operation Op
}
type registration interface{ *TeamAddon | *SystemAddon }

func bind[Op mutationOp, T registration](g approvalGrant, addon T, version int64) mutationGrant[Op] {
	data, _ := json.Marshal(addon)
	return mutationGrant[Op]{approvalGrant: g, version: version, payload: sha256.Sum256(data)}
}

func (g mutationGrant[Op]) matches(ctx context.Context, value any) bool {
	var id, team, origin, digest string
	var version int64
	var create, update, del entities.Permission
	switch a := value.(type) {
	case *TeamAddon:
		if a == nil || !g.member(a.TeamID) {
			return false
		}
		id, team, origin, version = a.ID, a.TeamID, a.UIOrigin, a.version
		digest = config.AddonPermissionDigest(a.Capabilities, a.TagPolicy)
		if digest != a.ManifestDigest {
			digest = ""
		}
		create, update, del = entities.PermissionTeamAddonCreate, entities.PermissionTeamAddonUpdate, entities.PermissionTeamAddonDelete
	case *SystemAddon:
		if a == nil {
			return false
		}
		id, origin, version = a.Name, a.UIOrigin, a.version
		digest = config.AddonPermissionDigest(a.Capabilities, a.TagPolicy)
		if digest != a.ManifestDigest {
			digest = ""
		}
		create, update, del = entities.PermissionSystemAddonCreate, entities.PermissionSystemAddonUpdate, entities.PermissionSystemAddonDelete
	default:
		return false
	}
	raw, err := json.Marshal(value)
	if err != nil || g.payload != sha256.Sum256(raw) || id == "" || g.id != id || g.team != team || g.version != version {
		return false
	}
	switch any(g.operation).(type) {
	case deleteOp:
		return version > 0 && g.allows(ctx, del)
	case createOp:
		if version != 0 || !g.allows(ctx, create) {
			return false
		}
	case updateOp:
		if version <= 0 || !g.allows(ctx, update) {
			return false
		}
	}
	approve := entities.PermissionSystemAddonApprove
	if team != "" {
		approve = entities.PermissionTeamAddonApprove
	}
	if !g.actor.HasPermission(approve) {
		return false
	}
	return origin == g.origin && digest != "" && g.digest == digest
}
