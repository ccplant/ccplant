package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// ShareController handles session sharing endpoints
type ShareController struct {
	sessionManagerProvider SessionManagerProvider
	shareRepo              repositories.ShareRepository
	sessionRouteRepo       repositories.SessionRouteRepository
	runtimeTunnel          ESMControlTunnel
}

// NewShareController creates a new ShareController instance
func NewShareController(
	sessionManagerProvider SessionManagerProvider,
	shareRepo repositories.ShareRepository,
) *ShareController {
	return &ShareController{
		sessionManagerProvider: sessionManagerProvider,
		shareRepo:              shareRepo,
	}
}

func (c *ShareController) SetSessionRuntimeRouting(repo repositories.SessionRouteRepository, tunnel ESMControlTunnel) {
	c.sessionRouteRepo = repo
	c.runtimeTunnel = tunnel
}

// getSessionManager returns the current session manager
func (c *ShareController) getSessionManager() repositories.SessionManager {
	return c.sessionManagerProvider.GetSessionManager()
}

// GetName returns the name of this handler for logging
func (c *ShareController) GetName() string {
	return "ShareController"
}

// sessionIdentity also resolves sessions allocated to an external manager.
func (c *ShareController) sessionIdentity(ctx echo.Context, allowSharedRoute bool) (owner, scope, team string, err error) {
	id := ctx.Param("sessionId")
	if session := c.getSessionManager().GetSession(id); session != nil && session.ID() == id {
		return session.UserID(), string(session.Scope()), session.TeamID(), nil
	}
	if c.sessionRouteRepo != nil {
		route, routeErr := c.sessionRouteRepo.Get(ctx.Request().Context(), id)
		if route == nil && routeErr == nil && allowSharedRoute {
			route, routeErr = getSharedSessionRoute(ctx, c.sessionRouteRepo, id)
		}
		if routeErr != nil {
			return "", "", "", echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to resolve session").SetInternal(routeErr)
		}
		if route != nil && route.SessionID == id && route.Status != "templated" && route.UserID != "" {
			return route.UserID, route.Scope, route.TeamID, nil
		}
	}
	return "", "", "", echo.NewHTTPError(http.StatusNotFound, "Session not found")
}

func (c *ShareController) settingsGrant(ctx echo.Context, permissions ...entities.Permission) (auth.ShareTarget, auth.ShareLookupGrant, error) {
	// Reject missing operation permissions before route visibility can reveal
	// whether a session exists. The target-specific grant is still required.
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
	if !ok || !slices.ContainsFunc(permissions, actor.HasPermission) {
		return auth.ShareTarget{}, auth.ShareLookupGrant{}, echo.NewHTTPError(http.StatusForbidden, "Sharing denied")
	}
	owner, scope, team, err := c.sessionIdentity(ctx, false)
	t := auth.ShareTarget{ID: ctx.Param("sessionId"), Owner: owner, Scope: scope, Team: team}
	if err != nil {
		return t, auth.ShareLookupGrant{}, err
	}
	for _, p := range permissions {
		if g, ok := auth.AuthorizeShareSettings(ctx.Request().Context(), t, p); ok {
			return t, g, nil
		}
	}
	return t, auth.ShareLookupGrant{}, echo.NewHTTPError(http.StatusForbidden, "Sharing denied")
}
func shareError(err error) error {
	if errors.Is(err, repositories.ErrShareNotFound) {
		return echo.NewHTTPError(http.StatusNotFound, "Share not found")
	}
	if errors.Is(err, repositories.ErrShareConflict) {
		return echo.NewHTTPError(http.StatusConflict, "Sharing changed")
	}
	return echo.NewHTTPError(http.StatusServiceUnavailable, "Sharing unavailable").SetInternal(err)
}

type sessionShareSettings struct {
	Mode   entities.SessionShareMode `json:"mode"`
	TeamID string                    `json:"team_id"`
}

func shareResponse(share *entities.SessionShare) map[string]interface{} {
	return map[string]interface{}{
		"session_id": share.SessionID(),
		"share_url":  "/sessions/" + url.PathEscape(share.SessionID()),
		"mode":       share.Mode,
		"team_id":    share.TeamID,
		"created_at": share.CreatedAt(),
		"expires_at": share.ExpiresAt(),
		"is_expired": share.IsExpired(),
		"has_share":  true,
	}
}

