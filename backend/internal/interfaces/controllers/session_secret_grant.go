package controllers

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
)

const oneTimeBinding = "agentapi.proxy/session-secret-binding"

type secretTarget struct {
	Session, Owner, Scope, Team, Runtime string
	Generation, Started                  int64
}

func (t secretTarget) binding() string {
	raw, _ := json.Marshal(t)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type secretSnapshot struct {
	target secretTarget
	local  entities.Session
	route  *portrepos.SessionRoute
}

func (c *SessionSecretController) snapshot(ctx context.Context, id string) (secretSnapshot, error) {
	var s secretSnapshot
	if id == "" {
		return s, echo.NewHTTPError(http.StatusNotFound)
	}
	if c.routes != nil {
		get := c.routes.Get
		if fresh, ok := c.routes.(interface {
			GetFresh(context.Context, string) (*portrepos.SessionRoute, error)
		}); ok {
			get = fresh.GetFresh
		}
		r, err := get(ctx, id)
		if err != nil {
			return s, echo.NewHTTPError(http.StatusServiceUnavailable)
		}
		if r != nil {
			if r.SessionID != id {
				return s, echo.NewHTTPError(http.StatusForbidden)
			}
			s.route = r
			s.target = secretTarget{id, r.UserID, r.Scope, r.TeamID, r.RuntimeTokenHash, r.Generation, r.StartedAt.UnixNano()}
			return s, nil
		}
	}
	if c.manager != nil {
		if local := c.manager.GetSession(id); local != nil && local.ID() == id {
			s.local = local
			s.target = secretTarget{id, local.UserID(), string(local.Scope()), local.TeamID(), "local", 0, local.StartedAt().UnixNano()}
			return s, nil
		}
	}
	return s, echo.NewHTTPError(http.StatusNotFound)
}

type listSecrets struct{}
type createSecret struct{}
type reauthorizeSecret struct{}
type consumeSecret struct{}
type consumeNextSecret struct{}
type listSettingsSecrets struct{}
type getSettingsSecret struct{}

type humanSecretOp interface {
	listSecrets | createSecret | reauthorizeSecret
}
type runtimeSecretOp interface {
	consumeSecret | consumeNextSecret | listSettingsSecrets | getSettingsSecret
}

// The phantom operation prevents conversion between grants for different
// purposes. Recheck request identity and the stored generation before use.
type secretGrant[Op any] struct {
	allocationID string
	op           Op
	request      *http.Request
	actor        auth.AuthenticatedPrincipal
	target       secretTarget
	id, key      string
	credential   [32]byte
	refs         map[string]map[string]struct{}
}

func issueHuman[Op humanSecretOp](c *SessionSecretController, ctx echo.Context) (secretGrant[Op], error) {
	var g secretGrant[Op]
	var permission entities.Permission
	switch any(g.op).(type) {
	case listSecrets:
		permission = entities.PermissionOneTimeSecretList
	case createSecret:
		permission = entities.PermissionOneTimeSecretCreate
	case reauthorizeSecret:
		permission = entities.PermissionOneTimeSecretReauthorize
	}
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
	if !ok || !actor.HasPermission(permission) {
		return g, echo.NewHTTPError(http.StatusForbidden)
	}
	s, err := c.snapshot(ctx.Request().Context(), ctx.Param("sessionId"))
	if err != nil {
		return g, err
	}
	t := s.target
	if !actor.CanAccessSessionSecret(t.Owner, t.Scope, t.Team) {
		return g, echo.NewHTTPError(http.StatusForbidden)
	}
	g.request, g.actor, g.target, g.id = ctx.Request(), actor, t, ctx.Param("secretId")
	return g, nil
}

func issueRuntime[Op runtimeSecretOp](c *SessionSecretController, ctx echo.Context) (secretGrant[Op], bool) {
	var g secretGrant[Op]
	id := ctx.Param("sessionId")
	token, ok := strings.CutPrefix(ctx.Request().Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return g, false
	}
	s, err := c.snapshot(ctx.Request().Context(), id)
	if err != nil {
		return g, false
	}
	digest := sha256.Sum256([]byte(token))
	if r := s.route; r != nil {
		gen, err := strconv.ParseInt(ctx.QueryParam("generation"), 10, 64)
		if err != nil || gen <= 0 || gen != r.Generation || r.Transport != portrepos.SessionRouteTransportDirectRuntime || !sessionAllowsSecretAccess(r.Status) || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(r.RuntimeTokenHash)) != 1 {
			return g, false
		}
		if r.Pool != "" {
			if c.runners == nil {
				return g, false
			}
			a, err := c.runners.GetAllocation(ctx.Request().Context(), id)
			if err != nil || !a.CurrentRuntime(id, r.Pool, r.ManagerID, r.RemoteSessionID, r.RuntimeTokenHash, gen, c.now()) {
				return g, false
			}
			g.allocationID = a.AllocationID
		}
		g.refs = secretReferenceSet(r.AuthorizedSecretReferences, r.SettingsName, r.AuthorizedSecretIDs)
	} else {
		validator, ok := c.manager.(interface{ ValidateSessionControlToken(string, string) bool })
		if !ok || !validator.ValidateSessionControlToken(id, token) || !sessionAllowsSecretAccess(s.local.Status()) {
			return g, false
		}
		if provider, ok := s.local.(interface {
			Request() *entities.RunServerRequest
		}); ok {
			if req := provider.Request(); req != nil {
				name := req.UserID
				if req.SettingsTeamID != "" {
					name = req.SettingsTeamID
				} else if req.Scope == entities.ScopeTeam && req.TeamID != "" {
					name = req.TeamID
				}
				g.refs = secretReferenceSet(req.ProfileSecretReferences, name, req.ProfileSecretIDs)
			}
		}
	}
	g.request, g.target, g.credential, g.id, g.key = ctx.Request(), s.target, digest, ctx.Param("secretId"), ctx.QueryParam("key")
	return g, true
}

