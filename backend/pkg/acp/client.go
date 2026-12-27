package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

// ProtocolVersion is the ACP version this client targets.
// Per spec: uint16, only bumped for breaking changes.
const ProtocolVersion = 1

// PermissionRequest is an inbound permission request from the agent.
type PermissionRequest struct {
	Params  RequestPermissionParams
	Context context.Context
	// Reply must be called exactly once to unblock the agent.
	Reply func(optionId string) error
}

// Client is a high-level ACP client backed by a JSON-RPC 2.0 connection.
// It manages the lifecycle of a single ACP session.
type Client struct {
	rpc                *jsonrpc.Client
	verbose            bool
	clientCapabilities ClientCapabilities
	agentProfile       AgentProfile

	sessionId          string
	workspaceRoot      string
	agentCaps          AgentCapabilities
	negotiated         NegotiatedCapabilities
	mu                 sync.RWMutex
	sessionInfo        SessionRuntimeInfo
	fileChangeRequests map[string]struct{}

	loadingSession atomic.Bool
	loadingRoot    string
	children       subagentTree

	updateMu       sync.Mutex
	pendingUpdates []SessionUpdate
	// updatesReady signals pending updates and closes when the reader stops.
	updatesReady chan struct{}
	// permCh receives inbound permission requests from the agent.
	permCh               chan PermissionRequest
	elicitations         chan ElicitationRequest
	elicitationCompleted chan string
	gatewayMethods       []GatewayAuthMethod // guarded by mu
}

// NewClient creates an ACP client using the given reader (agent stdout) and
// writer (agent stdin).
func NewClient(r io.Reader, w io.Writer, verbose bool) *Client {
	return NewClientWithAgentProfile(r, w, verbose, AgentProfileGeneric)
}

// NewClientWithAgentProfile creates an ACP client whose initialize payload is
// limited to capabilities supported for the selected agent integration.
func NewClientWithAgentProfile(r io.Reader, w io.Writer, verbose bool, profile AgentProfile) *Client {
	return NewClientWithCapabilities(r, w, verbose, profile, ClientCapabilitiesForAgent(profile))
}

// NewClientWithCapabilities initializes the client using the selected adapter capabilities.
func NewClientWithCapabilities(r io.Reader, w io.Writer, verbose bool, profile AgentProfile, capabilities ClientCapabilities) *Client {
	c := &Client{
		rpc:                  jsonrpc.New(r, w, verbose),
		verbose:              verbose,
		clientCapabilities:   capabilities,
		agentProfile:         profile,
		updatesReady:         make(chan struct{}, 1),
		permCh:               make(chan PermissionRequest, 8),
		elicitations:         make(chan ElicitationRequest, 8),
		elicitationCompleted: make(chan string, 16),
	}
	c.registerHandlers()
	return c
}