// CreateShare creates or replaces the sharing settings.
func (c *ShareController) CreateShare(ctx echo.Context) error {
	c.setCORSHeaders(ctx)
	target, lookup, err := c.settingsGrant(ctx, entities.PermissionShareCreate, entities.PermissionShareUpdate)
	if err != nil {
		return err
	}
	if c.sessionRouteRepo != nil {
		route, err := c.sessionRouteRepo.Get(ctx.Request().Context(), ctx.Param("sessionId"))
		if err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to verify session sharing policy").SetInternal(err)
		}
		if route != nil && route.WorkloadIdentityProfile != "" {
			return echo.NewHTTPError(http.StatusForbidden, "Workload identity sessions cannot be shared")
		}
	}
	var settings sessionShareSettings
	if err := ctx.Bind(&settings); err != nil || !settings.Mode.Valid() {
		return echo.NewHTTPError(http.StatusBadRequest, "Choose read_only or read_write")
	}
	user := auth.GetUserFromContext(ctx)
	if settings.TeamID != "" && !user.IsMemberOfTeam(settings.TeamID) {
		return echo.NewHTTPError(http.StatusForbidden, "Choose a team you belong to")
	}
	share := entities.NewSessionShare(ctx.Param("sessionId"), string(user.ID()))
	share.Mode, share.TeamID = settings.Mode, settings.TeamID
	request := ctx.Request().Context()
	old, err := c.shareRepo.FindForChange(request, target.ID, lookup)
	if err != nil && !errors.Is(err, repositories.ErrShareNotFound) {
		return shareError(err)
	}
	grant, ok := auth.AuthorizeShareWrite(request, target, old, share)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "Sharing denied")
	}
	if err := c.shareRepo.Save(request, share, grant); err != nil {
		return shareError(err)
	}
	return ctx.JSON(http.StatusOK, shareResponse(share))
}

func (c *ShareController) GetShare(ctx echo.Context) error {
	c.setCORSHeaders(ctx)
	target, lookup, err := c.settingsGrant(ctx, entities.PermissionShareRead)
	if err != nil {
		return err
	}
	share, err := c.shareRepo.FindBySessionID(ctx.Request().Context(), target.ID, lookup)
	if errors.Is(err, repositories.ErrShareNotFound) {
		return echo.NewHTTPError(http.StatusNotFound, "Share not found for this session")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to load sharing settings").SetInternal(err)
	}
	if share == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Share not found for this session")
	}
	return ctx.JSON(http.StatusOK, shareResponse(share))
}

