package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"go.opentelemetry.io/contrib/instrumentation/github.com/labstack/echo/otelecho"
)

// Server is a minimal HTTP transport for ACP.
// It exposes three endpoints that mirror the ACP JSON-RPC 2.0 protocol over HTTP:
//
//	GET  /session  – session info (sessionId, status)
//	POST /rpc      – JSON-RPC 2.0 messages from HTTP client to ACP agent
//	GET  /sse      – SSE stream of JSON-RPC 2.0 messages from ACP agent to HTTP client
//	GET  /health   – health check (for compatibility)
type Server struct {
	newConversation bool
	bridge          *Bridge
	echo            *echo.Echo
	verbose         bool
	forks           *forkRoutes

	gatewayKeyOnce                      sync.Once
	gatewayPublicKey, gatewayPrivateKey *[32]byte
}

// NewServer creates a new HTTP transport server backed by the given Bridge.
func NewServer(b *Bridge, verbose bool) *Server {
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true

	e.Use(middleware.Recover())
	e.Use(otelecho.Middleware("agentapi-acp-bridge"))
	e.Use(middleware.CORS())
	if verbose {
		e.Use(middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
			LogStatus: true,
			LogURI:    true,
			LogMethod: true,
			LogValuesFunc: func(c echo.Context, v middleware.RequestLoggerValues) error {
				log.Printf("[acp-server] %s %s -> %d", v.Method, v.URI, v.Status)
				return nil
			},
		}))
	}

	s := &Server{bridge: b, echo: e, verbose: verbose}
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if c.QueryParam("acpFork") != "" && s.forks == nil {
				return echo.NewHTTPError(http.StatusNotFound, "ACP fork not found")
			}
			return next(c)
		}
	})
	s.registerRoutes()
	return s
}

func (s *Server) registerRoutes() {
	s.echo.GET("/health", s.handleHealth)
	// /status is polled by the provisioner to detect when the agent is ready.
	// It must return HTTP 200; the body mirrors the agentapi status shape so
	// that existing tooling can parse it without changes.
	s.echo.GET("/status", s.handleStatus)
	s.echo.GET("/session", s.handleGetSession)
	// /messages returns the most recent in-memory message history as a JSON array
	// of raw JSON-RPC 2.0 objects.
	s.echo.GET("/messages", s.handleGetMessages)
	s.echo.POST("/rpc", s.handleRPC)
	s.echo.GET(acp.GatewayAuthBridgePath, s.handleGatewayAuthKey)
	s.echo.POST(acp.GatewayAuthBridgePath, s.handleGatewayAuth)
	s.echo.GET("/sse", s.handleSSE)
	// /events is the agentapi-compatible SSE endpoint consumed by the proxy's
	// watchAgentAPIStatus goroutine.  It emits status_change events whenever
	// the agent transitions between "running" and "stable".
	s.echo.GET("/events", s.handleEvents)
}

// Start starts the HTTP server on the given address (e.g. ":3284").
// It blocks until ctx is cancelled.
func (s *Server) Start(ctx context.Context, addr string) error {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.StartListener(ctx, listener)
}

