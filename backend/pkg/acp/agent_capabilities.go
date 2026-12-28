package acp

import (
	"bytes"
	"encoding/json"
)

// objectState retains fields that this version of ccplant does not understand,
// plus the presence/null state of known fields whose zero value is meaningful.
// ACP adds non-breaking capabilities over time, so discarding an unknown field
// during decode would make the negotiated snapshot unsafe to forward to a UI.
type objectState struct {
	unknown map[string]json.RawMessage
	present map[string]bool
	null    map[string]bool
}

func decodeObject(data []byte, dst interface{}, known ...string) (objectState, error) {
	if err := json.Unmarshal(data, dst); err != nil {
		return objectState{}, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return objectState{}, err
	}
	state := objectState{
		unknown: make(map[string]json.RawMessage),
		present: make(map[string]bool),
		null:    make(map[string]bool),
	}
	knownSet := make(map[string]struct{}, len(known))
	for _, key := range known {
		knownSet[key] = struct{}{}
	}
	for key, value := range raw {
		if _, ok := knownSet[key]; ok {
			state.present[key] = true
			state.null[key] = bytes.Equal(bytes.TrimSpace(value), []byte("null"))
			continue
		}
		state.unknown[key] = append(json.RawMessage(nil), value...)
	}
	return state, nil
}

func (s objectState) object() map[string]interface{} {
	result := make(map[string]interface{}, len(s.unknown))
	for key, value := range s.unknown {
		result[key] = json.RawMessage(append([]byte(nil), value...))
	}
	return result
}

func (s objectState) has(key string) bool { return s.present[key] }

func putNullable(result map[string]interface{}, state objectState, key string, value interface{}, set bool) {
	if !set && !state.has(key) {
		return
	}
	if state.null[key] && !set {
		result[key] = nil
		return
	}
	result[key] = value
}

func rawCapabilitySupported(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("false")) {
		return false
	}
	return true
}

// CapabilityMarker represents ACP's presence-based `{}` capability markers.
// Unknown marker options and metadata are retained for forward compatibility.
type CapabilityMarker struct {
	Meta  map[string]json.RawMessage `json:"_meta,omitempty"`
	state objectState
}

func (c *CapabilityMarker) UnmarshalJSON(data []byte) error {
	type wire struct {
		Meta map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "_meta")
	if err != nil {
		return err
	}
	c.Meta, c.state = decoded.Meta, state
	return nil
}

func (c CapabilityMarker) MarshalJSON() ([]byte, error) {
	result := c.state.object()
	putNullable(result, c.state, "_meta", c.Meta, c.Meta != nil)
	return json.Marshal(result)
}

// PromptCapabilities are the content blocks accepted by session/prompt.
type PromptCapabilities struct {
	Image           bool                       `json:"image,omitempty"`
	Audio           bool                       `json:"audio,omitempty"`
	EmbeddedContext bool                       `json:"embeddedContext,omitempty"`
	Meta            map[string]json.RawMessage `json:"_meta,omitempty"`
	state           objectState
}

func (c *PromptCapabilities) UnmarshalJSON(data []byte) error {
	type wire struct {
		Image           bool                       `json:"image,omitempty"`
		Audio           bool                       `json:"audio,omitempty"`
		EmbeddedContext bool                       `json:"embeddedContext,omitempty"`
		Meta            map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "image", "audio", "embeddedContext", "_meta")
	if err != nil {
		return err
	}
	c.Image, c.Audio, c.EmbeddedContext, c.Meta, c.state = decoded.Image, decoded.Audio, decoded.EmbeddedContext, decoded.Meta, state
	return nil
}

func (c PromptCapabilities) MarshalJSON() ([]byte, error) {
	result := c.state.object()
	if c.Image || c.state.has("image") {
		result["image"] = c.Image
	}
	if c.Audio || c.state.has("audio") {
		result["audio"] = c.Audio
	}
	if c.EmbeddedContext || c.state.has("embeddedContext") {
		result["embeddedContext"] = c.EmbeddedContext
	}
	putNullable(result, c.state, "_meta", c.Meta, c.Meta != nil)
	return json.Marshal(result)
}