func (c *ShareController) DeleteShare(ctx echo.Context) error {
	c.setCORSHeaders(ctx)
	target, lookup, err := c.settingsGrant(ctx, entities.PermissionShareRevoke)
	if err != nil {
		return err
	}
	request := ctx.Request().Context()
	current, err := c.shareRepo.FindForChange(request, target.ID, lookup)
	if err != nil {
		return shareError(err)
	}
	grant, ok := auth.AuthorizeShareRevoke(request, lookup, current)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "Sharing denied")
	}
	if err := c.shareRepo.Delete(request, target.ID, grant); err != nil {
		return shareError(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *ShareController) Access(ctx echo.Context) error {
	c.setCORSHeaders(ctx)
	ctx.Response().Header().Set("Cache-Control", "private, no-store")
	mode := c.sharedMode(ctx, ctx.Param("sessionId"))
	owner, scope, team, err := c.sessionIdentity(ctx, mode.Valid())
	if err != nil {
		return err
	}
	if authz := auth.GetAuthorizationContext(ctx); authz != nil && authz.CanAccessResource(owner, scope, team) {
		return ctx.JSON(http.StatusOK, map[string]string{"mode": "direct"})
	}
	if !mode.Valid() || !c.recheck(ctx, owner, scope, team) {
		return echo.NewHTTPError(http.StatusForbidden, "Session access denied")
	}
	return ctx.JSON(http.StatusOK, map[string]entities.SessionShareMode{"mode": mode})
}

func getSharedSessionRoute(ctx echo.Context, repo repositories.SessionRouteRepository, sessionID string) (*repositories.SessionRoute, error) {
	reader, ok := repo.(interface {
		GetSharedRoute(context.Context, string, auth.ShareRuntimeGrant) (*repositories.SessionRoute, error)
	})
	if !ok {
		return nil, nil
	}
	grant, ok := ctx.Get(runtimeGrantKey).(auth.ShareRuntimeGrant)
	if !ok {
		return nil, nil
	}
	route, err := reader.GetSharedRoute(ctx.Request().Context(), sessionID, grant)
	if route != nil && route.WorkloadIdentityProfile != "" {
		return nil, nil
	}
	return route, err
}

const runtimeGrantKey = "session_share_runtime_grant"

func (c *ShareController) sharedMode(ctx echo.Context, id string) entities.SessionShareMode {
	req := ctx.Request()
	lookup, ok := auth.AuthorizeShareView(req.Context(), id)
	if !ok {
		return ""
	}
	g, ok := c.shareRepo.Runtime(req, id, lookup)
	if !ok {
		return ""
	}
	if prior, present := ctx.Get(runtimeGrantKey).(auth.ShareRuntimeGrant); present && prior != g {
		return ""
	}
	ctx.Set(runtimeGrantKey, g)
	return g.Mode()
}

func (c *ShareController) recheck(ctx echo.Context, owner, scope, team string) bool {
	g, ok := ctx.Get(runtimeGrantKey).(auth.ShareRuntimeGrant)
	if !ok {
		return true
	}
	return g.TargetMatches(owner, scope, team) && c.sharedMode(ctx, ctx.Param("sessionId")).Valid()
}

// allowsRuntime limits grants to chat data and prompts on one exact session.
func (c *ShareController) allowsRuntime(ctx echo.Context, sessionID string) bool {
	req := ctx.Request()
	path, hasPrefix := strings.CutPrefix(req.URL.Path, "/"+sessionID)
	if !hasPrefix || req.Header.Get("Upgrade") != "" {
		return false
	}
	switch req.Method {
	case http.MethodGet:
		switch path {
		case "/status", "/messages", "/session":
			return c.sharedMode(ctx, sessionID).Valid()
		}
	case http.MethodPost:
		if (path != "/message" && path != "/rpc") || c.sharedMode(ctx, sessionID) != entities.ShareReadWrite {
			return false
		}
		body, err := io.ReadAll(http.MaxBytesReader(ctx.Response(), req.Body, 2<<20))
		if err != nil {
			return false
		}
		var payload map[string]json.RawMessage
		if json.Unmarshal(body, &payload) != nil {
			return false
		}
		if path == "/message" {
			if string(payload["type"]) != `"user"` {
				return false
			}
			payload = map[string]json.RawMessage{"type": payload["type"], "content": payload["content"]}
		} else {
			if string(payload["method"]) != `"session/prompt"` || string(payload["jsonrpc"]) != `"2.0"` {
				return false
			}
			payload = map[string]json.RawMessage{
				"method": payload["method"], "jsonrpc": payload["jsonrpc"],
				"id": payload["id"], "params": payload["params"],
			}
		}
		// Forward the validated object so the runtime sees exactly the fields
		// that were authorized, even if its JSON decoder handles aliases differently.
		body, err = json.Marshal(payload)
		if err != nil {
			return false
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		req.Header.Del("Content-Length")
		return c.sharedMode(ctx, sessionID) == entities.ShareReadWrite
	}
	return false
}

// RouteToSharedSession handles ANY /s/:shareToken/* to access shared session
func (c *ShareController) RouteToSharedSession(ctx echo.Context) error {
	shareToken := ctx.Param("shareToken")

	// Find share by token
	grant, ok := auth.AuthorizeLegacyShare(ctx.Request(), shareToken)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "Shared sessions are read-only")
	}
	share, err := c.shareRepo.FindByToken(ctx.Request(), shareToken, grant)
	if err != nil || share == nil || share.Mode != "" {
		return echo.NewHTTPError(http.StatusNotFound, "Invalid share token")
	}

	// Check if share is expired
	if share.IsExpired() {
		return echo.NewHTTPError(http.StatusGone, "Share link has expired")
	}

	// Get session
	session := c.getSessionManager().GetSession(share.SessionID())
	if session == nil || session.ID() != share.SessionID() || share.Token() != shareToken {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}

	valid := func() bool {
		current, err := c.shareRepo.FindByToken(ctx.Request(), shareToken, grant)
		return err == nil && current != nil && current.SessionID() == share.SessionID() && current.Token() == shareToken && current.Mode == "" && !current.IsExpired()
	}
	// Skip auth check for OPTIONS requests
	if ctx.Request().Method == http.MethodOptions {
		c.setCORSHeaders(ctx)
		return ctx.NoContent(http.StatusNoContent)
	}

	if c.sessionRouteRepo != nil {
		route, routeErr := c.sessionRouteRepo.Get(ctx.Request().Context(), share.SessionID())
		if routeErr != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Failed to resolve shared session runtime").SetInternal(routeErr)
		}
		if route != nil && (route.SessionID != share.SessionID() || route.WorkloadIdentityProfile != "") {
			return echo.ErrForbidden
		}
		if route != nil && route.Transport == repositories.SessionRouteTransportDirectRuntime {
			if c.runtimeTunnel == nil || !c.runtimeTunnel.IsConnected(ctx.Request().Context(), route.SessionID) {
				return echo.NewHTTPError(http.StatusServiceUnavailable, "Session runtime connection is unavailable")
			}
			body, readErr := io.ReadAll(ctx.Request().Body)
			if readErr != nil {
				return echo.NewHTTPError(http.StatusBadRequest, "Failed to read request body")
			}
			parts := strings.SplitN(ctx.Request().URL.Path, "/", 4)
			suffix := "/"
			if len(parts) >= 4 {
				suffix += parts[3]
			}
			target := &url.URL{Scheme: "http", Host: "session.local", Path: suffix, RawQuery: ctx.Request().URL.RawQuery}
			req, reqErr := http.NewRequestWithContext(ctx.Request().Context(), ctx.Request().Method, target.String(), bytes.NewReader(body))
			if reqErr != nil {
				return echo.NewHTTPError(http.StatusInternalServerError, "Failed to build shared runtime request")
			}
			req.Header = ctx.Request().Header.Clone()
			stripShareCredentials(req.Header)
			if !valid() {
				return echo.ErrForbidden
			}
			resp, tunnelErr := c.runtimeTunnel.Do(ctx.Request().Context(), route.SessionID, route.SessionID, route.RemoteSessionID, req)
			if tunnelErr != nil {
				return echo.NewHTTPError(http.StatusBadGateway, tunnelErr.Error())
			}
			defer func() { _ = resp.Body.Close() }()
			copyResponseHeaders(ctx.Response().Header(), resp.Header)
			c.setCORSHeaders(ctx)
			return streamTunnelResponse(ctx, resp)
		}
	}
	if manager, ok := c.getSessionManager().(interface{ RuntimeTrafficRequiresOutbound() bool }); ok && manager.RuntimeTrafficRequiresOutbound() {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Session outbound runtime connection is unavailable")
	}

	// Determine target URL using session address
	targetURL := fmt.Sprintf("http://%s", session.Addr())
	target, err := url.Parse(targetURL)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("Invalid target URL: %v", err))
	}

	req := ctx.Request()
	w := ctx.Response()

	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = time.Millisecond * 100

	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)

		// Remove /s/:shareToken from path before forwarding
		// Path format: /s/{shareToken}/{remaining_path}
		originalPath := req.URL.Path
		pathParts := strings.SplitN(originalPath, "/", 4)
		if len(pathParts) >= 4 {
			req.URL.Path = "/" + pathParts[3]
		} else {
			req.URL.Path = "/"
		}

		// Set forwarded headers
		originalHost := ctx.Request().Host
		if originalHost == "" {
			originalHost = ctx.Request().Header.Get("Host")
		}
		req.Header.Set("X-Forwarded-Host", originalHost)
		req.Header.Set("X-Forwarded-Proto", "http")
		if req.TLS != nil {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		// Add header to indicate this is a shared session access
		req.Header.Set("X-Shared-Session", "true")
		stripShareCredentials(req.Header)
	}

	originalModifyResponse := proxy.ModifyResponse
	proxy.ModifyResponse = func(resp *http.Response) error {
		// Set CORS headers
		resp.Header.Set("Access-Control-Allow-Origin", "*")
		resp.Header.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		resp.Header.Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Forwarded-For, X-Forwarded-Proto, X-Forwarded-Host, X-API-Key")
		resp.Header.Set("Access-Control-Allow-Credentials", "true")
		resp.Header.Set("Access-Control-Max-Age", "86400")

		// Handle SSE streams
		if resp.Header.Get("Content-Type") == "text/event-stream" {
			resp.Header.Set("Cache-Control", "no-cache")
			resp.Header.Set("Connection", "keep-alive")
			resp.Header.Del("Content-Length")
		}

		if originalModifyResponse != nil {
			return originalModifyResponse(resp)
		}
		return nil
	}

	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("Proxy error for shared session %s", share.SessionID())
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
	}

	if !valid() {
		return echo.ErrForbidden
	}
	proxy.ServeHTTP(w, req)
	return nil
}

// setCORSHeaders sets CORS headers for share endpoints
func (c *ShareController) setCORSHeaders(ctx echo.Context) {
	ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")
	ctx.Response().Header().Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, PATCH, POST, DELETE, OPTIONS")
	ctx.Response().Header().Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Forwarded-For, X-Forwarded-Proto, X-Forwarded-Host, X-API-Key")
	ctx.Response().Header().Set("Access-Control-Allow-Credentials", "true")
	ctx.Response().Header().Set("Access-Control-Max-Age", "86400")
}

func stripShareCredentials(h http.Header) {
	for _, k := range []string{"Authorization", "Cookie", "X-API-Key", "X-Share-Token"} {
		h.Del(k)
	}
}
