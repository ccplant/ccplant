package repositories

import (
	"context"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

const (
	SessionRouteTransportDirectRuntime = "direct_session_runtime"
)

// SessionRoute holds routing information for proxying session requests to an external session manager (External Session Manager).
// It also stores metadata used when listing ESM-created sessions.
type SessionRoute struct {
	ResumeRetried   bool
	LastSavedAt     time.Time
	ResumeFailure   string
	LastSuspendedAt time.Time
	AllocationID    string
	// Revision binds an update to the stored snapshot. Nil identifies a new route.
	Revision         *SessionRouteRevision `json:"-"`
	SessionID        string                // 親プロキシ's session ID (user-facing)
	RemoteSessionID  string                // External Session Manager's session ID
	ManagerID        string                // External Session Manager registration ID
	HMACSecret       string                // HMAC secret for authenticating requests to External Session Manager
	Transport        string                // direct_session_runtime for external runtimes; empty for local aliases
	RuntimeTokenHash string                // SHA-256 hash of the per-generation runtime bearer token
	Generation       int64                 // Fences stale Session Pods after replacement
	// Metadata for session listing
	UserID                  string
	Scope                   string
	TeamID                  string
	Pool                    string // Stable pool dimension retained after allocation cleanup.
	WorkloadIdentityProfile string
	WorkloadIdentityTeamID  string
	Tags                    map[string]string
	StartedAt               time.Time
	AgentType               string
	InitialMessage          string // The initial message/prompt for the session (shown as description)
	Annotations             entities.SessionAnnotations
	Status                  string // Last status confirmed by the allocated session runtime
	StatusUpdatedAt         time.Time
	// DeletionRequestID identifies the durable manager command that must finish
	// before this route can be removed from the user-visible session list.
	DeletionRequestID string
	ContextTemplateID string
	// SettingsName and AuthorizedSecretIDs are the server-resolved capability
	// carried by this session. They are persisted with the route so any API
	// replica can enforce settings-secret reads without trusting caller input.
	SettingsName               string
	AuthorizedSecretIDs        []string
	AuthorizedSecretReferences []entities.ProfileSecretReference
	// Sandbox is the immutable runtime sandbox configuration resolved before
	// allocation. Keeping it on the public route lets API replicas authorize and
	// describe execution-plane observations without re-reading a mutable profile.
	Sandbox *SessionSandboxRuntime
}

type SessionRouteRevision struct {
	ResourceVersion string
	Status          string
	StatusUpdatedAt time.Time
}

// RemoteProvisionSettingsBuilder is an optional interface that SessionManager implementations
// may provide to build fully-resolved provision settings for forwarding to an external session
// manager (External Session Manager). 親プロキシ calls this to embed all resolved settings (env vars, Bedrock config,
// MCP servers, OAuth token, etc.) so that External Session Manager can create the session without needing to
// re-resolve secrets from its own cluster.
type RemoteProvisionSettingsBuilder interface {
	// BuildRemoteProvisionSettings resolves the full session settings (base → team → user layers)
	// and returns a SessionSettings struct with all values embedded, ready for forwarding.
	BuildRemoteProvisionSettings(ctx context.Context, sessionID string, req *entities.RunServerRequest) (*sessionsettings.SessionSettings, error)
}

// SessionRouteRepository persists and retrieves session routing information
type SessionRouteRepository interface {
	// Save creates a route or conditionally updates a previously read revision.
	Save(ctx context.Context, route *SessionRoute) error
	// Get retrieves routing information for the given session ID; returns nil, nil if not found
	Get(ctx context.Context, sessionID string) (*SessionRoute, error)
	// List retrieves all session routes; if userID is non-empty, only routes for that user are returned
	List(ctx context.Context, userID string) ([]*SessionRoute, error)
	// Delete removes routing information for the given session ID
	Delete(ctx context.Context, sessionID string) error
}

// SessionRouteFilter identifies the small route subset needed by trigger
// reuse. Implementations should push these fields into their storage query.
type SessionRouteFilter struct {
	UserID  string
	Scope   string
	TeamID  string
	TeamIDs []string
	Tags    map[string]string
}

// FilteredSessionRouteRepository is implemented by repositories that can
// avoid loading every route for a tag-based reuse lookup.
type FilteredSessionRouteRepository interface {
	ListFiltered(ctx context.Context, filter SessionRouteFilter) ([]*SessionRoute, error)
}

func (r *SessionRoute) CredentialRouteOwner(managerID, sessionID string) string {
	if r == nil || r.ManagerID != managerID || (r.SessionID != sessionID && r.RemoteSessionID != sessionID) {
		return ""
	}
	return r.UserID
}

func (r *SessionRoute) CredentialRuntimeHash() string {
	if r == nil {
		return ""
	}
	return r.RuntimeTokenHash
}
