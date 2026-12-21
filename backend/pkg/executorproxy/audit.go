package executorproxy

import "time"

const AuditPath = "/internal/executor-audit-events"
const MaxAuditPayload = 512 << 10

// AuditEvent describes a shell invocation before the executor starts it.
type AuditEvent struct {
	ID        string    `json:"id"`
	StartedAt time.Time `json:"started_at"`
	Directory string    `json:"directory"`
	Args      []string  `json:"args,omitempty"`
}