// McpCapabilities describe the transports the agent accepts for MCP servers.
type McpCapabilities struct {
	HTTP  bool                       `json:"http,omitempty"`
	SSE   bool                       `json:"sse,omitempty"`
	Meta  map[string]json.RawMessage `json:"_meta,omitempty"`
	state objectState
}

func (c *McpCapabilities) UnmarshalJSON(data []byte) error {
	type wire struct {
		HTTP bool                       `json:"http,omitempty"`
		SSE  bool                       `json:"sse,omitempty"`
		Meta map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "http", "sse", "_meta")
	if err != nil {
		return err
	}
	c.HTTP, c.SSE, c.Meta, c.state = decoded.HTTP, decoded.SSE, decoded.Meta, state
	return nil
}

func (c McpCapabilities) MarshalJSON() ([]byte, error) {
	result := c.state.object()
	if c.HTTP || c.state.has("http") {
		result["http"] = c.HTTP
	}
	if c.SSE || c.state.has("sse") {
		result["sse"] = c.SSE
	}
	putNullable(result, c.state, "_meta", c.Meta, c.Meta != nil)
	return json.Marshal(result)
}

// Supports reports whether a named MCP transport was advertised. It also
// handles transports introduced after this ccplant build.
func (c McpCapabilities) Supports(name string) bool {
	switch name {
	case "http":
		return c.HTTP
	case "sse":
		return c.SSE
	default:
		return rawCapabilitySupported(c.state.unknown[name])
	}
}

// SessionCapabilities describes optional ACP v1 session operations.
type SessionCapabilities struct {
	List                  *CapabilityMarker          `json:"list,omitempty"`
	Delete                *CapabilityMarker          `json:"delete,omitempty"`
	AdditionalDirectories *CapabilityMarker          `json:"additionalDirectories,omitempty"`
	SystemPrompt          *CapabilityMarker          `json:"systemPrompt,omitempty"`
	Title                 *CapabilityMarker          `json:"title,omitempty"`
	Resume                *CapabilityMarker          `json:"resume,omitempty"`
	Close                 *CapabilityMarker          `json:"close,omitempty"`
	Meta                  map[string]json.RawMessage `json:"_meta,omitempty"`
	state                 objectState
}

func (c *SessionCapabilities) UnmarshalJSON(data []byte) error {
	type wire struct {
		List                  *CapabilityMarker          `json:"list,omitempty"`
		Delete                *CapabilityMarker          `json:"delete,omitempty"`
		AdditionalDirectories *CapabilityMarker          `json:"additionalDirectories,omitempty"`
		SystemPrompt          *CapabilityMarker          `json:"systemPrompt,omitempty"`
		Title                 *CapabilityMarker          `json:"title,omitempty"`
		Resume                *CapabilityMarker          `json:"resume,omitempty"`
		Close                 *CapabilityMarker          `json:"close,omitempty"`
		Meta                  map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "list", "delete", "additionalDirectories", "systemPrompt", "title", "resume", "close", "_meta")
	if err != nil {
		return err
	}
	c.List, c.Delete = decoded.List, decoded.Delete
	c.AdditionalDirectories, c.SystemPrompt, c.Title = decoded.AdditionalDirectories, decoded.SystemPrompt, decoded.Title
	c.Resume, c.Close, c.Meta, c.state = decoded.Resume, decoded.Close, decoded.Meta, state
	return nil
}

func (c SessionCapabilities) MarshalJSON() ([]byte, error) {
	result := c.state.object()
	putNullable(result, c.state, "list", c.List, c.List != nil)
	putNullable(result, c.state, "delete", c.Delete, c.Delete != nil)
	putNullable(result, c.state, "additionalDirectories", c.AdditionalDirectories, c.AdditionalDirectories != nil)
	putNullable(result, c.state, "systemPrompt", c.SystemPrompt, c.SystemPrompt != nil)
	putNullable(result, c.state, "title", c.Title, c.Title != nil)
	putNullable(result, c.state, "resume", c.Resume, c.Resume != nil)
	putNullable(result, c.state, "close", c.Close, c.Close != nil)
	putNullable(result, c.state, "_meta", c.Meta, c.Meta != nil)
	return json.Marshal(result)
}

