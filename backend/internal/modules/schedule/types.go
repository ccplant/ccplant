package schedule

import (
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// ScheduleStatus defines the current status of a schedule
type ScheduleStatus string

const (
	// ScheduleStatusActive indicates the schedule is active and will execute
	ScheduleStatusActive ScheduleStatus = "active"
	// ScheduleStatusPaused indicates the schedule is paused
	ScheduleStatusPaused ScheduleStatus = "paused"
	// ScheduleStatusCompleted indicates a one-time schedule has completed
	ScheduleStatusCompleted ScheduleStatus = "completed"
)

// Schedule represents a scheduled session configuration
type Schedule struct {
	resourceVersion string
	ConfigVersion   uint64 `json:"config_version,omitempty"`

	// ID is the unique identifier for the schedule
	ID string `json:"id"`
	// Name is a human-readable name for the schedule
	Name string `json:"name"`
	// UserID is the ID of the user who created the schedule
	UserID string `json:"user_id"`
	// Scope defines the ownership scope ("user" or "team"). Defaults to "user".
	Scope entities.ResourceScope `json:"scope,omitempty"`
	// TeamID is the team identifier (e.g., "org/team-slug") when Scope is "team"
	TeamID string `json:"team_id,omitempty"`
	// UserTeams is the list of GitHub team slugs the creating user belonged to at
	// schedule creation time (e.g., ["org/team-a", "org/team-b"]).
	// Used by the worker to inject team-level settings (Bedrock credentials, etc.)
	// when executing user-scoped schedules without an HTTP request context.
	UserTeams []string `json:"user_teams,omitempty"`
	// Status is the current status of the schedule
	Status ScheduleStatus `json:"status"`
	// Labels are resource metadata used for grouping. They never affect authorization.
	Labels map[string]string `json:"labels,omitempty"`

	// ScheduledAt is the time when the schedule should first execute (optional)
	// If set without CronExpr, this is a one-time schedule
	// If set with CronExpr, execution starts from this time
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`

	// CronExpr is the cron expression for recurring execution (optional)
	// Standard cron format: minute hour day-of-month month day-of-week
	// Example: "0 9 * * 1-5" (weekdays at 9:00 AM)
	CronExpr string `json:"cron_expr,omitempty"`

	// Timezone is the IANA timezone for schedule evaluation (default: UTC)
	Timezone string `json:"timezone,omitempty"`

	// SessionConfig contains the configuration for creating sessions
	SessionConfig SessionConfig `json:"session_config"`

	// LastExecution contains the most recent execution record
	LastExecution    *ExecutionRecord  `json:"last_execution,omitempty"`
	ExecutionHistory []ExecutionRecord `json:"execution_history,omitempty"`
	PendingExecution *PendingExecution `json:"pending_execution,omitempty"`
	// ManualExecutions holds independent reservations keyed by execution ID.
	ManualExecutions map[string]*PendingExecution `json:"manual_executions,omitempty"`

	// NextExecutionAt is the calculated next execution time
	NextExecutionAt *time.Time `json:"next_execution_at,omitempty"`

	// ExecutionCount is the total number of executions
	ExecutionCount int `json:"execution_count"`

	// CreatedAt is when the schedule was created
	CreatedAt time.Time `json:"created_at"`

	// UpdatedAt is when the schedule was last updated
	UpdatedAt time.Time `json:"updated_at"`
}

// ExecutionLeaseDuration is the time allowed before a claim can be recovered.
const ExecutionLeaseDuration = 5 * time.Minute

type PendingExecution struct {
	ConfigVersion uint64 `json:"config_version,omitempty"`
	// AwaitingStart is consumed durably before dispatch. Legacy claims lack
	// this field and may already have dispatched.
	Manual        bool      `json:"manual,omitempty"`
	AwaitingStart bool      `json:"awaiting_start,omitempty"`
	ExecutionID   string    `json:"execution_id"`
	SessionID     string    `json:"session_id"`
	ClaimedAt     time.Time `json:"claimed_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// SessionConfig contains session creation parameters
type SessionConfig struct {
	// Environment variables to set for the session
	Environment map[string]string `json:"environment,omitempty"`
	// Tags for the session (including repository info)
	Tags map[string]string `json:"tags,omitempty"`
	// Params contains session parameters like initial message
	Params *entities.SessionParams `json:"params,omitempty"`
	// ReuseSession controls whether schedule executions share the same reuse tags.
	// When false, each execution receives a unique schedule_execution_time tag.
	// Session lookup and message delivery are always delegated to /start.
	ReuseSession bool `json:"reuse_session,omitempty"`
	// ReuseMessage is the message sent to the reused session when ReuseSession is true.
	// Falls back to Params.Message when empty.
	ReuseMessage string `json:"reuse_message,omitempty"`
	// SessionProfileID is an optional reference to a SessionProfile.
	// When set, the profile's config is used as a base; explicit fields override it.
	SessionProfileID string `json:"session_profile_id,omitempty"`
}

const ScheduleExecutionTimeTag = "schedule_execution_time"

// SessionTags returns the complete tag set sent to /start. A non-reusable
// execution includes its execution time, making its reuse lookup unique while
// keeping the reuse decision in the shared /start implementation.
func (c SessionConfig) SessionTags(scheduleID, scheduleName string, executedAt time.Time) map[string]string {
	tags := make(map[string]string, len(c.Tags)+3)
	for key, value := range c.Tags {
		tags[key] = value
	}
	tags["schedule_id"] = scheduleID
	tags["schedule_name"] = scheduleName
	if !c.ReuseSession {
		tags[ScheduleExecutionTimeTag] = executedAt.UTC().Format(time.RFC3339Nano)
	}
	return tags
}

// EffectiveReuseMessage returns the message delivered to a reused session.
// The initial schedule message is the documented fallback when no dedicated
// reuse message was configured.
func (c SessionConfig) EffectiveReuseMessage() string {
	if c.ReuseMessage != "" {
		return c.ReuseMessage
	}
	if c.Params != nil {
		return c.Params.Message
	}
	return ""
}

// ExecutionRecord represents a single execution attempt
type ExecutionRecord struct {
	ExecutionID string `json:"execution_id,omitempty"`
	// ExecutedAt is when the execution was attempted
	ExecutedAt time.Time `json:"executed_at"`
	// SessionID is the ID of the created or reused session (if successful)
	SessionID string `json:"session_id,omitempty"`
	// Status is the result of the execution: "success", "failed", or "skipped"
	Status string `json:"status"`
	// Error contains the error message if execution failed
	Error string `json:"error,omitempty"`
	// SessionReused indicates whether an existing session was reused instead of creating a new one
	SessionReused bool `json:"session_reused,omitempty"`
	// Retryable is true only when a concrete session reached a known terminal
	// runtime failure. Unknown dispatch outcomes remain non-retryable.
	Retryable bool `json:"retryable,omitempty"`
}

// GetScope returns the resource scope, defaulting to "user" if not set
func (s *Schedule) GetScope() entities.ResourceScope {
	if s.Scope == "" {
		return entities.ScopeUser
	}
	return s.Scope
}

// IsOneTime returns true if this is a one-time schedule (no recurring)
func (s *Schedule) IsOneTime() bool {
	return s.ScheduledAt != nil && s.CronExpr == ""
}

// IsRecurring returns true if this is a recurring schedule
func (s *Schedule) IsRecurring() bool {
	return s.CronExpr != ""
}

// IsDue checks if the schedule is due for execution at the given time
func (s *Schedule) IsDue(now time.Time) bool {
	if s.Status != ScheduleStatusActive {
		return false
	}

	if s.NextExecutionAt == nil {
		return false
	}

	return !now.Before(*s.NextExecutionAt)
}

// Validate checks if the schedule is valid
func (s *Schedule) Validate() error {
	if s.ID == "" {
		return ErrInvalidSchedule{Field: "id", Message: "id is required"}
	}
	if s.Name == "" {
		return ErrInvalidSchedule{Field: "name", Message: "name is required"}
	}
	if s.UserID == "" {
		return ErrInvalidSchedule{Field: "user_id", Message: "user_id is required"}
	}
	if s.ScheduledAt == nil && s.CronExpr == "" {
		return ErrInvalidSchedule{Field: "schedule", Message: "either scheduled_at or cron_expr must be set"}
	}
	return nil
}

// ErrInvalidSchedule represents a validation error
type ErrInvalidSchedule struct {
	Field   string
	Message string
}

func (e ErrInvalidSchedule) Error() string {
	return "invalid schedule: " + e.Field + ": " + e.Message
}

// ErrScheduleNotFound is returned when a schedule is not found
type ErrScheduleNotFound struct {
	ID string
}

func (e ErrScheduleNotFound) Error() string {
	return "schedule not found: " + e.ID
}