// registerHandlers wires up the inbound handlers before Listen is called.
func (c *Client) registerHandlers() {
	c.rpc.RegisterRequestHandler("elicitation/create", c.elicit)
	c.rpc.RegisterNotificationHandler("elicitation/complete", func(raw json.RawMessage) {
		var params struct {
			ID string `json:"elicitationId"`
		}
		if json.Unmarshal(raw, &params) == nil && params.ID != "" {
			select {
			case c.elicitationCompleted <- params.ID:
			default:
			}
		}
	})

	// session/update notifications (agent→client)
	c.rpc.RegisterNotificationHandler("session/update", func(raw json.RawMessage) {
		c.handleSessionUpdate(raw)
	})

	// session/request_permission (agent→client, bidirectional RPC)
	c.rpc.RegisterRequestHandler("session/request_permission", func(ctx context.Context, raw json.RawMessage) (interface{}, error) {
		var p RequestPermissionParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("parse request_permission: %w", err)
		}

		if !c.CanInteractWithSession(p.SessionId) {
			return nil, invalidParamsError("permission request does not belong to the active session")
		}

		// We use a reply channel so the bridge can asynchronously respond.
		replyCh := make(chan string, 1)
		req := PermissionRequest{
			Params:  p,
			Context: ctx,
			Reply: func(optionId string) error {
				for _, option := range p.Options {
					if optionId == option.OptionId {
						replyCh <- optionId
						return nil
					}
				}
				replyCh <- ""
				return nil
			},
		}

		select {
		case c.permCh <- req:
		default:
			return RequestPermissionResult{Outcome: RequestPermissionOutcome{Outcome: "cancelled"}}, nil
		}

		// Wait for the reply (or context cancellation).
		select {
		case <-ctx.Done():
			return RequestPermissionResult{
				Outcome: RequestPermissionOutcome{Outcome: "cancelled"},
			}, nil
		case optionId := <-replyCh:
			if optionId == "" {
				return RequestPermissionResult{Outcome: RequestPermissionOutcome{Outcome: "cancelled"}}, nil
			}
			return RequestPermissionResult{
				Outcome: RequestPermissionOutcome{
					Outcome:  "selected",
					OptionId: optionId,
				},
			}, nil
		}
	})

	// fs/read_text_file (agent→client, bidirectional RPC)
	c.rpc.RegisterRequestHandler("fs/read_text_file", func(_ context.Context, raw json.RawMessage) (interface{}, error) {
		if !c.clientCapabilities.Filesystem.ReadTextFile {
			return nil, invalidParamsError("fs/read_text_file is disabled")
		}
		var p FsReadTextFileParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, invalidParamsError("invalid fs/read_text_file parameters")
		}
		if p.Line != nil && *p.Line == 0 {
			return nil, invalidParamsError("fs/read_text_file line must be 1-based")
		}
		root, relativePath, err := c.filesystemTarget(p.SessionId, p.Path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		data, err := root.ReadFile(relativePath)
		if err != nil {
			return nil, filesystemOperationError("read", err)
		}
		return FsReadTextFileResult{Content: selectLineRange(string(data), p.Line, p.Limit)}, nil
	})

	// fs/write_text_file (agent→client, bidirectional RPC)
	c.rpc.RegisterRequestHandler("fs/write_text_file", func(_ context.Context, raw json.RawMessage) (interface{}, error) {
		if !c.clientCapabilities.Filesystem.WriteTextFile {
			return nil, invalidParamsError("fs/write_text_file is disabled")
		}
		var p FsWriteTextFileParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, invalidParamsError("invalid fs/write_text_file parameters")
		}
		root, relativePath, err := c.filesystemTarget(p.SessionId, p.Path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		if err := root.WriteFile(relativePath, []byte(p.Content), 0644); err != nil {
			return nil, filesystemOperationError("write", err)
		}
		return FsWriteTextFileResult{}, nil
	})
}

func invalidParamsError(message string) error {
	return &jsonrpc.RPCError{Code: -32602, Message: message}
}

func filesystemOperationError(operation string, err error) error {
	if errors.Is(err, os.ErrPermission) {
		return &jsonrpc.RPCError{Code: -32000, Message: "filesystem " + operation + " denied"}
	}
	if errors.Is(err, os.ErrNotExist) {
		return &jsonrpc.RPCError{Code: -32000, Message: "filesystem path not found"}
	}
	return &jsonrpc.RPCError{Code: -32000, Message: "filesystem " + operation + " failed"}
}

func (c *Client) filesystemTarget(sessionId, path string) (*os.Root, string, error) {
	c.mu.RLock()
	owned, workspaceRoot := c.ownsSessionLocked(sessionId), c.workspaceRoot
	c.mu.RUnlock()
	if !owned || workspaceRoot == "" {
		return nil, "", invalidParamsError("filesystem request does not belong to the active session")
	}
	if path == "" || !filepath.IsAbs(path) {
		return nil, "", invalidParamsError("filesystem path must be absolute")
	}
	relativePath, err := filepath.Rel(workspaceRoot, filepath.Clean(path))
	if err != nil || relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) || filepath.IsAbs(relativePath) {
		return nil, "", invalidParamsError("filesystem path is outside the session workspace")
	}
	root, err := os.OpenRoot(workspaceRoot)
	if err != nil {
		return nil, "", filesystemOperationError("access", err)
	}
	return root, relativePath, nil
}

func selectLineRange(content string, line, limit *uint32) string {
	start := 0
	if line != nil {
		for current := uint32(1); current < *line; current++ {
			next := strings.IndexByte(content[start:], '\n')
			if next < 0 {
				return ""
			}
			start += next + 1
		}
	}
	if limit == nil {
		return content[start:]
	}
	end := start
	for current := uint32(0); current < *limit && end < len(content); current++ {
		next := strings.IndexByte(content[end:], '\n')
		if next < 0 {
			end = len(content)
			break
		}
		end += next + 1
	}
	return content[start:end]
}

