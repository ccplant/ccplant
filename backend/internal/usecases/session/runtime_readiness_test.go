package session

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestWaitForRuntimeReadinessWaitsPastCreating(t *testing.T) {
	statuses := []string{entities.SessionStatusCreating, entities.SessionStatusStarting, entities.SessionStatusActive}
	lookup := func(context.Context, string) (entities.Session, error) {
		status := statuses[0]
		statuses = statuses[1:]
		return entities.NewProxySessionWithStatus("session", "user", entities.ScopeUser, "", nil, time.Now(), status), nil
	}
	result, err := WaitForRuntimeReadiness(context.Background(), "session", time.Second, time.Millisecond, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Ready || result.Status != entities.SessionStatusActive {
		t.Fatalf("result = %#v", result)
	}
}

func TestWaitForRuntimeReadinessPreservesTerminalMessage(t *testing.T) {
	session := entities.NewProxySessionWithStatus("session", "user", entities.ScopeUser, "", nil, time.Now(), entities.SessionStatusError)
	session.SetStatusMessage("agentapi not ready: dial unix /tmp/ccplant/agent.sock: no such file or directory")
	result, err := WaitForRuntimeReadiness(context.Background(), "session", time.Second, time.Millisecond,
		func(context.Context, string) (entities.Session, error) { return session, nil })
	if err != nil {
		t.Fatal(err)
	}
	if result.Ready || result.Status != entities.SessionStatusError || result.Message != session.StatusMessage() {
		t.Fatalf("result = %#v", result)
	}
}

func TestWaitForRuntimeReadinessTimesOutWithLastObservation(t *testing.T) {
	_, err := WaitForRuntimeReadiness(context.Background(), "session", 5*time.Millisecond, time.Millisecond,
		func(context.Context, string) (entities.Session, error) {
			return nil, errors.New("temporary lookup failure")
		})
	if err == nil || !strings.Contains(err.Error(), "temporary lookup failure") {
		t.Fatalf("error = %v", err)
	}
}