// Supports reports whether the agent advertised a named session operation.
func (c SessionCapabilities) Supports(name string) bool {
	switch name {
	case "list":
		return c.List != nil
	case "delete":
		return c.Delete != nil
	case "additionalDirectories":
		return c.AdditionalDirectories != nil
	case "systemPrompt":
		return c.SystemPrompt != nil
	case "title":
		return c.Title != nil
	case "resume":
		return c.Resume != nil
	case "close":
		return c.Close != nil
	default:
		return rawCapabilitySupported(c.state.unknown[name])
	}
}

// AgentAuthCapabilities describes optional ACP authentication operations.
type AgentAuthCapabilities struct {
	Status *CapabilityMarker          `json:"status,omitempty"`
	Logout *CapabilityMarker          `json:"logout,omitempty"`
	Meta   map[string]json.RawMessage `json:"_meta,omitempty"`
	state  objectState
}

func (c *AgentAuthCapabilities) UnmarshalJSON(data []byte) error {
	type wire struct {
		Status *CapabilityMarker          `json:"status,omitempty"`
		Logout *CapabilityMarker          `json:"logout,omitempty"`
		Meta   map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "status", "logout", "_meta")
	if err != nil {
		return err
	}
	c.Status, c.Logout, c.Meta, c.state = decoded.Status, decoded.Logout, decoded.Meta, state
	return nil
}

func (c AgentAuthCapabilities) MarshalJSON() ([]byte, error) {
	result := c.state.object()
	putNullable(result, c.state, "status", c.Status, c.Status != nil)
	putNullable(result, c.state, "logout", c.Logout, c.Logout != nil)
	putNullable(result, c.state, "_meta", c.Meta, c.Meta != nil)
	return json.Marshal(result)
}

func (c AgentAuthCapabilities) Supports(name string) bool {
	switch name {
	case "status":
		return c.Status != nil
	case "logout":
		return c.Logout != nil
	default:
		return rawCapabilitySupported(c.state.unknown[name])
	}
}

// AgentCapabilities describes everything the ACP v1 agent advertised. Known
// standard fields are typed; extension fields remain lossless and queryable.
type AgentCapabilities struct {
	LoadSession         bool                       `json:"loadSession,omitempty"`
	PromptCapabilities  *PromptCapabilities        `json:"promptCapabilities,omitempty"`
	McpCapabilities     *McpCapabilities           `json:"mcpCapabilities,omitempty"`
	SessionCapabilities *SessionCapabilities       `json:"sessionCapabilities,omitempty"`
	Auth                *AgentAuthCapabilities     `json:"auth,omitempty"`
	Meta                map[string]json.RawMessage `json:"_meta,omitempty"`
	state               objectState
}

func (c *AgentCapabilities) UnmarshalJSON(data []byte) error {
	type wire struct {
		LoadSession         bool                       `json:"loadSession,omitempty"`
		PromptCapabilities  *PromptCapabilities        `json:"promptCapabilities,omitempty"`
		McpCapabilities     *McpCapabilities           `json:"mcpCapabilities,omitempty"`
		SessionCapabilities *SessionCapabilities       `json:"sessionCapabilities,omitempty"`
		Auth                *AgentAuthCapabilities     `json:"auth,omitempty"`
		Meta                map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "loadSession", "promptCapabilities", "mcpCapabilities", "sessionCapabilities", "auth", "_meta")
	if err != nil {
		return err
	}
	c.LoadSession, c.PromptCapabilities, c.McpCapabilities = decoded.LoadSession, decoded.PromptCapabilities, decoded.McpCapabilities
	c.SessionCapabilities, c.Auth, c.Meta, c.state = decoded.SessionCapabilities, decoded.Auth, decoded.Meta, state
	return nil
}