func (c *Client) handleSessionUpdate(raw json.RawMessage) {
	var notification struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(raw, &notification); err != nil {
		log.Printf("[acp] session/update parse error: %v", err)
		return
	}
	update, accepted := c.routeSessionUpdate(notification.SessionID, notification.Update)
	if !accepted {
		return
	}
	if update.Kind.IsAsyncTask() && !c.clientCapabilities.supportsAIR("asyncTasks") {
		return
	}
	update.Replayed = c.loadingSession.Load()
	if update.Subagent == nil {
		c.consumeFileChangeReport(&update)
		if update.Kind == SessionUpdateKindConfigOptionUpdate {
			c.updateSessionConfigOptions(update.ConfigOptions)
		}
	}
	c.updateMu.Lock()
	// Keep task lifecycle events in the same FIFO as transcript updates. A
	// dropped completion can leave a finished turn running indefinitely.
	if len(c.pendingUpdates) >= 64 && !update.Replayed && !c.keepQueuedUpdate(update.Kind) {
		c.updateMu.Unlock()
		log.Printf("[acp] update queue full, dropping update kind=%s", update.Kind)
		return
	}
	c.pendingUpdates = append(c.pendingUpdates, update)
	select {
	case c.updatesReady <- struct{}{}:
	default:
	}
	c.updateMu.Unlock()
}

func (c *Client) keepQueuedUpdate(kind SessionUpdateKind) bool {
	switch kind {
	case SessionUpdateKindSubagentEvent, SessionUpdateKindAsyncTaskSpawned, SessionUpdateKindAsyncTaskProgress, SessionUpdateKindAsyncTaskStateUpdate, SessionUpdateKindCursorUpdate:
		return true
	case SessionUpdateKindToolCall, SessionUpdateKindToolCallUpdate:
		// Preserve the start, ordered chunks, and completion of adapter terminals.
		return c.clientCapabilities.Meta["terminal_output_delta"] == true
	default:
		return false
	}
}

// Listen starts the read loop. It blocks until the context is cancelled or
// the underlying connection closes. Call this in a goroutine.
func (c *Client) Listen(ctx context.Context) error {
	err := c.rpc.Listen(ctx)
	close(c.updatesReady)
	return err
}

// Initialize performs the ACP handshake. Must be called before any other method.
// For ACP v1 agents that advertise authMethods, this automatically calls Authenticate
// using an advertised env-var credential when available.
func (c *Client) Initialize(ctx context.Context) error {
	params := InitializeParams{
		ProtocolVersion:    ProtocolVersion,
		ClientCapabilities: c.clientCapabilities,
	}
	raw, err := c.rpc.Call(ctx, "initialize", params)
	if err != nil {
		return fmt.Errorf("acp initialize: %w", err)
	}
	result, err := decodeInitializeV1(raw)
	if err != nil {
		return err
	}
	snapshot := result.capabilitySnapshot()
	snapshot.ClientCapabilities = &c.clientCapabilities
	c.mu.Lock()
	c.agentCaps = snapshot.AgentCapabilities
	c.negotiated = snapshot
	c.gatewayMethods = gatewayAuthMethods(c.clientCapabilities.Auth, result.AuthMethods)
	c.mu.Unlock()
	if c.verbose {
		log.Printf("[acp] initialized: protocol=%d agentCaps=%+v authMethods=%d", result.ProtocolVersion, result.AgentCapabilities, len(result.AuthMethods))
	}

	// ACP v1: if the agent advertises env-var auth methods, authenticate now.
	if methodID := pickEnvVarAuthMethod(result.AuthMethods); methodID != "" {
		if err := c.Authenticate(ctx, methodID); err != nil {
			return fmt.Errorf("acp authenticate: %w", err)
		}
	}
	return nil
}