// StartListener serves the HTTP API on an already-created listener.
func (s *Server) StartListener(ctx context.Context, listener net.Listener) error {
	errCh := make(chan error, 1)
	go func() {
		if err := s.echo.Server.Serve(listener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*1e9) // 5s
		defer cancel()
		return s.echo.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

// ----------------------------------------------------------------------------
// Handlers
// ----------------------------------------------------------------------------

// GET /health
func (s *Server) handleHealth(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// SetNewConversation records the result of session/new before serving requests.
// A restored conversation may have no local history and is never considered new.
func (s *Server) SetNewConversation(newConversation bool) {
	s.newConversation = newConversation
}

// GET /status
// Returns agentapi-compatible status so the provisioner's health check passes.
// Returns the actual agent status ("running" while processing a prompt, "stable" otherwise)
// so that the UI can disable input and show a stop button while the agent is busy.
// Includes agent_type from the AGENTAPI_AGENT_TYPE environment variable (if set)
// so that the UI can detect the ACP session type and enable appropriate features
// such as Markdown rendering.
func (s *Server) handleStatus(c echo.Context) error {
	resp := map[string]string{"status": s.bridge.Status()}
	if s.newConversation && s.bridge.UserPromptCount() == 0 {
		resp["conversation"] = "unprompted"
	}
	if agentType := os.Getenv("AGENTAPI_AGENT_TYPE"); agentType != "" {
		resp["agent_type"] = agentType
	}
	return c.JSON(http.StatusOK, resp)
}

// GET /messages
// Returns JSON-RPC 2.0 messages for a user prompt turn.
//
// Query parameters:
//   - userPromptIndex (optional int): zero-based user prompt index. When omitted,
//     returns messages from the latest user prompt onward (current turn).
//
// The response includes userPromptCount and userPrompts metadata so clients can
// build turn navigation UI.
func (s *Server) handleGetMessages(c echo.Context) error {
	b := s.bridge
	b.histMu.RLock()
	userPrompts := b.userPromptInfosLocked()
	userPromptIndex := len(userPrompts) - 1
	lastEventID := len(b.history) - 1
	var snapshot []json.RawMessage
	if indexParam := c.QueryParam("userPromptIndex"); indexParam != "" {
		index, err := strconv.Atoi(indexParam)
		if err != nil {
			b.histMu.RUnlock()
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "userPromptIndex must be an integer"})
		}
		start, end, ok := b.userPromptRangeLocked(index)
		if !ok {
			b.histMu.RUnlock()
			return c.JSON(http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("userPromptIndex %d is out of range (count=%d)", index, len(userPrompts)),
			})
		}
		userPromptIndex = index
		lastEventID = -1
		snapshot = b.history[start:end]
	} else {
		snapshot = b.messagesSnapshotLocked()
	}
	messages := make([]json.RawMessage, 0, len(snapshot))
	for _, raw := range snapshot {
		if !bytes.Equal(raw, discardedEvent) {
			messages = append(messages, raw)
		}
	}
	lastRewind := b.rewindResult
	lastSuccessfulRewind := b.lastSuccessfulRewind
	b.histMu.RUnlock()

	resp := map[string]interface{}{
		"messages":        messages,
		"lastEventId":     lastEventID,
		"userPromptCount": len(userPrompts),
		"userPrompts":     userPrompts,
	}
	if userPromptIndex >= 0 {
		resp["userPromptIndex"] = userPromptIndex
	}
	if lastSuccessfulRewind != "" {
		resp["lastSuccessfulRewindCursorId"] = lastSuccessfulRewind
	}
	if lastRewind != nil {
		resp["lastRewind"] = map[string]any{"cursorId": lastRewind.CursorID, "result": lastRewind.Result}
	}
	return c.JSON(http.StatusOK, resp)
}

// GET /session
// Returns the session ID and current status so clients know what ID to use in RPC calls.
func (s *Server) handleGetSession(c echo.Context) error {
	sessionId := s.bridge.SessionID()
	info := s.bridge.SessionRuntimeInfo()
	log.Printf("[acp-server] GET /session -> sessionId=%s (remoteAddr=%s)", sessionId, c.RealIP())
	return c.JSON(http.StatusOK, acpSessionResponse{
		SessionId:              sessionId,
		Status:                 "ready",
		CursorForks:            s.forks != nil,
		Cursors:                s.bridge.Cursors(),
		Model:                  info.Model,
		KnownModels:            info.KnownModels,
		SupportsRewind:         s.bridge.supportsRewind(),
		Modes:                  info.Modes,
		ConfigOptions:          info.ConfigOptions,
		NegotiatedCapabilities: info.NegotiatedCapabilities,
	})
}

type acpSessionResponse struct {
	SupportsRewind         bool                        `json:"supportsRewind,omitempty"`
	CursorForks            bool                        `json:"cursorForks,omitempty"`
	Cursors                []Cursor                    `json:"cursors,omitempty"`
	KnownModels            []acp.KnownModel            `json:"knownModels,omitempty"`
	SessionId              string                      `json:"sessionId"`
	Status                 string                      `json:"status"`
	Model                  string                      `json:"model,omitempty"`
	Modes                  *acp.SessionModeState       `json:"modes,omitempty"`
	ConfigOptions          []acp.ConfigOption          `json:"configOptions,omitempty"`
	NegotiatedCapabilities *acp.NegotiatedCapabilities `json:"negotiatedCapabilities,omitempty"`
}

// rpcEnvelope is the JSON-RPC 2.0 message envelope received on POST /rpc.
// Covers all three message kinds: request, notification, and response.
type rpcEnvelope struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   json.RawMessage  `json:"error,omitempty"`
}

