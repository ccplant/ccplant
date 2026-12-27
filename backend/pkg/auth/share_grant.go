package auth

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// ShareTarget is resolved from a trusted session or route, never the body.
type ShareTarget struct{ ID, Owner, Scope, Team string }
type ShareLookupGrant struct {
	actor      AuthenticatedPrincipal
	target     ShareTarget
	permission entities.Permission
}

func AuthorizeShareSettings(ctx context.Context, target ShareTarget, p entities.Permission) (ShareLookupGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || target.ID == "" || target.Owner == "" || !actor.HasPermission(p) {
		return ShareLookupGrant{}, false
	}
	switch p {
	case entities.PermissionShareRead, entities.PermissionShareCreate, entities.PermissionShareUpdate, entities.PermissionShareRevoke:
	default:
		return ShareLookupGrant{}, false
	}
	if target.Scope == "" {
		target.Scope = "user"
	}
	if (target.Scope != "user" || target.Team != "") && (target.Scope != "team" || target.Team == "") {
		return ShareLookupGrant{}, false
	}
	identity := actor.snapshot.storage
	if !identity.Admin && !authzscope.Allows(authzscope.UserScope(target.Owner), authzscope.UserScope(identity.ActorID)) {
		return ShareLookupGrant{}, false
	}
	if actor.snapshot.teamOnly && (target.Scope != "team" || !authzscope.AllowsTeamMembership(target.Team, identity.TeamIDs)) {
		return ShareLookupGrant{}, false
	}
	return ShareLookupGrant{actor, target, p}, true
}
func AuthorizeShareView(ctx context.Context, id string) (ShareLookupGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || id == "" || !actor.HasPermission(entities.PermissionShareView) {
		return ShareLookupGrant{}, false
	}
	return ShareLookupGrant{actor, ShareTarget{ID: id}, entities.PermissionShareView}, true
}
func (g ShareLookupGrant) Matches(ctx context.Context, id string, operation entities.Permission) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return operation == g.permission && ok && actor == g.actor && ctx.Err() == nil && id != "" && id == g.target.ID
}

type ShareWriteGrant struct {
	lookup                ShareLookupGrant
	previous, token, team string
	mode                  entities.SessionShareMode
	created, expires      time.Time
}

func AuthorizeShareWrite(ctx context.Context, t ShareTarget, old, next *entities.SessionShare) (ShareWriteGrant, bool) {
	op := entities.PermissionShareCreate
	var previous string
	if old != nil {
		if old.SessionID() != t.ID || old.Token() == "" {
			return ShareWriteGrant{}, false
		}
		previous = old.Token()
		op = entities.PermissionShareUpdate
	}
	g, ok := AuthorizeShareSettings(ctx, t, op)
	if !ok || next == nil || next.ExpiresAt() == nil || next.IsExpired() || next.SessionID() != t.ID || next.CreatedBy() != g.actor.snapshot.storage.ActorID || !next.Mode.Valid() || next.Token() == "" || next.Token() == previous {
		return ShareWriteGrant{}, false
	}
	if old != nil && !g.AllowsSettingsRow(old) {
		return ShareWriteGrant{}, false
	}
	if g.actor.snapshot.teamOnly && next.TeamID != t.Team {
		return ShareWriteGrant{}, false
	}
	if next.TeamID != "" && !authzscope.AllowsTeamMembership(next.TeamID, g.actor.snapshot.storage.TeamIDs) {
		return ShareWriteGrant{}, false
	}
	return ShareWriteGrant{g, previous, next.Token(), next.TeamID, next.Mode, next.CreatedAt(), *next.ExpiresAt()}, true
}
func (g ShareWriteGrant) Matches(ctx context.Context, s *entities.SessionShare, previous string) bool {
	op := entities.PermissionShareCreate
	if previous != "" {
		op = entities.PermissionShareUpdate
	}
	return s != nil && g.lookup.Matches(ctx, s.SessionID(), op) && previous == g.previous && g.token == s.Token() && s.CreatedBy() == g.lookup.actor.snapshot.storage.ActorID && g.team == s.TeamID && g.mode == s.Mode && g.created.Equal(s.CreatedAt()) && s.ExpiresAt() != nil && g.expires.Equal(*s.ExpiresAt()) && !s.IsExpired()
}
func (g ShareWriteGrant) Target() ShareTarget { return g.lookup.target }

type ShareRevokeGrant struct {
	lookup ShareLookupGrant
	token  string
}

