package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type observationManager struct {
	*restartManagerStub
	observations int
	pause        bool
	disconnected bool
	uncertain    bool
	observed     chan struct{}
}

func (m *observationManager) ReconcileRestart(_ context.Context, id, request string, pause bool) error {
	m.observations++
	if m.uncertain {
		return repositories.ErrRestartOutcomeUnknown
	}
	if m.disconnected {
		close(m.observed)
		return io.EOF
	}
	if id != "one" || request != "key" || pause != m.pause {
		return errors.New("wrong operation")
	}
	return nil
}

type observationProvider struct{ m *observationManager }

func (p observationProvider) GetSessionManager() repositories.SessionManager { return p.m }

type faultRestartStore struct {
	*restartStoreStub
	failures int
}

func (s *faultRestartStore) SaveConfiguration(ctx context.Context, c *core.Configuration) error {
	if c.OperationOwner == "" && s.failures > 0 {
		s.failures--
		return errors.New("lost terminal write")
	}
	return s.restartStoreStub.SaveConfiguration(ctx, c)
}

func TestRestartRecoveryParent(t *testing.T) {
	for _, tc := range []struct {
		phase, want string
		probes      int
	}{
		{"waiting_idle", "", 0}, {"pausing", "paused", 1}, {"restarting", "ready", 1}, {"paused", "paused", 0},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			ctx := t.Context()
			raw, err := json.Marshal(sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ID: "one", ResumeFrom: "one"}, Restart: true, RestartID: "key"})
			require.NoError(t, err)
			lost := core.Configuration{SessionID: "one", UserID: "alice", Scope: "user", RequestID: "key", Revision: 9, Phase: tc.phase, UpdatedAt: time.Now(), OperationGeneration: 3, OperationOwner: "old", OperationExpiresAt: time.Unix(1, 0), OperationRoute: "local", Settings: raw}
			store := &faultRestartStore{&restartStoreStub{cfg: lost}, 1}
			manager := &observationManager{restartManagerStub: &restartManagerStub{}, pause: tc.phase == "pausing"}
			c := NewSessionController(observationProvider{manager}, nil, WithSessionRunnerStore(store))
			req, _ := restartContext(t, "alice", "", "key")
			require.NoError(t, c.RestartStatus(req))
			got, err := store.GetConfiguration(ctx, "one")
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Phase)
			require.Equal(t, lost.Revision, got.Revision)
			if tc.phase != "paused" {
				require.Equal(t, int64(4), got.OperationGeneration)
				require.Empty(t, got.OperationOwner)
				require.Zero(t, store.failures)
				stale := lost
				require.ErrorIs(t, c.recoverRestart(ctx, store, &stale), core.ErrConflict)
				lost.Phase = "failed"
				require.ErrorIs(t, saveRestartResult(ctx, store, &lost), core.ErrConflict)
				if tc.phase == "waiting_idle" {
					require.NoError(t, c.checkRestartHold(req))
					require.Contains(t, got.Error, "retry")
				}
			} else {
				require.Equal(t, lost, *got)
			}
			require.Equal(t, tc.probes, manager.observations)
		})
	}
}

type lostReplyManager struct {
	*observationManager
	starts int
}

func (m *lostReplyManager) RestartSession(_ context.Context, _, _ string, _ *sessionsettings.SessionSettings) error {
	m.starts++
	return io.ErrUnexpectedEOF
}
func (m *lostReplyManager) GetSessionManager() repositories.SessionManager         { return m }
func (m *lostReplyManager) ListSessions(entities.SessionFilter) []entities.Session { return nil }

type recoverySweepStore struct{ *restartStoreStub }

func (s *recoverySweepStore) ListConfigurationRefs(ctx context.Context) ([]core.ConfigurationRef, error) {
	cfg, _ := s.GetConfiguration(ctx, "one")
	return []core.ConfigurationRef{{SessionID: "one", HasOwner: true, OperationExpiresAt: cfg.OperationExpiresAt}}, nil
}
func (s *recoverySweepStore) DeleteConfiguration(context.Context, string) error {
	return errors.New("unexpected deletion")
}