// POST /rpc
//
// Accepts three kinds of JSON-RPC 2.0 messages:
//
//  1. Client-initiated requests (id + method):
//     - "session/prompt"  → forwards text to ACP agent; result comes via SSE
//     - "session/cancel"  → cancels the current agent turn
//     - "session/set_config_option" → changes an ACP session config option
//
//  2. Client-initiated notifications (no id, method set):
//     - "session/cancel"  → same as above, no response expected
//
//  3. Client responses to agent-initiated requests (id set, no method):
//     - Response to a permission request or elicitation emitted via SSE
func (s *Server) handleRPC(c echo.Context) error {
	var env rpcEnvelope
	if err := c.Bind(&env); err != nil {
		log.Printf("[acp-server] POST /rpc parse error (remoteAddr=%s): %v", c.RealIP(), err)
		return c.JSON(http.StatusBadRequest, rpcErrorResp(nil, -32700, "Parse error"))
	}
	log.Printf("[acp-server] POST /rpc method=%q id=%v (remoteAddr=%s)", env.Method, env.ID, c.RealIP())

	// ── Case 1: Response to an agent-initiated request ───────────────────────
	// Identified by: id is set, method is absent.
	if env.ID != nil && env.Method == "" {
		if env.Result == nil {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32600, "result is required for response messages"))
		}
		if len(*env.ID) > 0 && (*env.ID)[0] == '"' {
			var id string
			var result acp.ElicitationResult
			if json.Unmarshal(*env.ID, &id) != nil || json.Unmarshal(env.Result, &result) != nil || !s.bridge.replyElicitation(id, result) {
				return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "invalid or expired elicitation response"))
			}
			return c.JSON(http.StatusOK, map[string]bool{"ok": true})
		}
		var id int64
		if err := json.Unmarshal(*env.ID, &id); err != nil {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32600, "id must be an integer for agent-initiated requests"))
		}
		if err := s.bridge.HandleReply(id, env.Result); err != nil {
			return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32600, err.Error()))
		}
		return c.JSON(http.StatusOK, map[string]bool{"ok": true})
	}

	// ── Case 2: Client-initiated request or notification ─────────────────────
	switch env.Method {
	case "session/fork":
		return s.handleFork(c, env)
	case "session/prompt":
		// Require an id so we can correlate the async result via SSE.
		if env.ID == nil {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(nil, -32600, "id is required for session/prompt"))
		}
		var params acp.PromptParams
		if err := json.Unmarshal(env.Params, &params); err != nil {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32602, "invalid params: "+err.Error()))
		}
		if (params.SessionId != "" || c.QueryParam("acpFork") != "") && params.SessionId != s.bridge.SessionID() {
			return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "sessionId does not match active ACP session"))
		}
		if err := validatePromptContent(params.Prompt); err != nil {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32602, err.Error()))
		}
		if err := telemetry.LoggedOperationErr(c.Request().Context(), "acp.Bridge.AcceptPrompt", func(context.Context) error {
			return s.bridge.SendPrompt(*env.ID, params.Prompt)
		}, telemetry.String("acp.session_id", params.SessionId)); err != nil {
			return c.JSON(http.StatusInternalServerError,
				rpcErrorResp(env.ID, -32000, err.Error()))
		}
		// 202: the agent is working asynchronously; the result arrives via SSE.
		return c.JSON(http.StatusAccepted, map[string]bool{"ok": true})

	case "_session/subagent/cancel":
		if !s.bridge.operationMu.TryRLock() {
			return c.JSON(http.StatusConflict, rpcErrorResp(env.ID, -32000, "session operation in progress"))
		}
		defer s.bridge.operationMu.RUnlock()
		var params struct {
			ChildID string `json:"childSessionId"`
		}
		if json.Unmarshal(env.Params, &params) != nil || s.bridge.acp == nil || s.bridge.acp.CancelSubagent(params.ChildID) != nil {
			return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "subagent cannot be cancelled"))
		}
		s.bridge.cancelPermissionsFor(params.ChildID)
		s.bridge.cancelElicitationsFor(params.ChildID)
		return c.JSON(http.StatusOK, map[string]bool{"ok": true})

	case "session/cancel":
		var params acp.SessionCancelParams
		fork := c.QueryParam("acpFork") != ""
		if ((len(env.Params) > 0 || fork) && json.Unmarshal(env.Params, &params) != nil) ||
			((params.SessionId != "" || fork) && params.SessionId != s.bridge.SessionID()) {
			return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "sessionId does not match active ACP session"))
		}
		if err := s.bridge.Cancel(c.Request().Context()); err != nil {
			log.Printf("[acp-server] session/cancel cleanup failed: %v", err)
		}
		// Notifications don't require a response; requests get a simple ack.
		return c.JSON(http.StatusOK, map[string]bool{"ok": true})

	case "_session/rewind":
		var params struct {
			SessionID string `json:"sessionId"`
			CursorID  string `json:"cursorId"`
			Confirmed bool   `json:"confirmed"`
		}
		if env.ID == nil || json.Unmarshal(env.Params, &params) != nil || params.SessionID == "" || params.SessionID != s.bridge.SessionID() || params.CursorID == "" || !params.Confirmed {
			return c.JSON(http.StatusOK, rpcErrorResp(env.ID, -32602, "rewind requires an active session, cursor and explicit confirmation"))
		}
		result, err := s.bridge.Rewind(c.Request().Context(), params.CursorID)
		if err != nil {
			return c.JSON(http.StatusOK, rpcErrorResp(env.ID, -32000, err.Error()))
		}
		return c.JSON(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})

	case "_session/async_task/stop":
		if !s.bridge.operationMu.TryRLock() {
			return c.JSON(http.StatusConflict, rpcErrorResp(env.ID, -32000, "session operation in progress"))
		}
		defer s.bridge.operationMu.RUnlock()
		if env.ID == nil {
			return c.JSON(http.StatusBadRequest, rpcErrorResp(nil, -32600, "id is required to stop an async task"))
		}
		var params struct {
			SessionID string `json:"sessionId"`
			TaskID    string `json:"asyncTaskId"`
		}
		if json.Unmarshal(env.Params, &params) != nil || params.SessionID != s.bridge.SessionID() || params.TaskID == "" {
			return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "invalid async task stop params"))
		}
		b := s.bridge
		b.statusMu.Lock()
		task, active := b.asyncTasks[params.TaskID]
		if !active || !task.canStop || task.stopping || b.acp == nil {
			b.statusMu.Unlock()
			return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "async task cannot be stopped"))
		}
		task.stopping = true
		b.asyncTasks[params.TaskID] = task
		b.statusMu.Unlock()

		result, err := b.acp.StopAsyncTask(c.Request().Context(), params.TaskID)
		if err != nil {
			b.statusMu.Lock()
			if task, active := b.asyncTasks[params.TaskID]; active {
				task.stopping = false
				b.asyncTasks[params.TaskID] = task
			}
			b.statusMu.Unlock()
			return c.JSON(http.StatusBadGateway, rpcErrorResp(env.ID, -32000, "adapter could not stop the async task"))
		}
		b.completeAsyncTaskStop(params.TaskID)
		return c.JSON(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})

	case "session/set_config_option":
		if env.ID == nil {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(nil, -32600, "id is required for session/set_config_option"))
		}
		var params acp.SessionSetConfigOptionParams
		if err := json.Unmarshal(env.Params, &params); err != nil {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32602, "invalid params: "+err.Error()))
		}
		if params.ConfigId == "" {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32602, "configId is required"))
		}
		if params.SessionId != "" && params.SessionId != s.bridge.SessionID() {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32602, "sessionId does not match active ACP session"))
		}
		if !params.HasValidValue() {
			return c.JSON(http.StatusBadRequest,
				rpcErrorResp(env.ID, -32602, "value must be a non-empty string or a boolean with type boolean"))
		}
		result, err := s.bridge.SetSessionConfigOption(c.Request().Context(), params)
		if err != nil {
			return c.JSON(http.StatusInternalServerError,
				rpcErrorResp(env.ID, -32000, err.Error()))
		}
		return c.JSON(http.StatusOK, map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  result,
		})

	default:
		return c.JSON(http.StatusBadRequest,
			rpcErrorResp(env.ID, -32601, "method not supported: "+env.Method))
	}
}