func (c AgentCapabilities) MarshalJSON() ([]byte, error) {
	result := c.state.object()
	if c.LoadSession || c.state.has("loadSession") {
		result["loadSession"] = c.LoadSession
	}
	putNullable(result, c.state, "promptCapabilities", c.PromptCapabilities, c.PromptCapabilities != nil)
	putNullable(result, c.state, "mcpCapabilities", c.McpCapabilities, c.McpCapabilities != nil)
	putNullable(result, c.state, "sessionCapabilities", c.SessionCapabilities, c.SessionCapabilities != nil)
	putNullable(result, c.state, "auth", c.Auth, c.Auth != nil)
	putNullable(result, c.state, "_meta", c.Meta, c.Meta != nil)
	return json.Marshal(result)
}

// SupportsExtension reports support for a top-level capability extension such
// as providers. Unknown extensions are intentionally available to callers.
func (c AgentCapabilities) SupportsExtension(name string) bool {
	return rawCapabilitySupported(c.state.unknown[name])
}

func (c AgentCapabilities) populated() bool {
	return c.LoadSession || c.PromptCapabilities != nil || c.McpCapabilities != nil ||
		c.SessionCapabilities != nil || c.Auth != nil || c.Meta != nil ||
		len(c.state.present) > 0 || len(c.state.unknown) > 0
}

// AuthMethod describes either agent-owned or terminal ACP authentication.
type AuthMethod struct {
	ID          string                     `json:"id"`
	Type        string                     `json:"type,omitempty"`
	Name        string                     `json:"name,omitempty"`
	Description string                     `json:"description,omitempty"`
	Args        []string                   `json:"args,omitempty"`
	Env         map[string]string          `json:"env,omitempty"`
	Meta        map[string]json.RawMessage `json:"_meta,omitempty"`
	state       objectState
}

func (m *AuthMethod) UnmarshalJSON(data []byte) error {
	type wire struct {
		ID          string                     `json:"id"`
		Type        string                     `json:"type,omitempty"`
		Name        string                     `json:"name,omitempty"`
		Description string                     `json:"description,omitempty"`
		Args        []string                   `json:"args,omitempty"`
		Env         map[string]string          `json:"env,omitempty"`
		Meta        map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "id", "type", "name", "description", "args", "env", "_meta")
	if err != nil {
		return err
	}
	m.ID, m.Type, m.Name, m.Description = decoded.ID, decoded.Type, decoded.Name, decoded.Description
	m.Args, m.Env, m.Meta, m.state = decoded.Args, decoded.Env, decoded.Meta, state
	return nil
}

func (m AuthMethod) MarshalJSON() ([]byte, error) {
	result := m.state.object()
	putNullable(result, m.state, "id", m.ID, m.ID != "")
	putNullable(result, m.state, "type", m.Type, m.Type != "")
	putNullable(result, m.state, "name", m.Name, m.Name != "")
	putNullable(result, m.state, "description", m.Description, m.Description != "")
	putNullable(result, m.state, "args", m.Args, m.Args != nil)
	putNullable(result, m.state, "env", m.Env, m.Env != nil)
	putNullable(result, m.state, "_meta", m.Meta, m.Meta != nil)
	return json.Marshal(result)
}

// AgentInfo identifies the ACP agent implementation.
type AgentInfo struct {
	Name    string                     `json:"name"`
	Title   string                     `json:"title,omitempty"`
	Version string                     `json:"version,omitempty"`
	Meta    map[string]json.RawMessage `json:"_meta,omitempty"`
	state   objectState
}

func (i *AgentInfo) UnmarshalJSON(data []byte) error {
	type wire struct {
		Name    string                     `json:"name"`
		Title   string                     `json:"title,omitempty"`
		Version string                     `json:"version,omitempty"`
		Meta    map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "name", "title", "version", "_meta")
	if err != nil {
		return err
	}
	i.Name, i.Title, i.Version, i.Meta, i.state = decoded.Name, decoded.Title, decoded.Version, decoded.Meta, state
	return nil
}