func TestRestartLostManagerReply(t *testing.T) {
	ctx := t.Context()
	old := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ID: "one", AgentType: "codex-acp"}}
	m := &lostReplyManager{observationManager: &observationManager{restartManagerStub: &restartManagerStub{old: old}, disconnected: true, observed: make(chan struct{})}}
	store := &recoverySweepStore{&restartStoreStub{cfg: core.Configuration{SessionID: "one", UserID: "alice", Scope: "user", Phase: "ready"}}}
	c := NewSessionController(m, nil, WithSessionRunnerStore(store))
	req, _ := restartContext(t, "alice", `{"reload_settings":false}`, "key")
	require.NoError(t, c.RestartSession(req))
	select {
	case <-m.observed:
	case <-time.After(3 * time.Second):
		t.Fatal("missing immediate same-request probe")
	}
	pending, _ := store.GetConfiguration(ctx, "one")
	require.Equal(t, "restarting", pending.Phase)
	require.True(t, pending.Recovering)
	require.NotEmpty(t, pending.OperationOwner)
	competing, _ := restartContext(t, "alice", `{"reload_settings":false}`, "new")
	var conflict *echo.HTTPError
	require.ErrorAs(t, c.RestartSession(competing), &conflict)
	require.Equal(t, http.StatusConflict, conflict.Code)
	// Advance the fixture lease and run the background pass without a browser.
	m.disconnected = false
	pending.OperationExpiresAt = time.Unix(1, 0)
	require.NoError(t, store.SaveConfiguration(ctx, pending))
	c.reconcileOrphanedConfigurations(ctx, nil, map[string]*core.Allocation{}, time.Now(), SessionRouteReconcileOptions{})
	got, _ := store.GetConfiguration(ctx, "one")
	require.Equal(t, "ready", got.Phase)
	require.Equal(t, "key", got.RequestID)
	require.Equal(t, 1, m.starts)
	require.Equal(t, 2, m.observations)
	require.False(t, c.reconcileLostReply(ctx, store, got, echo.NewHTTPError(422)))
}

type restartProbeTunnel struct {
	calls int
	ref   sessionsettings.RuntimeLifecycle
}

func (*restartProbeTunnel) IsConnected(context.Context, string) bool { return true }
func (p *restartProbeTunnel) Do(_ context.Context, _, _, _ string, req *http.Request) (*http.Response, error) {
	p.calls++
	if err := json.NewDecoder(req.Body).Decode(&p.ref); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
}

func TestRestartExpiredRouteConfirmation(t *testing.T) {
	for _, direct := range []bool{true, false} {
		route := &repositories.SessionRoute{SessionID: "one", RemoteSessionID: "runner", Generation: 2, UserID: "alice", Scope: "user"}
		if direct {
			route.Transport = repositories.SessionRouteTransportDirectRuntime
		}
		raw, err := json.Marshal(sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ID: "one", ResumeFrom: "one"}, Restart: true, RestartID: "key"})
		require.NoError(t, err)
		store := &restartStoreStub{cfg: core.Configuration{SessionID: "one", UserID: "alice", Scope: "user", Phase: "restarting", RequestID: "key", Settings: raw, OperationExpiresAt: time.Unix(1, 0), OperationRoute: restartRoute(route)}}
		tunnel := &restartProbeTunnel{}
		c := NewSessionController(nil, nil, WithSessionRunnerStore(store), WithSessionRouteRepository(&runtimeRouteRepo{route: route}), WithESMControlTunnel(tunnel))
		cfg, _ := store.GetConfiguration(t.Context(), "one")
		require.NoError(t, c.recoverRestart(t.Context(), store, cfg))
		if !direct {
			require.Zero(t, tunnel.calls)
			require.Equal(t, "failed", cfg.Phase)
			continue
		}
		require.Equal(t, "ready", cfg.Phase)
		require.Equal(t, 1, tunnel.calls)
		ref := tunnel.ref
		require.Equal(t, "restart/reconcile", ref.Operation)
		require.Equal(t, "key", ref.RequestID)
		require.Nil(t, ref.Settings)
	}
}

func TestRestartUnknownOutcomeRetainsClaimAcrossRepairFailure(t *testing.T) {
	ctx := t.Context()
	store := &restartStoreStub{cfg: core.Configuration{SessionID: "one", RequestID: "key", OperationRoute: "local", Phase: "pausing", OperationOwner: "worker", OperationExpiresAt: time.Now().Add(time.Minute)}}
	manager := &observationManager{restartManagerStub: &restartManagerStub{}, pause: true, uncertain: true}
	c := NewSessionController(observationProvider{manager}, nil, WithSessionRunnerStore(store))
	cfg, _ := store.GetConfiguration(ctx, "one")
	require.True(t, c.reconcileLostReply(ctx, store, cfg, repositories.ErrRestartOutcomeUnknown))
	for range 2 {
		cfg, _ = store.GetConfiguration(ctx, "one")
		require.Equal(t, "pausing", cfg.Phase)
		require.Equal(t, "key", cfg.RequestID)
		require.NotEmpty(t, cfg.OperationOwner)
		require.True(t, cfg.Recovering)
		cfg.OperationExpiresAt = time.Unix(1, 0)
		require.NoError(t, store.SaveConfiguration(ctx, cfg))
		require.NoError(t, c.recoverRestart(ctx, store, cfg))
		manager.uncertain = false
	}
	got, _ := store.GetConfiguration(ctx, "one")
	require.Equal(t, "paused", got.Phase)
	require.Empty(t, got.OperationOwner)
	require.Equal(t, 3, manager.observations)
}
