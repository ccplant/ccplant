package controllers

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
	"golang.org/x/crypto/nacl/box"
)

const (
	acpProtocolVersion  = "2025-01-15"
	acpSessionListLimit = 20
)

// ACPController handles ACP (Agent Client Protocol) JSON-RPC 2.0 endpoints.
// POST /acp  – JSON-RPC request/response
// GET  /acp/sse – SSE stream of session/update notifications
type ACPController struct {
	sessionManagerProvider SessionManagerProvider
	sessionCreator         SessionCreator
	sessionRouteRepo       portrepos.SessionRouteRepository
	esmControlTunnel       ESMControlTunnel
	// bridgeSessionCache maps proxy session ID → bridge-internal session ID.
	// Populated on first use to avoid fetching GET /session on every RPC call.
	bridgeSessionCache sync.Map
	indexSubscriptions acpIndexSubscriptions
}

func (c *ACPController) SetESMControlTunnel(tunnel ESMControlTunnel) {
	c.esmControlTunnel = tunnel
}

// NewACPController creates a new ACPController.
func NewACPController(
	sessionManagerProvider SessionManagerProvider,
	sessionCreator SessionCreator,
	sessionRouteRepos ...portrepos.SessionRouteRepository,
) *ACPController {
	var sessionRouteRepo portrepos.SessionRouteRepository
	if len(sessionRouteRepos) > 0 {
		sessionRouteRepo = sessionRouteRepos[0]
	}
	return &ACPController{
		sessionManagerProvider: sessionManagerProvider,
		sessionCreator:         sessionCreator,
		sessionRouteRepo:       sessionRouteRepo,
	}
}

// ----------------------------------------------------------------------------
// Wire types
// ----------------------------------------------------------------------------

type acpRequest struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
}

type acpResponse struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Result  interface{}      `json:"result,omitempty"`
	Error   *acpRPCError     `json:"error,omitempty"`
}

type acpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func acpSuccessResp(id *json.RawMessage, result interface{}) acpResponse {
	return acpResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func acpErrResp(id *json.RawMessage, code int, message string) acpResponse {
	return acpResponse{JSONRPC: "2.0", ID: id, Error: &acpRPCError{Code: code, Message: message}}
}

// ----------------------------------------------------------------------------
// HandleRPC – POST /acp
// ----------------------------------------------------------------------------

// HandleRPC handles POST /acp (JSON-RPC 2.0).
func (c *ACPController) HandleRPC(ctx echo.Context) error {
	var req acpRequest
	if err := ctx.Bind(&req); err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(nil, -32700, "Parse error"))
	}
	if req.JSONRPC != "2.0" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32600, "Invalid Request: jsonrpc must be \"2.0\""))
	}

	// JSON-RPC result (no method field) — route to session bridge via Acp-Session-Id header.
	if req.Method == "" {
		return c.proxyResultToBridge(ctx, req)
	}

	switch req.Method {

	case "initialize":
		if !sessionCollection(ctx, entities.PermissionSessionACPInitialize) {
			return echo.ErrForbidden
		}
		return c.handleInitialize(ctx, req)
	case "session/new":
		return c.handleSessionNew(ctx, req)
	case "session/list":
		return c.handleSessionList(ctx, req)
	case "_session/batch_get":
		if !sessionCollection(ctx, entities.PermissionSessionACPList) {
			return echo.ErrForbidden
		}
		return c.handleIndexBatchGet(ctx, req)
	case "_session/rename", "_session/archive", "_session/unarchive":
		if !sessionCollection(ctx, entities.PermissionSessionAnnotate) {
			return echo.ErrForbidden
		}
		return c.handleIndexMutation(ctx, req)
	case "_session/list/subscribe", "_session/list/unsubscribe":
		if !sessionCollection(ctx, entities.PermissionSessionACPList) {
			return echo.ErrForbidden
		}
		return c.handleIndexSubscription(ctx, req)
	case "session/close":
		return c.handleSessionClose(ctx, req)
	case "session/resume":
		return c.handleSessionResume(ctx, req)
	case "session/load":
		return c.handleSessionLoad(ctx, req)
	case "_ccplant/gateway_auth/start", "_ccplant/gateway_auth/status", "_ccplant/gateway_auth/complete", "_ccplant/gateway_auth/cancel":
		ctx.Response().Header().Set("Cache-Control", "no-store")
		return c.proxyToBridge(ctx, req)
	case "session/prompt", "session/cancel", "session/set_config_option", "_session/async_task/stop", "_session/subagent/cancel", "_session/rewind":
		return c.proxyToBridge(ctx, req)
	default:
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32601, "Method not found: "+req.Method))
	}
}

// ----------------------------------------------------------------------------
// initialize
// ----------------------------------------------------------------------------