func (i AgentInfo) MarshalJSON() ([]byte, error) {
	result := i.state.object()
	putNullable(result, i.state, "name", i.Name, i.Name != "")
	putNullable(result, i.state, "title", i.Title, i.Title != "")
	putNullable(result, i.state, "version", i.Version, i.Version != "")
	putNullable(result, i.state, "_meta", i.Meta, i.Meta != nil)
	return json.Marshal(result)
}

// InitializeResult is the response to initialize. Unknown top-level response
// extensions are retained just like unknown capability fields.
type InitializeResult struct {
	ProtocolVersion   int                        `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities          `json:"agentCapabilities,omitempty"`
	AuthMethods       []AuthMethod               `json:"authMethods,omitempty"`
	AgentInfo         *AgentInfo                 `json:"agentInfo,omitempty"`
	Meta              map[string]json.RawMessage `json:"_meta,omitempty"`
	state             objectState
}

func (r *InitializeResult) UnmarshalJSON(data []byte) error {
	type wire struct {
		ProtocolVersion   int                        `json:"protocolVersion"`
		AgentCapabilities AgentCapabilities          `json:"agentCapabilities,omitempty"`
		AuthMethods       []AuthMethod               `json:"authMethods,omitempty"`
		AgentInfo         *AgentInfo                 `json:"agentInfo,omitempty"`
		Meta              map[string]json.RawMessage `json:"_meta,omitempty"`
	}
	var decoded wire
	state, err := decodeObject(data, &decoded, "protocolVersion", "agentCapabilities", "authMethods", "agentInfo", "_meta")
	if err != nil {
		return err
	}
	r.ProtocolVersion, r.AgentCapabilities, r.AuthMethods = decoded.ProtocolVersion, decoded.AgentCapabilities, decoded.AuthMethods
	r.AgentInfo, r.Meta, r.state = decoded.AgentInfo, decoded.Meta, state
	return nil
}

func (r InitializeResult) MarshalJSON() ([]byte, error) {
	result := r.state.object()
	result["protocolVersion"] = r.ProtocolVersion
	if r.state.has("agentCapabilities") || r.AgentCapabilities.populated() {
		result["agentCapabilities"] = r.AgentCapabilities
	}
	putNullable(result, r.state, "authMethods", r.AuthMethods, r.AuthMethods != nil)
	putNullable(result, r.state, "agentInfo", r.AgentInfo, r.AgentInfo != nil)
	putNullable(result, r.state, "_meta", r.Meta, r.Meta != nil)
	return json.Marshal(result)
}

// NegotiatedCapabilities is the immutable, session-scoped view of the
// initialize negotiation exposed by the bridge API for feature gating.
type NegotiatedCapabilities struct {
	ProtocolVersion    int                        `json:"protocolVersion"`
	AgentCapabilities  AgentCapabilities          `json:"agentCapabilities"`
	ClientCapabilities *ClientCapabilities        `json:"clientCapabilities,omitempty"`
	AgentInfo          *AgentInfo                 `json:"agentInfo,omitempty"`
	Meta               map[string]json.RawMessage `json:"_meta,omitempty"`
}

func (r InitializeResult) capabilitySnapshot() NegotiatedCapabilities {
	snapshot := NegotiatedCapabilities{
		ProtocolVersion:   r.ProtocolVersion,
		AgentCapabilities: r.AgentCapabilities,
		AgentInfo:         r.AgentInfo,
		Meta:              r.Meta,
	}
	return cloneNegotiatedCapabilities(snapshot)
}

func cloneNegotiatedCapabilities(in NegotiatedCapabilities) NegotiatedCapabilities {
	raw, err := json.Marshal(in)
	if err != nil {
		return NegotiatedCapabilities{}
	}
	var out NegotiatedCapabilities
	if err := json.Unmarshal(raw, &out); err != nil {
		return NegotiatedCapabilities{}
	}
	return out
}