func (g secretGrant[Op]) matches(ctx echo.Context) bool {
	return g.request != nil && g.request == ctx.Request() && g.request.Context().Err() == nil && g.target.Session == ctx.Param("sessionId") && g.id == ctx.Param("secretId")
}

func humanCurrent[Op humanSecretOp](c *SessionSecretController, ctx echo.Context, g secretGrant[Op]) bool {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
	if !ok || actor != g.actor || !g.matches(ctx) {
		return false
	}
	s, err := c.snapshot(ctx.Request().Context(), g.target.Session)
	return err == nil && s.target == g.target
}

func runtimeCurrent[Op runtimeSecretOp](c *SessionSecretController, ctx echo.Context, g secretGrant[Op]) bool {
	if !g.matches(ctx) || g.key != ctx.QueryParam("key") {
		return false
	}
	now, ok := issueRuntime[Op](c, ctx)
	return ok && now.target == g.target && now.allocationID == g.allocationID && now.credential == g.credential && reflect.DeepEqual(now.refs, g.refs)
}

func (g secretGrant[Op]) owns(secret *corev1.Secret) bool {
	if secret == nil || secret.Labels[oneTimeSecretResourceLabel] != "true" || secret.Labels[oneTimeSecretSessionHash] != oneTimeSecretSessionLabel(g.target.Session) {
		return false
	}
	id := secret.Annotations[oneTimeSecretID]
	return id != "" && (g.id == "" || g.id == id) && secret.Name == oneTimeSecretName(g.target.Session, id) && secret.Annotations[oneTimeSecretSessionID] == g.target.Session && secret.Annotations[oneTimeBinding] == g.target.binding()
}

// oneTimeWrite binds the generated ID and deadline after input validation.
// Reauthorization also pins the consumed record read for this request.
type oneTimeWrite[Op interface {
	createSecret | reauthorizeSecret
}] struct {
	grant             secretGrant[Op]
	id, uid, revision string
	expires           time.Time
}

func (w oneTimeWrite[Op]) current(c *SessionSecretController, ctx echo.Context, s *corev1.Secret) bool {
	return humanCurrent(c, ctx, w.grant) && w.grant.owns(s) && s.Annotations[oneTimeSecretID] == w.id &&
		string(s.UID) == w.uid && s.ResourceVersion == w.revision && s.Annotations[oneTimeSecretConsumedAt] == "" &&
		s.Annotations[oneTimeSecretExpiresAt] == w.expires.Format(time.RFC3339Nano) && c.now().Before(w.expires)
}
