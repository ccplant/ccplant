package sessionsettings

// RuntimeLifecycle is an internal command reference. Settings are populated
// only in the authenticated Runner response, never in the durable control queue.
type RuntimeLifecycle struct {
	Operation    string           `json:"operation"`
	Generation   int64            `json:"generation"`
	AllocationID string           `json:"allocation_id"`
	RequestID    string           `json:"request_id"`
	Settings     *SessionSettings `json:"settings,omitempty"`
}

const RuntimeLifecyclePath = "/internal/runtime-lifecycle"
