package repositories

import (
	"context"
	"errors"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// ErrRestartOutcomeUnknown means a lifecycle command may have taken effect.
// Reconcile its request ID before permitting another mutation.
var ErrRestartOutcomeUnknown = errors.New("session restart outcome unknown")

type RestartReconciler interface {
	ReconcileRestart(ctx context.Context, session, request string, pause bool) error
}

type RequestPauser interface {
	PauseRequest(ctx context.Context, session, request string, current *sessionsettings.SessionSettings) error
}

type RestartObservation struct {
	RequestID string `json:"request_id"`
	Pause     bool   `json:"pause"`
}
