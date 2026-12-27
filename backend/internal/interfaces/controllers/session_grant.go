package controllers

import (
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"net/http"
	"path"
	"strings"
)

type sessionTarget struct{ id, owner, scope, team string }
type sessionGrant struct {
	actor        auth.AuthenticatedPrincipal
	req          *http.Request
	op           entities.Permission
	target       sessionTarget
	method, path string
}

func grantSession(c echo.Context, op entities.Permission, t sessionTarget) (sessionGrant, bool) {
	req := c.Request()
	actor, ok := auth.AuthenticatedPrincipalFromContext(req.Context())
	if !ok || !entities.IsSessionOperation(op) || !actor.HasPermission(op) {
		return sessionGrant{}, false
	}
	az := auth.GetAuthorizationContext(c)
	if az == nil || az.User == nil || string(az.User.ID()) != actor.StorageIdentity().ActorID {
		return sessionGrant{}, false
	}
	if op == entities.PermissionSessionAdminDashboard || op == entities.PermissionSessionAdminUsage {
		if !actor.SessionAdministrator() {
			return sessionGrant{}, false
		}
	}
	if t.scope != "" || t.owner != "" || t.team != "" {
		if !actor.CanAccessSessionSecret(t.owner, t.scope, t.team) || t.scope != "team" && t.team != "" {
			return sessionGrant{}, false
		}
	} else if t.id != "" {
		return sessionGrant{}, false
	}
	g := sessionGrant{actor, req, op, t, req.Method, req.URL.RequestURI()}
	return g, g.matches(c, op, t)
}
func (g sessionGrant) matches(c echo.Context, op entities.Permission, t sessionTarget) bool {
	req := c.Request()
	actor, ok := auth.AuthenticatedPrincipalFromContext(req.Context())
	p, has := authzscope.FromContext(req.Context())
	service, internal := serviceauth.FromContext(req.Context())
	if internal {
		parent, valid := service.Parent()
		if !valid || parent.SessionID != t.id || c.Param("sessionId") != t.id || parent.Method != req.Method || parent.URI != req.URL.RequestURI() || parent.User != p.ActorID || parent.Team != t.team || parent.Team == "" && parent.User != t.owner {
			return false
		}
		allowed := req.Method == http.MethodPost && op == entities.PermissionSessionResume || req.Method == http.MethodDelete && op == entities.PermissionSessionTerminate
		if !allowed {
			return false
		}
	}
	return ok && has && p.ActorID == actor.StorageIdentity().ActorID && p.UserID == actor.StorageIdentity().UserID && req.Context().Err() == nil && g.req == req && g.method == req.Method && g.path == req.URL.RequestURI() && actor == g.actor && g.op == op && g.target == t && (c.Param("sessionId") == "" || c.Param("sessionId") == t.id)
}
func sessionAllowed(c echo.Context, op entities.Permission, id, owner, scope, team string) bool {
	if id == "" {
		return false
	}
	_, ok := grantSession(c, op, sessionTarget{id, owner, scope, team})
	return ok
}
func sessionCollection(c echo.Context, op entities.Permission) bool {
	_, ok := grantSession(c, op, sessionTarget{})
	return ok
}
func sessionUsageAllowed(c echo.Context, op entities.Permission) bool {
	az := auth.GetAuthorizationContext(c)
	if az == nil {
		return false
	}
	t := sessionTarget{owner: az.PersonalScope.UserID, scope: "user", id: c.QueryParam("session_id")}
	if team := c.QueryParam("team_id"); team != "" {
		t.owner = ""
		t.scope = "team"
		t.team = team
	}
	_, ok := grantSession(c, op, t)
	return ok
}

func runtimeOperation(ctx echo.Context) entities.Permission {
	r := ctx.Request()
	suffix, ok := strings.CutPrefix(r.URL.Path, "/"+ctx.Param("sessionId")+"/")
	if !ok || suffix == "" || path.Clean(suffix) != suffix || strings.ContainsAny(suffix, "\\%") || strings.HasPrefix(suffix, ".") || strings.HasPrefix(suffix, "internal/") || strings.Contains(strings.ToLower(r.URL.RawPath), "%2f") {
		return ""
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch suffix {
		case "status":
			return entities.PermissionSessionStatus
		case "messages", "session":
			return entities.PermissionSessionMessages
		case "events":
			return entities.PermissionSessionEvents
		case "export":
			return entities.PermissionSessionExport
		}
		if strings.HasPrefix(suffix, "export/") {
			return entities.PermissionSessionExport
		}
		return entities.PermissionSessionRuntimeRead
	}
	if r.Method == http.MethodPost && suffix == "message" {
		return entities.PermissionSessionSendMessage
	}
	return entities.PermissionSessionRuntimeOperate
}

type workerSessionGrant struct {
	principal   serviceauth.Principal
	req         *http.Request
	op, id      string
	reconciler  bool
	relay       bool
	method, uri string
}

func grantWorker(c echo.Context, kind serviceauth.Kind, op string) (workerSessionGrant, bool) {
	switch op {
	case "ValidateSlackRelay", "SlackListSessions", "SlackListAttachableSessions", "SlackAttachSession", "SlackCreateSession", "SlackSendMessage", "SlackStopAgent":
		if kind != serviceauth.SlackWorker {
			return workerSessionGrant{}, false
		}
	case "ListSessions", "DeleteSession", "ExecuteSessionTTLDeletions":
		if kind != serviceauth.Worker {
			return workerSessionGrant{}, false
		}
	default:
		return workerSessionGrant{}, false
	}
	p, ok := serviceauth.FromContext(c.Request().Context())
	if !ok || p.Kind() != kind {
		return workerSessionGrant{}, false
	}
	g := workerSessionGrant{method: c.Request().Method, uri: c.Request().URL.RequestURI(), principal: p, req: c.Request(), op: op, id: c.Param("sessionId")}
	c.Set(workerAuthorizedDeleteContextKey, g)
	return g, g.matches(c, op)
}
func (g workerSessionGrant) matches(c echo.Context, op string) bool {
	return g.req != nil && g.req == c.Request() && g.req.Context().Err() == nil && g.id == c.Param("sessionId") && g.op == op && (g.method == g.req.Method && g.uri == g.req.URL.RequestURI() && g.principal.Matches(g.req.Context()) || g.reconciler && op == "DeleteSession")
}
func workerDeleteAllowed(c echo.Context) bool {
	if ttl, ok := c.Get(workerAuthorizedDeleteContextKey).(ttlDeleteGrant); ok {
		return ttl.current(c)
	}
	g, ok := c.Get(workerAuthorizedDeleteContextKey).(workerSessionGrant)
	return ok && g.id != "" && g.reconciler && g.matches(c, "DeleteSession")
}
