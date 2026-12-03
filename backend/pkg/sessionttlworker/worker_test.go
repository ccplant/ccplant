package sessionttlworker

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type mockSessionManager struct {
	ttlTriggers atomic.Int64
}

func (m *mockSessionManager) CreateSession(context.Context, string, *entities.RunServerRequest, []byte) (entities.Session, error) {
	return nil, nil
}
func (m *mockSessionManager) GetSession(string) entities.Session { return nil }
func (m *mockSessionManager) ListSessions(entities.SessionFilter) []entities.Session {
	return nil
}
func (m *mockSessionManager) DeleteSession(string) error                        { return nil }
func (m *mockSessionManager) SendMessage(context.Context, string, string) error { return nil }
func (m *mockSessionManager) StopAgent(context.Context, string) error           { return nil }
func (m *mockSessionManager) GetMessages(context.Context, string) ([]portrepos.Message, error) {
	return nil, nil
}
func (m *mockSessionManager) Shutdown(time.Duration) error { return nil }
func (m *mockSessionManager) TriggerSessionTTLCleanup(context.Context) error {
	m.ttlTriggers.Add(1)
	return nil
}

func TestTriggerCallsAPIWithoutDeletingSessions(t *testing.T) {
	mgr := &mockSessionManager{}
	worker := New(mgr, Config{})
	worker.trigger(context.Background())
	require.Equal(t, int64(1), mgr.ttlTriggers.Load())
}

func TestTriggerDryRunDoesNotCallAPI(t *testing.T) {
	mgr := &mockSessionManager{}
	worker := New(mgr, Config{DryRun: true})
	worker.trigger(context.Background())
	require.Zero(t, mgr.ttlTriggers.Load())
}

func TestStartTriggersAPIImmediately(t *testing.T) {
	mgr := &mockSessionManager{}
	worker := New(mgr, Config{TriggerInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, worker.Start(ctx))
	require.Eventually(t, func() bool { return mgr.ttlTriggers.Load() == 1 }, time.Second, 10*time.Millisecond)
	cancel()
	worker.Stop()
}
