package codexauth

import (
	"context"
	"errors"
	"time"
)

var (
	ErrAttemptNotFound = errors.New("codex device auth attempt not found")
	ErrAttemptConflict = errors.New("auth attempt transition rejected")
	ErrWorkerToken     = errors.New("auth worker token rejected")
	ErrAttemptActive   = errors.New("codex device auth attempt already active")
)

const (
	StatusStarting       = "starting"
	StatusWaitingForUser = "waiting_for_user"
	StatusAuthorized     = "authorized"
	StatusDenied         = "denied"
	StatusFailed         = "failed"
	StatusCancelled      = "cancelled"
)

// WorkloadRequest contains only the information required by the short-lived
// Codex authentication worker. Token is written to a Kubernetes Secret by the
// execution-plane manager and never placed in pod labels or arguments.
type WorkloadRequest struct {
	AttemptID   string    `json:"attempt_id"`
	CallbackURL string    `json:"callback_url"`
	Token       string    `json:"token"`
	ExpiresAt   time.Time `json:"expires_at"`
	SubjectType string    `json:"subject_type"`
	SubjectID   string    `json:"subject_id"`
	ManagerID   string    `json:"manager_id,omitempty"`
	Provider    string    `json:"provider,omitempty"`
}

type Challenge struct {
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	CLIVersion      string `json:"cli_version,omitempty"`
	Transcript      string `json:"transcript,omitempty"`
}

type Result struct {
	Status       string `json:"status"`
	AuthJSON     []byte `json:"auth_json,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

// Attempt is the durable control-plane record for an authentication workload.
// TokenHash contains only a SHA-256 digest; the bearer token itself exists only
// in the workload request Secret.
type Attempt struct {
	ManagerID      string `json:"manager_id,omitempty"`
	Scope          string `json:"scope,omitempty"`
	ID             string `json:"id"`
	UserID         string `json:"user_id"`
	CredentialName string `json:"credential_name"`
	TokenHash      []byte `json:"token_hash"`
	Status         string `json:"status"`
	// Finalizing reserves the credential write across API replicas.
	Finalizing   bool      `json:"finalizing,omitempty"`
	Challenge    Challenge `json:"challenge,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
	Input        string    `json:"input,omitempty"`
	InputVersion int64     `json:"input_version,omitempty"`
	ErrorCode    string    `json:"error_code,omitempty"`
	ErrorMessage string    `json:"error_message,omitempty"`
}

type AttemptStore interface {
	Create(context.Context, *Attempt) error
	Get(context.Context, string) (*Attempt, error)
	// Mutate retries a side-effect-free transition against the latest record.
	Mutate(context.Context, string, func(*Attempt) error) (*Attempt, error)
	ActiveByCredential(context.Context, string) (*Attempt, error)
	LatestByUser(context.Context, string) (*Attempt, error)
	Release(context.Context, *Attempt) error
}

// WorkloadLauncher is implemented by execution-plane session managers (the
// Kubernetes manager that creates the authentication Pod) and by the parent's
// outbound-control launcher that reaches those managers through the ESM
// control tunnel.
type WorkloadLauncher interface {
	StartCodexDeviceAuth(context.Context, WorkloadRequest) error
	CancelCodexDeviceAuth(context.Context, string) error
}