// pickEnvVarAuthMethod returns the first env-var auth method whose environment
// variable is present. The order preserves the existing Codex preference and
// then includes the Gemini API-key method advertised by Antigravity.
func pickEnvVarAuthMethod(methods []AuthMethod) string {
	priority := []struct {
		id  string
		env string
	}{
		{"openai-api-key", "OPENAI_API_KEY"},
		{"codex-api-key", "CODEX_API_KEY"},
		{"gemini-api-key", "GEMINI_API_KEY"},
	}
	available := make(map[string]bool, len(methods))
	for _, m := range methods {
		// Antigravity currently advertises its Gemini key flow as a terminal
		// method even though it consumes GEMINI_API_KEY non-interactively.
		if m.Type == "env_var" || m.ID == "gemini-api-key" {
			available[m.ID] = true
		}
	}
	for _, p := range priority {
		if available[p.id] && os.Getenv(p.env) != "" {
			return p.id
		}
	}
	return ""
}

// Authenticate sends an "authenticate" request to the agent (ACP v1).
// methodID must be one of the IDs returned in InitializeResult.AuthMethods.
func (c *Client) Authenticate(ctx context.Context, methodID string) error {
	raw, err := c.rpc.Call(ctx, "authenticate", AuthenticateParams{MethodID: methodID})
	if err != nil {
		return fmt.Errorf("method=%s: %w", methodID, err)
	}
	var result AuthenticateResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("method=%s: parse result: %w", methodID, err)
	}
	if c.verbose {
		log.Printf("[acp] authenticated: method=%s", methodID)
	}
	return nil
}

// AgentCaps returns the capabilities reported by the agent during Initialize.
func (c *Client) AgentCaps() AgentCapabilities {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return cloneNegotiatedCapabilities(NegotiatedCapabilities{AgentCapabilities: c.agentCaps}).AgentCapabilities
}

// NewSession creates a new ACP session and stores the session ID.
func (c *Client) NewSession(ctx context.Context, cwd string, mcpServers []McpServer) error {
	return c.NewSessionWithInstructions(ctx, cwd, mcpServers, "")
}

func (c *Client) NewSessionWithInstructions(ctx context.Context, cwd string, mcpServers []McpServer, instructions string) error {
	meta, err := c.customInstructionsMeta(instructions)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(cwd) {
		return fmt.Errorf("acp session/new: cwd must be absolute")
	}
	if mcpServers == nil {
		mcpServers = []McpServer{}
	}
	params := SessionNewParams{Meta: meta,
		Cwd:        cwd,
		McpServers: mcpServers,
	}
	var result SessionNewResult
	var parseErr error
	err = c.callSessionSetup(ctx, "session/new", params, meta != nil, func(response *jsonrpc.Message) {
		if response.Error != nil {
			return
		}
		parseErr = json.Unmarshal(response.Result, &result)
		if parseErr == nil {
			c.setSessionRuntimeInfo(result.SessionId, cwd, result.Modes, result.ConfigOptions)
		}
	})
	if err != nil {
		return fmt.Errorf("acp session/new: %w", err)
	}
	if parseErr != nil {
		return fmt.Errorf("acp session/new: parse result: %w", parseErr)
	}
	c.refreshKnownModels(ctx, result.SessionId)
	if c.verbose {
		log.Printf("[acp] session created: id=%s modes=%v configOptions=%d", result.SessionId, result.Modes, len(result.ConfigOptions))
	}
	return nil
}

// SessionID returns the current session ID (set after NewSession).
func (c *Client) SessionID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sessionId
}

// SessionRuntimeInfo returns the runtime information reported by session/new or session/load.
func (c *Client) SessionRuntimeInfo() SessionRuntimeInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	info := c.sessionInfo
	info.KnownModels = append([]KnownModel(nil), info.KnownModels...)
	if c.sessionInfo.NegotiatedCapabilities != nil {
		cloned := cloneNegotiatedCapabilities(*c.sessionInfo.NegotiatedCapabilities)
		info.NegotiatedCapabilities = &cloned
	}
	return info
}

// LoadSession restores a previously created ACP session by its ID.
// Only call this when AgentCaps().LoadSession is true; otherwise fall back to NewSession.
// On success the session ID is updated; on failure (session not found, etc.) the caller
// should call NewSession to start fresh.
func (c *Client) LoadSession(ctx context.Context, sessionId, cwd string, mcpServers []McpServer) error {
	return c.LoadSessionWithInstructions(ctx, sessionId, cwd, mcpServers, "")
}