func validatePromptContent(prompt []acp.ContentBlock) error {
	if len(prompt) == 0 {
		return fmt.Errorf("prompt must contain at least one content block")
	}
	for i, block := range prompt {
		switch block.Type {
		case acp.ContentBlockTypeText:
			if block.Text == "" {
				return fmt.Errorf("prompt[%d] text must not be empty", i)
			}
		case acp.ContentBlockTypeImage:
			if block.MimeType == "" || block.Data == "" {
				return fmt.Errorf("prompt[%d] image requires mimeType and base64 data", i)
			}
		default:
			return fmt.Errorf("prompt[%d] has unsupported content type %q", i, block.Type)
		}
	}
	return nil
}

// GET /sse
//
// Server-Sent Events stream of JSON-RPC 2.0 messages from the ACP agent.
// Supports the SSE Last-Event-ID resumption mechanism: if the client sends a
// Last-Event-ID header, only messages with a higher index are replayed, then
// live events are streamed. On first connect (no Last-Event-ID) all history is
// replayed so the client gets the full conversation context.
//
// Each SSE event carries an id (0-based history index) and a raw JSON-RPC object:
//
//	id: 0
//	event: message
//	data: {"jsonrpc":"2.0","method":"session/update","params":{...}}
//
//	id: 1
//	event: message
//	data: {"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}
func (s *Server) handleSSE(c echo.Context) error {
	w := c.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	lastEventIDStr := c.Request().Header.Get("Last-Event-ID")
	// Default: subscribe from current position (no history replay).
	// Clients that want history should call GET /messages first, then reconnect
	// with Last-Event-ID to resume from a known point.
	lastEventID := SubscribeFromCurrent
	if lastEventIDStr != "" {
		if id, err := strconv.Atoi(lastEventIDStr); err == nil {
			lastEventID = id
		}
	}
	log.Printf("[acp-server] GET /sse connected (remoteAddr=%s, lastEventID=%d)", c.RealIP(), lastEventID)

	ch, elicitations, permissions, history, nextIdx, cancel := s.bridge.SubscribeFrom(lastEventID)
	defer func() {
		cancel()
		log.Printf("[acp-server] GET /sse disconnected (remoteAddr=%s)", c.RealIP())
	}()

	flusher, hasFlusher := w.Writer.(http.Flusher)

	// Replay history events that the client missed (or all of them on first connect).
	historyStartIdx := lastEventID + 1
	if historyStartIdx < 0 {
		historyStartIdx = 0
	}
	for i, msg := range history {
		_, _ = fmt.Fprintf(w, "id: %d\nevent: message\ndata: %s\n\n", historyStartIdx+i, msg)
	}
	if hasFlusher {
		flusher.Flush()
	}

	ctx := c.Request().Context()
	for {
		select {
		case <-ctx.Done():
			return nil
		case pending := <-elicitations:
			raw, err := json.Marshal(jsonRPCMsg{JSONRPC: "2.0", Method: "_ccplant/elicitation_state", Params: pending})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(w, "event: acp_elicitation\ndata: %s\n\n", raw)
			if hasFlusher {
				flusher.Flush()
			}
		case pending := <-permissions:
			raw, err := json.Marshal(jsonRPCMsg{JSONRPC: "2.0", Method: "_ccplant/permission_state", Params: pending})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(w, "event: acp_permission\ndata: %s\n\n", raw)
			if hasFlusher {
				flusher.Flush()
			}
		case raw, open := <-ch:
			if !open {
				return nil
			}
			_, _ = fmt.Fprintf(w, "id: %d\nevent: message\ndata: %s\n\n", nextIdx, raw)
			nextIdx++
			if hasFlusher {
				flusher.Flush()
			}
		}
	}
}

// GET /events
//
// agentapi-compatible SSE stream consumed by the proxy's watchAgentAPIStatus goroutine.
// On connect it immediately emits a status_change event with the current status so
// reconnecting consumers always get a consistent starting point, then streams every
// subsequent status transition. SubscribeStatus captures that initial value while
// registering the subscriber, avoiding a lost transition between those operations.
func (s *Server) handleEvents(c echo.Context) error {
	w := c.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, hasFlusher := w.Writer.(http.Flusher)

	ch, cancel := s.bridge.SubscribeStatus()
	defer cancel()

	ctx := c.Request().Context()
	for {
		select {
		case <-ctx.Done():
			return nil
		case status, open := <-ch:
			if !open {
				return nil
			}
			_, _ = fmt.Fprintf(w, "event: status_change\ndata: {\"status\":%q}\n\n", status)
			if hasFlusher {
				flusher.Flush()
			}
		}
	}
}

// ----------------------------------------------------------------------------
// Helpers
// ----------------------------------------------------------------------------

// rpcErrorResp builds a JSON-RPC 2.0 error response object.
func rpcErrorResp(id *json.RawMessage, code int, message string) map[string]interface{} {
	return map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]interface{}{
			"code":    code,
			"message": message,
		},
	}
}
