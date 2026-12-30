package entities

// Canonical public session statuses. Runtime-only "stable" is normalized to
// active before it crosses a session-manager boundary.
const (
	SessionStatusCreating    = "creating"
	SessionStatusStarting    = "starting"
	SessionStatusActive      = "active"
	SessionStatusRunning     = "running"
	SessionStatusSuspending  = "suspending"
	SessionStatusSuspended   = "suspended"
	SessionStatusResuming    = "resuming"
	SessionStatusTerminating = "terminating"
	SessionStatusTerminated  = "terminated"
	SessionStatusStopped     = "stopped"
	SessionStatusUnhealthy   = "unhealthy"
	SessionStatusError       = "error"
	SessionStatusTimeout     = "timeout"
	SessionStatusUnknown     = "unknown"
)

// NormalizeSessionStatus maps runtime vocabulary to the public session
// vocabulary and rejects values that consumers cannot interpret safely.
func NormalizeSessionStatus(status string) (string, bool) {
	if status == "stable" {
		return SessionStatusActive, true
	}
	switch status {
	case SessionStatusCreating,
		SessionStatusStarting,
		SessionStatusActive,
		SessionStatusRunning,
		SessionStatusSuspending,
		SessionStatusSuspended,
		SessionStatusResuming,
		SessionStatusTerminating,
		SessionStatusTerminated,
		SessionStatusStopped,
		SessionStatusUnhealthy,
		SessionStatusError,
		SessionStatusTimeout,
		SessionStatusUnknown:
		return status, true
	default:
		return "", false
	}
}

// ManagerHeartbeatStatus reports workload lifecycle and health only.
// Keep the session ID in session_statuses even for an empty result: the
// parent uses the keys for orphan detection and skips empty status updates.
// Only the runtime knows whether the agent is idle or processing a turn.
func ManagerHeartbeatStatus(status string) string {
	switch status {
	case SessionStatusCreating, SessionStatusStarting,
		SessionStatusSuspending, SessionStatusSuspended, SessionStatusResuming,
		SessionStatusTerminating, SessionStatusTerminated, SessionStatusStopped,
		SessionStatusUnhealthy, SessionStatusError, SessionStatusTimeout:
		return status
	default:
		return ""
	}
}