func (c *ACPController) handleInitialize(ctx echo.Context, req acpRequest) error {
	result := map[string]interface{}{
		"protocolVersion": acpProtocolVersion,
		"capabilities": map[string]interface{}{
			"sessionCapabilities": map[string]bool{
				"list":        true,
				"close":       true,
				"resume":      true,
				"loadSession": true,
			},
		},
		"serverInfo": map[string]string{
			"name": "agentapi-proxy",
		},
	}
	var params acpIndexParams
	if json.Unmarshal(req.Params, &params) == nil && slices.Contains(params.Meta.JetBrains.AIR.Capabilities, "sessionIndex") {
		result["_meta"] = acpIndexMeta(map[string]any{"version": 1, "capabilities": []string{"sessionIndex", "sessionBatchGet", "sessionArchive", "sessionRename", "sessionListSubscribe"}})
	}
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, result))
}

// ----------------------------------------------------------------------------
// session/new
// ----------------------------------------------------------------------------

type sessionNewParams struct {
	Cwd        string      `json:"cwd"`
	McpServers interface{} `json:"mcpServers"`
	Meta       struct {
		Tags   map[string]string `json:"tags"`
		Params struct {
			Message   string `json:"message"`
			AgentType string `json:"agentType"`
			Model     string `json:"model"`
			Pool      string `json:"pool"`
		} `json:"params"`
	} `json:"_meta"`
}

func (c *ACPController) handleSessionNew(ctx echo.Context, req acpRequest) error {
	var params sessionNewParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid params: "+err.Error()))
		}
	}
	if params.Cwd == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "cwd is required"))
	}

	if !sessionCollection(ctx, entities.PermissionSessionACPNew) {
		return echo.ErrForbidden
	}
	authzCtx := auth.GetAuthorizationContext(ctx)
	userID := authzCtx.PersonalScope.UserID
	userRole := "user"
	if authzCtx.User != nil && len(authzCtx.User.Roles()) > 0 {
		userRole = string(authzCtx.User.Roles()[0])
	}
	teams := authzCtx.TeamScope.Teams

	tags := make(map[string]string)
	for k, v := range params.Meta.Tags {
		tags[k] = v
	}
	tags["cwd"] = params.Cwd

	startReq := entities.StartRequest{
		Scope: entities.ScopeUser,
		Tags:  tags,
		Params: &entities.SessionParams{
			Message:   params.Meta.Params.Message,
			AgentType: params.Meta.Params.AgentType,
			Model:     params.Meta.Params.Model,
			Pool:      params.Meta.Params.Pool,
		},
	}

	resolvedScope, resolvedTeamID := authzCtx.ResolveScope(string(startReq.Scope), startReq.TeamID)
	startReq.Scope = entities.ResourceScope(resolvedScope)
	startReq.TeamID = resolvedTeamID

	sessionID := uuid.New().String()
	if !sessionAllowed(ctx, entities.PermissionSessionACPNew, sessionID, userID, string(startReq.Scope), startReq.TeamID) {
		return echo.ErrForbidden
	}
	session, err := c.sessionCreator.CreateSession(ctx.Request().Context(), sessionID, startReq, userID, userRole, teams)
	if err != nil {
		log.Printf("[ACP] session/new failed: %v", err)
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to create session: "+err.Error()))
	}

	// Use the actual session ID from the returned entity: a stock K8s session may have been
	// adopted with a different ID than the one we generated.
	actualID := session.ID()
	log.Printf("[ACP] session/new created sessionId=%s for user=%s", actualID, userID)
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, map[string]string{
		"sessionId": actualID,
	}))
}

// ----------------------------------------------------------------------------
// session/list
// ----------------------------------------------------------------------------

type sessionListParams struct {
	Cwd    string `json:"cwd"`
	Cursor string `json:"cursor"`
}

func (c *ACPController) handleSessionList(ctx echo.Context, req acpRequest) error {
	var params acpIndexParams
	if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid list params"))
	}
	if !sessionCollection(ctx, entities.PermissionSessionACPList) {
		return echo.ErrForbidden
	}
	if params.Meta.JetBrains.AIR.List != nil {
		return c.handleIndexList(ctx, req, params)
	}

	authzCtx := auth.GetAuthorizationContext(ctx)
	userID := authzCtx.PersonalScope.UserID

	filter := entities.SessionFilter{
		UserID: userID,
		Scope:  entities.ScopeUser,
	}
	if params.Cwd != "" {
		filter.Tags = map[string]string{"cwd": params.Cwd}
	}

	var sessions []entities.Session
	for _, session := range c.sessionManagerProvider.GetSessionManager().ListSessions(filter) {
		if session != nil && sessionAllowed(ctx, entities.PermissionSessionACPList, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
			sessions = append(sessions, session)
		}
	}

	// Decode cursor to determine start index.
	startIdx := 0
	if params.Cursor != "" {
		if decoded, err := base64.StdEncoding.DecodeString(params.Cursor); err == nil {
			cursorID := string(decoded)
			for i, s := range sessions {
				if s.ID() == cursorID {
					startIdx = i + 1
					break
				}
			}
		}
	}

	endIdx := startIdx + acpSessionListLimit
	var nextCursor string
	if endIdx < len(sessions) {
		nextCursor = base64.StdEncoding.EncodeToString([]byte(sessions[endIdx-1].ID()))
	} else {
		endIdx = len(sessions)
	}

	result := make([]map[string]interface{}, 0, endIdx-startIdx)
	for _, s := range sessions[startIdx:endIdx] {
		result = append(result, map[string]interface{}{
			"sessionId": s.ID(),
			"cwd":       s.Tags()["cwd"],
			"title":     s.Description(),
			"updatedAt": s.UpdatedAt().Format(time.RFC3339),
			"_meta": map[string]interface{}{
				"status": s.Status(),
				"scope":  string(s.Scope()),
				"teamId": s.TeamID(),
				"tags":   s.Tags(),
			},
		})
	}

	resp := map[string]interface{}{
		"sessions": result,
	}
	if nextCursor != "" {
		resp["nextCursor"] = nextCursor
	}
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, resp))
}