func (c *Client) LoadSessionWithInstructions(ctx context.Context, sessionId, cwd string, mcpServers []McpServer, instructions string) error {
	return c.RestoreSession(ctx, "session/load", sessionId, cwd, mcpServers, instructions, "")
}

func (c *Client) RestoreSession(ctx context.Context, method, sessionId, cwd string, mcpServers []McpServer, instructions, cursorID string) error {
	meta, err := c.customInstructionsMeta(instructions)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(cwd) {
		return fmt.Errorf("acp %s: cwd must be absolute", method)
	}
	if mcpServers == nil {
		mcpServers = []McpServer{}
	}
	params := SessionLoadParams{Meta: meta, SessionId: sessionId, Cwd: cwd, McpServers: mcpServers, CursorID: cursorID}
	c.mu.Lock()
	c.loadingRoot = sessionId
	c.children = nil
	c.mu.Unlock()
	c.loadingSession.Store(true)
	var result SessionLoadResult
	var parseErr error
	err = c.callSessionSetup(ctx, method, params, meta != nil, func(response *jsonrpc.Message) {
		defer c.loadingSession.Store(false)
		if response.Error != nil {
			return
		}
		parseErr = json.Unmarshal(response.Result, &result)
		if parseErr == nil {
			c.setSessionRuntimeInfo(sessionId, cwd, result.Modes, result.ConfigOptions)
		}
	})
	if err != nil || parseErr != nil {
		c.loadingSession.Store(false)
		c.mu.Lock()
		c.loadingRoot = ""
		c.children = nil
		c.mu.Unlock()
		c.updateMu.Lock()
		c.pendingUpdates = nil
		c.updateMu.Unlock()
		return fmt.Errorf("acp %s: %w", method, errors.Join(err, parseErr))
	}
	c.refreshKnownModels(ctx, sessionId)
	if c.verbose {
		log.Printf("[acp] session loaded: id=%s configOptions=%d", sessionId, len(result.ConfigOptions))
	}
	return nil
}

func (c *Client) setSessionRuntimeInfo(sessionId, workspaceRoot string, modes *SessionModeState, configOptions []ConfigOption) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionId != sessionId && c.loadingRoot != sessionId {
		c.children = nil
	}
	c.loadingRoot = ""
	c.sessionId = sessionId
	c.fileChangeRequests = nil
	c.workspaceRoot = filepath.Clean(workspaceRoot)
	c.sessionInfo = SessionRuntimeInfo{
		SessionId:              sessionId,
		Modes:                  modes,
		ConfigOptions:          configOptions,
		Model:                  ExtractModelFromConfigOptions(configOptions),
		NegotiatedCapabilities: negotiatedCapabilitiesPointer(c.negotiated),
	}
}

func negotiatedCapabilitiesPointer(snapshot NegotiatedCapabilities) *NegotiatedCapabilities {
	if snapshot.ProtocolVersion == 0 && len(snapshot.AgentCapabilities.state.present) == 0 && len(snapshot.AgentCapabilities.state.unknown) == 0 {
		return nil
	}
	cloned := cloneNegotiatedCapabilities(snapshot)
	return &cloned
}

func (c *Client) updateSessionConfigOptions(configOptions []ConfigOption) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionInfo.ConfigOptions = configOptions
	c.sessionInfo.Model = ExtractModelFromConfigOptions(configOptions)
}

// ExtractModelFromConfigOptions returns the most likely active model value from ACP config options.
func ExtractModelFromConfigOptions(configOptions []ConfigOption) string {
	for _, option := range configOptions {
		id := strings.ToLower(strings.TrimSpace(option.ID))
		key := strings.ToLower(strings.TrimSpace(option.Key))
		name := strings.ToLower(strings.TrimSpace(option.Name))
		category := strings.ToLower(strings.TrimSpace(option.Category))
		description := strings.ToLower(option.Description)
		if category != "model" &&
			id != "model" && id != "modelid" && id != "model_id" &&
			key != "model" && key != "modelid" && key != "model_id" &&
			name != "model" && name != "modelid" && name != "model_id" &&
			!strings.Contains(description, "model") {
			continue
		}
		for _, value := range []interface{}{option.Value, option.CurrentValue, option.Default} {
			if model := modelValueToString(value); model != "" {
				return model
			}
		}
	}
	return ""
}