func AuthorizeShareRevoke(ctx context.Context, g ShareLookupGrant, s *entities.SessionShare) (ShareRevokeGrant, bool) {
	if g.permission != entities.PermissionShareRevoke || s == nil || !g.Matches(ctx, s.SessionID(), entities.PermissionShareRevoke) || !g.AllowsSettingsRow(s) || s.Token() == "" {
		return ShareRevokeGrant{}, false
	}
	return ShareRevokeGrant{g, s.Token()}, true
}
func (g ShareRevokeGrant) Matches(ctx context.Context, id, token string) bool {
	return g.lookup.Matches(ctx, id, entities.PermissionShareRevoke) && g.token == token && token != ""
}

// ShareRuntimeGrant pins the observed link, including its mode and expiration,
// across body validation, route resolution and the final forwarding check.
type ShareRuntimeGrant struct {
	lookup                    ShareLookupGrant
	target                    ShareTarget
	token, team, method, path string
	mode                      entities.SessionShareMode
	expires                   time.Time
}

func (g ShareLookupGrant) Runtime(req *http.Request, s *entities.SessionShare) (ShareRuntimeGrant, bool) {
	if g.permission != entities.PermissionShareView || s == nil || !g.Matches(req.Context(), s.SessionID(), entities.PermissionShareView) || !s.Mode.Valid() || s.Token() == "" || s.IsExpired() || req.Header.Get("Upgrade") != "" {
		return ShareRuntimeGrant{}, false
	}
	if s.TeamID != "" && !authzscope.AllowsTeamMembership(s.TeamID, g.actor.snapshot.storage.TeamIDs) {
		return ShareRuntimeGrant{}, false
	}
	mode := s.Mode
	if !g.actor.HasPermission(entities.PermissionSharePrompt) {
		mode = entities.ShareReadOnly
	}
	id := s.SessionID()
	switch req.Method {
	case http.MethodGet:
		switch req.URL.Path {
		case "/sessions/" + id + "/access", "/" + id + "/status", "/" + id + "/messages", "/" + id + "/session":
		default:
			return ShareRuntimeGrant{}, false
		}
	case http.MethodPost:
		if mode != entities.ShareReadWrite || (req.URL.Path != "/"+id+"/message" && req.URL.Path != "/"+id+"/rpc") {
			return ShareRuntimeGrant{}, false
		}
	default:
		return ShareRuntimeGrant{}, false
	}
	out := ShareRuntimeGrant{target: ShareTarget{s.SessionID(), s.SessionOwner, s.SessionScope, s.SessionTeam}, lookup: g, token: s.Token(), team: s.TeamID, mode: mode, method: req.Method, path: req.URL.Path}
	if s.ExpiresAt() != nil {
		out.expires = *s.ExpiresAt()
	}
	return out, true
}
func (g ShareRuntimeGrant) Mode() entities.SessionShareMode { return g.mode }
func (g ShareRuntimeGrant) Matches(req *http.Request, s *entities.SessionShare) bool {
	current, ok := g.lookup.Runtime(req, s)
	return ok && current == g
}

// LegacyShareGrant uses the bearer link itself as the read-only credential.
type LegacyShareGrant struct {
	request             *http.Request
	token, method, path string
}

func AuthorizeLegacyShare(req *http.Request, token string) (LegacyShareGrant, bool) {
	if token == "" || req.Context().Err() != nil || req.Header.Get("Upgrade") != "" || !strings.HasPrefix(req.URL.Path, "/s/"+token+"/") {
		return LegacyShareGrant{}, false
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		return LegacyShareGrant{}, false
	}
	return LegacyShareGrant{req, token, req.Method, req.URL.Path}, true
}
func (g LegacyShareGrant) Matches(req *http.Request, token string) bool {
	current, ok := AuthorizeLegacyShare(req, token)
	return ok && current == g
}

func (g ShareRuntimeGrant) TargetMatches(owner, scope, team string) bool {
	if scope == "" {
		scope = "user"
	}
	return g.target.Owner == "" || (g.target.Owner == owner && g.target.Scope == scope && g.target.Team == team)
}

func (g ShareRuntimeGrant) AllowsRoute(ctx context.Context, id string) bool {
	return g.lookup.Matches(ctx, id, entities.PermissionShareView) && g.token != "" && (g.expires.IsZero() || time.Now().Before(g.expires))
}
func (g ShareLookupGrant) AllowsSettingsRow(s *entities.SessionShare) bool {
	return g.target.ID != "" && s != nil && s.SessionID() == g.target.ID && g.permission != entities.PermissionShareView &&
		(s.SessionOwner == "" || (g.target.Owner == s.SessionOwner && g.target.Scope == s.SessionScope && g.target.Team == s.SessionTeam)) &&
		(!g.actor.snapshot.teamOnly || s.TeamID == g.target.Team)
}