// ----------------------------------------------------------------------------
// session/close
// ----------------------------------------------------------------------------

func (c *ACPController) handleSessionClose(ctx echo.Context, req acpRequest) error {
	var params struct {
		SessionId string `json:"sessionId"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid params: "+err.Error()))
		}
	}
	if params.SessionId == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "sessionId is required"))
	}

	session := c.sessionManagerProvider.GetSessionManager().GetSession(params.SessionId)
	if session == nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "session not found"))
	}
	if session.ID() != params.SessionId || !sessionAllowed(ctx, entities.PermissionSessionACPClose, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
	}

	if err := c.sessionCreator.DeleteSessionByID(params.SessionId); err != nil {
		log.Printf("[ACP] session/close failed: %v", err)
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to close session: "+err.Error()))
	}

	log.Printf("[ACP] session/close sessionId=%s", params.SessionId)
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, struct{}{}))
}

// ----------------------------------------------------------------------------
// session/resume
// ----------------------------------------------------------------------------

func (c *ACPController) handleSessionResume(ctx echo.Context, req acpRequest) error {
	var params struct {
		SessionId string `json:"sessionId"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid params: "+err.Error()))
		}
	}
	if params.SessionId == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "sessionId is required"))
	}

	session := c.sessionManagerProvider.GetSessionManager().GetSession(params.SessionId)
	if session == nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "session not found"))
	}
	if session.ID() != params.SessionId || !sessionAllowed(ctx, entities.PermissionSessionACPResume, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
	}
	if ensurer, ok := c.sessionManagerProvider.GetSessionManager().(portrepos.SessionWorkloadEnsurer); ok {
		ensured, restoring, err := ensurer.EnsureSessionWorkload(ctx.Request().Context(), params.SessionId)
		if err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to resume session workload: "+err.Error()))
		}
		if ensured != nil {
			session = ensured
		}
		if restoring {
			return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, map[string]string{"status": "resuming"}))
		}
	}

	// "active" is the proxy-level status for a running K8s session.
	// "running"/"stable" are agentapi-level statuses used in other contexts.
	status := session.Status()
	if status != "active" && status != "running" && status != "stable" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session is not active (status: "+status+")"))
	}

	log.Printf("[ACP] session/resume sessionId=%s status=%s", params.SessionId, status)
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, struct{}{}))
}

// ----------------------------------------------------------------------------
// session/load
// ----------------------------------------------------------------------------

// handleSessionLoad confirms the session exists and returns {}.
// History replay is handled by the SSE endpoint (GET /acp/sse) which automatically
// replays stored bridge messages when a client connects.
func (c *ACPController) handleSessionLoad(ctx echo.Context, req acpRequest) error {
	var params struct {
		SessionId string `json:"sessionId"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid params: "+err.Error()))
		}
	}
	if params.SessionId == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "sessionId is required"))
	}

	session := c.sessionManagerProvider.GetSessionManager().GetSession(params.SessionId)
	if session == nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "session not found"))
	}
	if session.ID() != params.SessionId || !sessionAllowed(ctx, entities.PermissionSessionACPLoad, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
	}

	log.Printf("[ACP] session/load sessionId=%s (history replay via GET /acp/sse)", params.SessionId)
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, struct{}{}))
}

// ----------------------------------------------------------------------------
// session/prompt and session/cancel → ACP bridge /rpc
// ----------------------------------------------------------------------------

// getBridgeSessionID returns the bridge-internal session ID for the given proxy session ID
// and bridge address. Results are cached so subsequent calls are free.
func (c *ACPController) getBridgeSessionID(addr, proxySessionID string) (string, error) {
	if cached, ok := c.bridgeSessionCache.Load(proxySessionID); ok {
		return cached.(string), nil
	}

	resp, err := http.Get("http://" + addr + "/session") //nolint:gosec
	if err != nil {
		return "", fmt.Errorf("GET /session failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var bridgeSession struct {
		SessionId string `json:"sessionId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&bridgeSession); err != nil {
		return "", fmt.Errorf("decode /session response: %w", err)
	}
	if bridgeSession.SessionId != "" {
		c.bridgeSessionCache.Store(proxySessionID, bridgeSession.SessionId)
	}
	return bridgeSession.SessionId, nil
}

func isGatewayAuthRPC(method string) bool {
	return strings.HasPrefix(method, "_ccplant/gateway_auth/")
}