func modelValueToString(value interface{}) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]interface{}:
		for _, key := range []string{"id", "model", "modelId", "name", "displayName", "value", "default"} {
			if model := modelValueToString(v[key]); model != "" {
				return model
			}
		}
	case []interface{}:
		if len(v) == 1 {
			return modelValueToString(v[0])
		}
	}
	return ""
}

// Prompt sends a text user message and returns when the agent has finished the turn.
// While the agent is working, session/update notifications are queued.
func (c *Client) Prompt(ctx context.Context, text string) (StopReason, error) {
	return c.PromptBlocks(ctx, []ContentBlock{{Type: ContentBlockTypeText, Text: text}})
}

// PromptBlocks sends an ordered multimodal prompt and returns when the agent
// has finished the turn.
func (c *Client) PromptBlocks(ctx context.Context, prompt []ContentBlock) (StopReason, error) {
	result, err := c.PromptWithResult(ctx, prompt)
	return result.StopReason, err
}

// PromptWithResult retains extension metadata on the terminal response.
func (c *Client) PromptWithResult(ctx context.Context, prompt []ContentBlock) (PromptResult, error) {
	sessionId := c.SessionID()
	if sessionId == "" {
		return PromptResult{}, fmt.Errorf("acp: no active session; call NewSession first")
	}
	if len(prompt) == 0 {
		return PromptResult{}, fmt.Errorf("acp: prompt must contain at least one content block")
	}
	params := PromptParams{
		SessionId: sessionId,
		Prompt:    prompt,
	}
	defer c.requestFileChanges(&params)()
	raw, err := c.rpc.Call(ctx, "session/prompt", params)
	if err != nil {
		return PromptResult{StopReason: StopReasonCancelled}, fmt.Errorf("acp session/prompt: %w", err)
	}
	var result PromptResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return PromptResult{}, fmt.Errorf("acp session/prompt: parse result: %w", err)
	}
	return result, nil
}

// SetSessionConfigOption changes a runtime session configuration option.
func (c *Client) SetSessionConfigOption(ctx context.Context, params SessionSetConfigOptionParams) (SessionSetConfigOptionResult, error) {
	sessionId := c.SessionID()
	if sessionId == "" {
		return SessionSetConfigOptionResult{}, fmt.Errorf("acp: no active session; call NewSession first")
	}
	params.SessionId = sessionId
	raw, err := c.rpc.Call(ctx, "session/set_config_option", params)
	if err != nil {
		return SessionSetConfigOptionResult{}, fmt.Errorf("acp session/set_config_option: %w", err)
	}
	var result SessionSetConfigOptionResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return SessionSetConfigOptionResult{}, fmt.Errorf("acp session/set_config_option: parse result: %w", err)
	}
	c.updateSessionConfigOptions(result.ConfigOptions)
	return result, nil
}

func (c *Client) StopAsyncTask(ctx context.Context, taskID string) (json.RawMessage, error) {
	params := map[string]string{"sessionId": c.SessionID(), "asyncTaskId": taskID}
	raw, err := c.rpc.Call(ctx, "_session/async_task/stop", params)
	if err != nil {
		return nil, err
	}
	var result struct {
		Stopped bool `json:"stopped"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("invalid async task stop result: %w", err)
	}
	if !result.Stopped {
		return nil, errors.New("adapter did not stop the async task")
	}
	return raw, nil
}

// Cancel sends a session/cancel notification to abort the current turn.
func (c *Client) Cancel(ctx context.Context) error {
	sessionId := c.SessionID()
	if sessionId == "" {
		return nil
	}
	return c.rpc.Notify("session/cancel", SessionCancelParams{SessionId: sessionId})
}

// UpdatesReady signals that TakeUpdates can drain the queue. On close the
// consumer should take the final batch before exiting.
func (c *Client) UpdatesReady() <-chan struct{} {
	return c.updatesReady
}

// TakeUpdates removes the current batch of notifications in wire order.
// The bridge is the sole consumer.
func (c *Client) TakeUpdates() []SessionUpdate {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	select {
	case <-c.updatesReady:
	default:
	}
	updates := c.pendingUpdates
	c.pendingUpdates = nil
	return updates
}

// PermissionRequests returns a channel that receives inbound permission
// requests from the agent.
func (c *Client) PermissionRequests() <-chan PermissionRequest {
	return c.permCh
}
