package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

var ErrWorkspaceSnapshotsDisabled = errors.New("workspace snapshots are disabled")

// SessionResumePreparer persists parent-owned settings needed to recreate a
// suspended workload. Stock runners receive these settings directly from the
// parent and therefore may not have a local restart Secret yet.
type SessionResumePreparer interface {
	PrepareSessionResume(context.Context, string, *sessionsettings.SessionSettings) error
}

// Message represents a message in a conversation
type Message struct {
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
}

type SessionStatusEvent struct {
	SessionID string    `json:"session_id"`
	Status    string    `json:"status"`
	Timestamp time.Time `json:"timestamp"`
}

type SessionMessageEvent struct {
	SessionID string    `json:"session_id"`
	Timestamp time.Time `json:"timestamp"`
}

type SessionStatusWatcher interface {
	SubscribeStatusEvents() (<-chan SessionStatusEvent, func())
}

type SessionMessageWatcher interface {
	SubscribeMessageEvents(sessionID string) (<-chan SessionMessageEvent, func())
}

// SessionManager manages the lifecycle of sessions
type SessionManager interface {
	// CreateSession creates a new session and starts it
	CreateSession(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error)

	// GetSession returns a session by ID, nil if not found
	GetSession(id string) entities.Session

	// ListSessions returns all sessions matching the filter
	ListSessions(filter entities.SessionFilter) []entities.Session

	// DeleteSession stops and removes a session
	DeleteSession(id string) error

	// SendMessage sends a message to an existing session
	SendMessage(ctx context.Context, id string, message string) error

	// StopAgent sends a stop signal (Ctrl+C) to the running agent in the session
	StopAgent(ctx context.Context, id string) error

	// GetMessages retrieves conversation history from a session
	GetMessages(ctx context.Context, id string) ([]Message, error)

	// Shutdown gracefully stops all sessions
	Shutdown(timeout time.Duration) error
}

// SessionContextLister is the error-preserving session list capability used by
// background reconcilers. Implementations backed by a remote manager must not
// collapse an unavailable manager into an empty list.
type SessionContextLister interface {
	ListSessionsContext(context.Context, entities.SessionFilter) ([]entities.Session, error)
}

// SessionTagUpdater persists a partial tag update for an existing session.
// Implementations must preserve tags that are not present in the update.
type SessionTagUpdater interface {
	UpdateSessionTags(context.Context, string, map[string]string) error
}

// SessionWorkloadEnsurer is implemented by managers that can lazily recreate
// a missing runtime while retaining the same logical session ID.
type SessionWorkloadEnsurer interface {
	// EnsureSessionWorkload returns restoring=true while the workload is being
	// created or is not ready yet. A missing canonical session is an error.
	EnsureSessionWorkload(ctx context.Context, id string) (session entities.Session, restoring bool, err error)
}

// RunningSessionWorkloadChecker validates access to an existing workload
// without restoring it. Managers that normally restore on access can implement it.
type RunningSessionWorkloadChecker interface {
	CheckRunningSessionWorkload(ctx context.Context, id string) error
}

// SessionSuspender is implemented by managers that can checkpoint, when
// required by their persistence policy, and suspend a session workload.
type SessionSuspender interface {
	SuspendSession(ctx context.Context, id string) error
}

// SessionCheckpointer persists the current ACP conversation and workspace state.
type SessionCheckpointer interface {
	CheckpointSessionState(ctx context.Context, id string) error
}

// SessionContextSnapshotCreator checkpoints a session directly under an
// immutable template snapshot ID. This lets volume-backed sessions export a
// portable copy without changing their normal persistence backend.
type SessionContextSnapshotCreator interface {
	CreateSessionContextSnapshot(ctx context.Context, sessionID, snapshotID string) error
}

// SessionContextSnapshotManager owns reusable snapshots in the execution
// plane's persistence backend. Remote managers implement this capability so
// the parent API never needs the execution plane's S3 credentials.
type SessionContextSnapshotManager interface {
	CreateSessionContextSnapshot(ctx context.Context, sessionID, snapshotID string) error
	DeleteSessionContextSnapshot(ctx context.Context, snapshotID string) error
}

// SandboxDomains is execution-plane network-filter state for a session.
type SandboxDomains struct {
	Allowed []string `json:"allowed"`
	Denied  []string `json:"denied"`
}

// SessionSandboxRuntime is the immutable sandbox configuration applied to a
// running session. The provider's bool result distinguishes unknown metadata
// (for example during a rolling upgrade) from a known disabled sandbox.
type SessionSandboxRuntime struct {
	Enabled       bool   `json:"enabled"`
	CountMode     bool   `json:"count_mode"`
	PolicyID      string `json:"policy_id,omitempty"`
	PolicyVersion string `json:"policy_version,omitempty"`
}

type SessionSandboxRuntimeProvider interface {
	SandboxRuntime() (SessionSandboxRuntime, bool)
}

// SessionSandboxDomainReader is implemented by session managers that can
// query their runtime's network filter.
type SessionSandboxDomainReader interface {
	GetSessionSandboxDomains(ctx context.Context, id string) (*SandboxDomains, error)
}

// SessionToucher updates execution-plane activity timestamps after a proxied
// message. The API calls this capability instead of mutating Kubernetes state.
type SessionToucher interface {
	TouchSession(ctx context.Context, id string, at time.Time) error
}

// SessionRestarter atomically holds a workload, checkpoints it and applies complete settings.
type SessionRestarter interface {
	ValidateSessionRestart(context.Context, string, *sessionsettings.SessionSettings) error
	CurrentSessionSettings(context.Context, string) (*sessionsettings.SessionSettings, error)
	RestartSession(context.Context, string, string, *sessionsettings.SessionSettings) error
	PauseSession(context.Context, string) error
}