func canProxyACPRequest(ctx echo.Context, method, id, owner, scope, team string) bool {
	if !sessionAllowed(ctx, acpOperation(method), id, owner, scope, team) {
		return false
	}
	if !isGatewayAuthRPC(method) {
		return true
	}
	authz := auth.GetAuthorizationContext(ctx)
	return authz != nil && authz.PersonalScope.UserID == owner && authz.PersonalScope.CanUpdate
}

// proxyToBridge forwards authorized session requests to their ACP runtime.
func (c *ACPController) proxyToBridge(ctx echo.Context, req acpRequest) error {
	var baseParams struct {
		SessionId string `json:"sessionId"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &baseParams); err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid params: "+err.Error()))
		}
	}
	if baseParams.SessionId == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "sessionId is required"))
	}
	if route, routeErr := c.directRuntimeRoute(ctx.Request().Context(), baseParams.SessionId); routeErr != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session route lookup failed"))
	} else if route != nil {
		if route.SessionID != baseParams.SessionId || !canProxyACPRequest(ctx, req.Method, route.SessionID, route.UserID, route.Scope, route.TeamID) {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
		}
		return c.proxyToOutboundBridge(ctx, route, req, baseParams.SessionId)
	}

	session := c.sessionManagerProvider.GetSessionManager().GetSession(baseParams.SessionId)
	if session == nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "session not found"))
	}
	if session.ID() != baseParams.SessionId || !canProxyACPRequest(ctx, req.Method, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
	}
	if c.runtimeRequiresOutbound() {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session outbound runtime connection is unavailable"))
	}

	addr := session.Addr()
	if addr == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session has no address"))
	}

	// The bridge uses its own internal session ID, not the proxy session ID.
	// Fetch the bridge's session ID (cached after the first call) and substitute
	// it into params.sessionId before forwarding.
	bridgeSessionID, err := c.getBridgeSessionID(addr, baseParams.SessionId)
	if err != nil || bridgeSessionID == "" {
		log.Printf("[ACP] proxyToBridge: failed to get bridge session ID for %s: %v", baseParams.SessionId, err)
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to resolve bridge session ID"))
	}

	var rawParams map[string]json.RawMessage
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &rawParams); err == nil {
			bridgeIDJSON, _ := json.Marshal(bridgeSessionID)
			rawParams["sessionId"] = bridgeIDJSON
			if newParams, err := json.Marshal(rawParams); err == nil {
				req.Params = newParams
			}
		}
	}

	body, err := json.Marshal(req)
	if err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to marshal request"))
	}

	path := "/rpc"
	httpClient := http.DefaultClient
	if isGatewayAuthRPC(req.Method) {
		path = acp.GatewayAuthBridgePath
		httpClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	rpcURL := "http://" + addr + path
	log.Printf("[ACP] %s → POST %s (proxySessionId=%s bridgeSessionId=%s)", req.Method, rpcURL, baseParams.SessionId, bridgeSessionID)

	resp, err := httpClient.Post(rpcURL, "application/json", bytes.NewReader(body)) //nolint:gosec
	if err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "bridge unreachable: "+err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if req.Method == "session/set_config_option" || req.Method == "_session/rewind" || req.Method == "_session/async_task/stop" || isGatewayAuthRPC(req.Method) {
			var rpcResp acpResponse
			if err := json.NewDecoder(resp.Body).Decode(&rpcResp); err != nil {
				return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to decode bridge response: "+err.Error()))
			}
			if req.Method != "_session/async_task/stop" || rpcResp.Error != nil {
				return ctx.JSON(http.StatusOK, rpcResp)
			}
		}
		return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, struct{}{}))
	}

	var rpcResp interface{}
	_ = json.NewDecoder(resp.Body).Decode(&rpcResp)
	return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, fmt.Sprintf("bridge error (HTTP %d)", resp.StatusCode)))
}

// proxyResultToBridge forwards a JSON-RPC result (no method field) to the per-session
// bridge /rpc endpoint. The target session is identified by the Acp-Session-Id header.
func (c *ACPController) proxyResultToBridge(ctx echo.Context, req acpRequest) error {
	sessionId := ctx.Request().Header.Get("Acp-Session-Id")
	if sessionId == "" {
		return ctx.JSON(http.StatusBadRequest, map[string]string{"message": "Acp-Session-Id header is required"})
	}
	if route, routeErr := c.directRuntimeRoute(ctx.Request().Context(), sessionId); routeErr != nil {
		return ctx.JSON(http.StatusInternalServerError, map[string]string{"message": "session route lookup failed"})
	} else if route != nil {
		if route.SessionID != sessionId || !sessionAllowed(ctx, entities.PermissionSessionACPPrompt, route.SessionID, route.UserID, route.Scope, route.TeamID) {
			return ctx.JSON(http.StatusForbidden, map[string]string{"message": "permission denied"})
		}
		body, err := json.Marshal(req)
		if err != nil {
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"message": "failed to marshal request"})
		}
		resp, err := c.doDirectRuntimeRequest(ctx.Request().Context(), route, http.MethodPost, "/rpc", http.Header{"Content-Type": {"application/json"}}, body)
		if err != nil {
			return ctx.JSON(http.StatusBadGateway, map[string]string{"message": err.Error()})
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return ctx.JSON(http.StatusBadGateway, map[string]string{"message": fmt.Sprintf("bridge error (HTTP %d)", resp.StatusCode)})
		}
		return ctx.JSON(http.StatusOK, map[string]interface{}{})
	}

	session := c.sessionManagerProvider.GetSessionManager().GetSession(sessionId)
	if session == nil {
		return ctx.JSON(http.StatusNotFound, map[string]string{"message": "session not found"})
	}
	if session.ID() != sessionId || !sessionAllowed(ctx, entities.PermissionSessionACPPrompt, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		return ctx.JSON(http.StatusForbidden, map[string]string{"message": "permission denied"})
	}
	if c.runtimeRequiresOutbound() {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"message": "session outbound runtime connection is unavailable"})
	}
	addr := session.Addr()
	if addr == "" {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"message": "session has no address"})
	}

	body, err := json.Marshal(req)
	if err != nil {
		return ctx.JSON(http.StatusInternalServerError, map[string]string{"message": "failed to marshal request"})
	}

	rpcURL := "http://" + addr + "/rpc"
	log.Printf("[ACP] result → POST %s (session=%s)", rpcURL, sessionId)

	resp, err := http.Post(rpcURL, "application/json", bytes.NewReader(body)) //nolint:gosec
	if err != nil {
		return ctx.JSON(http.StatusBadGateway, map[string]string{"message": "bridge unreachable: " + err.Error()})
	}
	defer func() { _ = resp.Body.Close() }()
	if len(req.Result) > 0 && resp.StatusCode >= 400 {
		return ctx.JSON(resp.StatusCode, map[string]string{"message": "bridge rejected the response"})
	}

	return ctx.JSON(http.StatusOK, map[string]interface{}{})
}

func (c *ACPController) directRuntimeRoute(ctx context.Context, sessionID string) (*portrepos.SessionRoute, error) {
	if c.sessionRouteRepo == nil {
		return nil, nil
	}
	route, err := c.sessionRouteRepo.Get(ctx, sessionID)
	if err != nil || route == nil || route.Transport != portrepos.SessionRouteTransportDirectRuntime {
		return nil, err
	}
	return route, nil
}

func (c *ACPController) doDirectRuntimeRequest(ctx context.Context, route *portrepos.SessionRoute, method, path string, headers http.Header, body []byte) (*http.Response, error) {
	if c.esmControlTunnel == nil || !c.esmControlTunnel.IsConnected(ctx, route.SessionID) {
		return nil, fmt.Errorf("session runtime connection is unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://session.local"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = headers.Clone()
	return c.esmControlTunnel.Do(ctx, route.SessionID, route.SessionID, route.RemoteSessionID, req)
}

// The outbound runtime tunnel persists request commands. Seal the credentials
// to the bridge's ephemeral key before a request reaches that queue.
func (c *ACPController) sealGatewayRuntimeRequest(ctx context.Context, route *portrepos.SessionRoute, body []byte) ([]byte, error) {
	if len(body) > 66<<10 {
		return nil, fmt.Errorf("gateway request exceeds size limit")
	}
	resp, err := c.doDirectRuntimeRequest(ctx, route, http.MethodGet, acp.GatewayAuthBridgePath, make(http.Header), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var key []byte
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 256)).Decode(&key) != nil || len(key) != 32 {
		return nil, fmt.Errorf("gateway encryption key unavailable")
	}
	return box.SealAnonymous(nil, body, (*[32]byte)(key), rand.Reader)
}

func (c *ACPController) proxyToOutboundBridge(ctx echo.Context, route *portrepos.SessionRoute, req acpRequest, proxySessionID string) error {
	infoResp, err := c.doDirectRuntimeRequest(ctx.Request().Context(), route, http.MethodGet, "/session", make(http.Header), nil)
	if err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, err.Error()))
	}
	defer func() { _ = infoResp.Body.Close() }()
	var info struct {
		SessionID string `json:"sessionId"`
	}
	if infoResp.StatusCode/100 != 2 || json.NewDecoder(infoResp.Body).Decode(&info) != nil || info.SessionID == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to resolve bridge session ID"))
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(req.Params, &params) == nil {
		params["sessionId"], _ = json.Marshal(info.SessionID)
		req.Params, _ = json.Marshal(params)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to marshal request"))
	}
	path := "/rpc"
	contentType := "application/json"
	if isGatewayAuthRPC(req.Method) {
		path = acp.GatewayAuthBridgePath
		contentType = "application/octet-stream"
		body, err = c.sealGatewayRuntimeRequest(ctx.Request().Context(), route, body)
		if err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "could not securely relay gateway authentication"))
		}
	}
	resp, err := c.doDirectRuntimeRequest(ctx.Request().Context(), route, http.MethodPost, path, http.Header{"Content-Type": {contentType}}, body)
	if err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, fmt.Sprintf("bridge error (HTTP %d)", resp.StatusCode)))
	}
	log.Printf("[ACP] %s routed over outbound runtime (proxySessionId=%s bridgeSessionId=%s)", req.Method, proxySessionID, info.SessionID)
	if req.Method == "session/set_config_option" || req.Method == "_session/rewind" || req.Method == "_session/async_task/stop" || isGatewayAuthRPC(req.Method) {
		var rpcResp acpResponse
		if err := json.NewDecoder(resp.Body).Decode(&rpcResp); err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "failed to decode bridge response"))
		}
		if req.Method != "_session/async_task/stop" || rpcResp.Error != nil {
			return ctx.JSON(http.StatusOK, rpcResp)
		}
	}
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, struct{}{}))
}

// ----------------------------------------------------------------------------
// HandleSessionSSE – GET /acp
// ----------------------------------------------------------------------------

// HandleSessionSSE handles GET /acp with Acp-Session-Id header.
// Streams live session/update notifications from the per-session bridge until
// the client disconnects. History is NOT replayed here; clients fetch it separately.
func (c *ACPController) HandleSessionSSE(ctx echo.Context) error {
	if subscriptionID := ctx.QueryParam("subscriptionId"); subscriptionID != "" {
		if !sessionCollection(ctx, entities.PermissionSessionACPList) || !sessionCollection(ctx, entities.PermissionSessionACPEvents) {
			return echo.ErrForbidden
		}
		return c.streamIndexSubscription(ctx, subscriptionID)
	}
	log.Printf("[ACP] HandleSessionSSE: called (method=%s, origin=%s)",
		ctx.Request().Method,
		ctx.Request().Header.Get("Origin"),
	)
	sessionId := ctx.Request().Header.Get("Acp-Session-Id")
	if sessionId == "" {
		log.Printf("[ACP] HandleSessionSSE: missing Acp-Session-Id header")
		return ctx.JSON(http.StatusBadRequest, map[string]string{"message": "Acp-Session-Id header is required"})
	}

	if c.sessionRouteRepo != nil {
		route, err := c.sessionRouteRepo.Get(ctx.Request().Context(), sessionId)
		if err != nil {
			log.Printf("[ACP] HandleSessionSSE: route lookup failed (sessionId=%s): %v", sessionId, err)
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"message": "session route lookup failed"})
		}
		if route != nil && route.Transport == portrepos.SessionRouteTransportDirectRuntime {
			if route.SessionID != sessionId || !sessionAllowed(ctx, entities.PermissionSessionACPEvents, route.SessionID, route.UserID, route.Scope, route.TeamID) {
				return ctx.JSON(http.StatusForbidden, map[string]string{"message": "permission denied"})
			}
			return c.handleRemoteSessionSSE(ctx, route)
		}
	}
	session := c.sessionManagerProvider.GetSessionManager().GetSession(sessionId)
	if session == nil {
		log.Printf("[ACP] HandleSessionSSE: session not found (sessionId=%s)", sessionId)
		return ctx.JSON(http.StatusNotFound, map[string]string{"message": "session not found"})
	}
	if session.ID() != sessionId || !sessionAllowed(ctx, entities.PermissionSessionACPEvents, session.ID(), session.UserID(), string(session.Scope()), session.TeamID()) {
		log.Printf("[ACP] HandleSessionSSE: permission denied (sessionId=%s)", sessionId)
		return ctx.JSON(http.StatusForbidden, map[string]string{"message": "permission denied"})
	}
	if c.runtimeRequiresOutbound() {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"message": "session outbound runtime connection is unavailable"})
	}
	addr := session.Addr()
	if addr == "" {
		log.Printf("[ACP] HandleSessionSSE: session has no address (sessionId=%s)", sessionId)
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"message": "session has no address"})
	}

	log.Printf("[ACP] HandleSessionSSE: connecting to bridge SSE (sessionId=%s, addr=%s)", sessionId, addr)

	// Forward Last-Event-ID so the bridge replays only missed messages.
	lastEventID := ctx.Request().Header.Get("Last-Event-ID")
	if lastEventID == "" {
		lastEventID = ctx.QueryParam("lastEventId")
	}

	w := ctx.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, hasFlusher := w.Writer.(http.Flusher)

	// Flush response headers immediately so the client receives the 200 OK
	// before we block waiting for the bridge's first SSE event.
	if hasFlusher {
		flusher.Flush()
	}

	// Stream events from the bridge's /sse endpoint, forwarding Last-Event-ID so
	// the bridge replays history from the correct position on reconnect.
	c.streamBridgeSSE(ctx.Request().Context(), addr, runtimeSSEPath(ctx), w, flusher, hasFlusher, lastEventID)
	return nil
}

// HandleTrustedSessionSSE streams the canonical ACP event source after a
// caller-specific controller has already authorized one exact session. It is
// intentionally registered only beneath /internal/slack-worker.
func (c *ACPController) HandleTrustedSessionSSE(ctx echo.Context) error {
	g, ok := ctx.Get(workerAuthorizedDeleteContextKey).(workerSessionGrant)
	if !ok || !g.relay || !g.matches(ctx, "ValidateSlackRelay") {
		return echo.ErrForbidden
	}
	sessionID := ctx.Param("sessionId")
	if c.sessionRouteRepo != nil {
		route, err := c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID)
		if err != nil {
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"message": "session route lookup failed"})
		}
		if route != nil && route.Transport == portrepos.SessionRouteTransportDirectRuntime {
			return c.handleRemoteSessionSSE(ctx, route)
		}
	}
	session := c.sessionManagerProvider.GetSessionManager().GetSession(sessionID)
	if session == nil {
		return ctx.JSON(http.StatusNotFound, map[string]string{"message": "session not found"})
	}
	if c.runtimeRequiresOutbound() {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"message": "session outbound runtime connection is unavailable"})
	}
	if session.Addr() == "" {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"message": "session has no address"})
	}
	lastEventID := ctx.Request().Header.Get("Last-Event-ID")
	if lastEventID == "" {
		lastEventID = ctx.QueryParam("lastEventId")
	}
	w := ctx.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, ok := w.Writer.(http.Flusher)
	if ok {
		flusher.Flush()
	}
	c.streamBridgeSSE(ctx.Request().Context(), session.Addr(), runtimeSSEPath(ctx), w, flusher, ok, lastEventID)
	return nil
}

func (c *ACPController) runtimeRequiresOutbound() bool {
	manager, ok := c.sessionManagerProvider.GetSessionManager().(interface{ RuntimeTrafficRequiresOutbound() bool })
	return ok && manager.RuntimeTrafficRequiresOutbound()
}

func (c *ACPController) handleRemoteSessionSSE(ctx echo.Context, route *portrepos.SessionRoute) error {
	w := ctx.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, hasFlusher := w.Writer.(http.Flusher)
	if hasFlusher {
		flusher.Flush()
	}
	lastEventID := ctx.Request().Header.Get("Last-Event-ID")
	if lastEventID == "" {
		lastEventID = ctx.QueryParam("lastEventId")
	}
	c.streamRemoteBridgeSSE(ctx.Request().Context(), route, runtimeSSEPath(ctx), w, flusher, hasFlusher, lastEventID)
	return nil
}

func runtimeSSEPath(ctx echo.Context) string {
	if ctx.QueryParam("view") == "browser" {
		return "/sse?" + acp.V2BrowserViewQuery
	}
	return "/sse"
}

// sseEvent holds the fields of a parsed SSE event.
type sseEvent struct {
	id       string
	data     string
	snapshot string
	err      error
}

// streamBridgeSSE proxies the ACP bridge's /sse stream to the current response writer.
//
// When the bridge-side SSE connection drops (e.g. transient network hiccup or bridge
// restart), this function immediately reconnects to the bridge and resumes from the
// last forwarded event ID — keeping the client-side SSE stream alive the whole time.
// History replay is handled by the bridge's Last-Event-ID support, so no messages are
// lost during the reconnection window.
//
// A keepalive comment is sent every 15 seconds so that NGINX proxy_read_timeout does not
// drop the client connection while the agent is idle between messages.
func (c *ACPController) streamBridgeSSE(
	ctx context.Context,
	addr, path string,
	w io.Writer,
	flusher http.Flusher,
	hasFlusher bool,
	lastEventID string,
) {
	c.streamSSE(ctx, w, flusher, hasFlusher, lastEventID, func(ctx context.Context, lastEventID string) (<-chan sseEvent, func()) {
		return c.dialBridgeSSE(ctx, addr, path, lastEventID)
	})
}

func (c *ACPController) streamRemoteBridgeSSE(
	ctx context.Context,
	route *portrepos.SessionRoute,
	path string,
	w io.Writer,
	flusher http.Flusher,
	hasFlusher bool,
	lastEventID string,
) {
	c.streamSSE(ctx, w, flusher, hasFlusher, lastEventID, func(ctx context.Context, lastEventID string) (<-chan sseEvent, func()) {
		return c.dialRemoteBridgeSSE(ctx, route, path, lastEventID)
	})
}

func (c *ACPController) streamSSE(
	ctx context.Context,
	w io.Writer,
	flusher http.Flusher,
	hasFlusher bool,
	lastEventID string,
	dial func(context.Context, string) (<-chan sseEvent, func()),
) {
	keepaliveTicker := time.NewTicker(15 * time.Second)
	defer keepaliveTicker.Stop()

	const (
		backoffMin = time.Second
		backoffMax = 30 * time.Second
	)
	backoff := backoffMin

	for {
		// Check client disconnection before each (re)connection attempt.
		select {
		case <-ctx.Done():
			return
		default:
		}

		connStart := time.Now()
		eventCh, cleanup := dial(ctx, lastEventID)

		gotEvent := false

		// Drain events from this bridge connection until it drops or the client leaves.
	drainLoop:
		for {
			select {
			case <-ctx.Done():
				cleanup()
				return
			case ev, ok := <-eventCh:
				if !ok {
					cleanup()
					log.Printf("[ACP] SSE: bridge SSE dropped (lastEventID=%s), reconnecting...", lastEventID)
					break drainLoop
				}
				if ev.err != nil {
					cleanup()
					log.Printf("[ACP] SSE: bridge read error (lastEventID=%s): %v", lastEventID, ev.err)
					break drainLoop
				}
				gotEvent = true
				if ev.snapshot != "" {
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.snapshot, ev.data)
				} else if ev.id != "" {
					lastEventID = ev.id
					_, _ = fmt.Fprintf(w, "id: %s\nevent: message\ndata: %s\n\n", ev.id, ev.data)
				} else {
					_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", ev.data)
				}
				if hasFlusher {
					flusher.Flush()
				}
			case <-keepaliveTicker.C:
				_, _ = fmt.Fprintf(w, ": keepalive\n\n")
				if hasFlusher {
					flusher.Flush()
				}
			}
		}

		// Reset backoff when the connection was healthy (delivered at least one event
		// or stayed alive for over 5 seconds). Otherwise use exponential backoff so
		// permanently unreachable bridges (deleted sessions) don't spin-log.
		elapsed := time.Since(connStart)
		if gotEvent || elapsed >= 5*time.Second {
			backoff = backoffMin
		}

		wait := backoff - elapsed
		if wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}

		// Double backoff for next attempt, capped at backoffMax.
		backoff *= 2
		if backoff > backoffMax {
			backoff = backoffMax
		}
	}
}

// dialBridgeSSE opens a single SSE connection to the bridge and returns a channel of
// parsed events plus a cleanup function. The goroutine exits when the response body
// closes (bridge dropped or ctx cancelled via cleanup).
func (c *ACPController) dialBridgeSSE(
	ctx context.Context,
	addr, path, lastEventID string,
) (<-chan sseEvent, func()) {
	eventCh := make(chan sseEvent, 8)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		log.Printf("[ACP] SSE: failed to create bridge request: %v", err)
		close(eventCh)
		return eventCh, func() {}
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("[ACP] SSE: failed to connect to bridge: %v", err)
		close(eventCh)
		return eventCh, func() {}
	}

	// cleanup closes the response body, which unblocks the scanner goroutine.
	cleanup := func() { _ = resp.Body.Close() }

	go scanSSE(ctx, resp.Body, eventCh)

	return eventCh, cleanup
}

func (c *ACPController) dialRemoteBridgeSSE(
	ctx context.Context,
	route *portrepos.SessionRoute,
	path, lastEventID string,
) (<-chan sseEvent, func()) {
	eventCh := make(chan sseEvent, 8)
	if route.Transport != portrepos.SessionRouteTransportDirectRuntime {
		log.Printf("[ACP] SSE: legacy external session transport is unsupported")
		close(eventCh)
		return eventCh, func() {}
	}
	tunnelKey := route.SessionID
	targetURL := "http://session.local" + path
	if c.esmControlTunnel == nil || !c.esmControlTunnel.IsConnected(ctx, tunnelKey) {
		log.Printf("[ACP] SSE: outbound session runtime connection is unavailable")
		close(eventCh)
		return eventCh, func() {}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		log.Printf("[ACP] SSE: failed to create remote bridge request: %v", err)
		close(eventCh)
		return eventCh, func() {}
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	ts := hmacutil.NowTimestamp()
	msg := hmacutil.BuildMessage(http.MethodGet, req.URL.RequestURI(), ts, nil)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(route.HMACSecret), msg))
	req.Header.Set(hmacutil.TimestampHeader, ts)

	resp, err := c.esmControlTunnel.Do(ctx, tunnelKey, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		log.Printf("[ACP] SSE: failed to connect to remote bridge: %v", err)
		close(eventCh)
		return eventCh, func() {}
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		log.Printf("[ACP] SSE: remote bridge returned HTTP %d", resp.StatusCode)
		close(eventCh)
		return eventCh, func() {}
	}

	cleanup := func() { _ = resp.Body.Close() }
	go scanSSE(ctx, resp.Body, eventCh)
	return eventCh, cleanup
}

func scanSSE(ctx context.Context, body io.Reader, eventCh chan<- sseEvent) {
	defer close(eventCh)
	scanner := bufio.NewScanner(body)
	// A single snapshot can contain several pending form schemas.
	scanner.Buffer(nil, 2<<20)
	var cur sseEvent
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "event: acp_elicitation", line == "event: acp_permission":
			cur.snapshot = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "id: "):
			cur.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "data: "):
			cur.data = strings.TrimPrefix(line, "data: ")
		case line == "":
			if cur.data != "" {
				select {
				case eventCh <- cur:
				case <-ctx.Done():
					return
				}
			}
			cur = sseEvent{}
		}
	}
	if err := scanner.Err(); err != nil {
		select {
		case eventCh <- sseEvent{err: err}:
		case <-ctx.Done():
		}
	}
}

func acpOperation(method string) entities.Permission {
	switch method {
	case "session/prompt":
		return entities.PermissionSessionACPPrompt
	case "session/cancel", "_session/subagent/cancel":
		return entities.PermissionSessionACPCancel
	case "session/set_config_option", "_ccplant/gateway_auth/start", "_ccplant/gateway_auth/status", "_ccplant/gateway_auth/complete", "_ccplant/gateway_auth/cancel":
		return entities.PermissionSessionACPConfig
	case "_session/async_task/stop":
		return entities.PermissionSessionACPStop
	}
	return ""
}
