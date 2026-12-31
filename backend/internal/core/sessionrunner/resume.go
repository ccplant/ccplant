package sessionrunner

import "time"

// ResumeProbe is issued by the parent for one overdue transition and echoed
// with a fresh Kubernetes observation on the next manager heartbeat.
type ResumeProbe struct {
	AllocationID string
	Generation   int64
	Since        time.Time
	UID          string
	Reason       string
	Missing      bool
}
