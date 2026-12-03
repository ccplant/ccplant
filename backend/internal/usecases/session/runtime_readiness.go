package session

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

const (
	DefaultRuntimeReadinessTimeout = 4 * time.Minute
	DefaultRuntimePollInterval     = 2 * time.Second
)

// RuntimeReadiness is the terminal result of waiting for a newly launched
// session to become usable. Ready is false when the runtime reaches a terminal
// failure before it ever becomes active.
type RuntimeReadiness struct {
	Ready   bool
	Status  string
	Message string
}

type sessionStatusMessageProvider interface {
	StatusMessage() string
}

// WaitForRuntimeReadiness waits beyond session admission. Session creation can
// return a durable "creating" record before the agent Unix socket exists, so a
// trigger must not report success until the runtime itself becomes usable.
func WaitForRuntimeReadiness(
	ctx context.Context,
	sessionID string,
	timeout time.Duration,
	pollInterval time.Duration,
	lookup func(context.Context, string) (entities.Session, error),
) (RuntimeReadiness, error) {
	if timeout <= 0 {
		timeout = DefaultRuntimeReadinessTimeout
	}
	if pollInterval <= 0 {
		pollInterval = DefaultRuntimePollInterval
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var lastStatus string
	var lastErr error
	for {
		current, err := lookup(waitCtx, sessionID)
		if err != nil {
			lastErr = err
		} else if current != nil {
			lastStatus = current.Status()
			if result, done := runtimeReadiness(current); done {
				return result, nil
			}
		}

		timer := time.NewTimer(pollInterval)
		select {
		case <-waitCtx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			if ctx.Err() != nil {
				return RuntimeReadiness{}, ctx.Err()
			}
			detail := "session was not visible"
			if lastStatus != "" {
				detail = "last status " + lastStatus
			} else if lastErr != nil {
				detail = "last lookup error: " + lastErr.Error()
			}
			return RuntimeReadiness{}, fmt.Errorf("session %s did not reach runtime readiness within %s (%s)", sessionID, timeout, detail)
		case <-timer.C:
		}
	}
}

func runtimeReadiness(current entities.Session) (RuntimeReadiness, bool) {
	status, valid := entities.NormalizeSessionStatus(strings.ToLower(strings.TrimSpace(current.Status())))
	if !valid {
		return RuntimeReadiness{}, false
	}
	switch status {
	case entities.SessionStatusActive, entities.SessionStatusRunning:
		return RuntimeReadiness{Ready: true, Status: status}, true
	case entities.SessionStatusError, entities.SessionStatusTimeout,
		entities.SessionStatusUnhealthy, entities.SessionStatusStopped,
		entities.SessionStatusTerminated:
		message := "session runtime entered " + status
		if provider, ok := current.(sessionStatusMessageProvider); ok && strings.TrimSpace(provider.StatusMessage()) != "" {
			message = provider.StatusMessage()
		}
		return RuntimeReadiness{Status: status, Message: message}, true
	default:
		return RuntimeReadiness{}, false
	}
}
