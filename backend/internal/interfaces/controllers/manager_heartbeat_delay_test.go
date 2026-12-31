package controllers

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/pkg/heartbeat"
)

func TestManagerHeartbeatSlowParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, m, token := newHeartbeatLivenessFixture(t)
		c := NewSessionPoolController(store, nil)
		send := func(token, ready string, body any) int {
			return callSessionPoolHandler(t, c.HeartbeatManager, http.MethodPost, "/internal/session-managers/"+m.ID+"/heartbeat", body, map[string]string{"id": m.ID}, map[string]string{"Authorization": "Bearer " + token, heartbeat.ReadyHeader: ready}).Code
		}
		read := func() *core.Manager {
			current, err := store.GetManager(t.Context(), m.ID)
			require.NoError(t, err)
			return current
		}
		require.Equal(t, 401, send("invalid", "true", nil))
		require.True(t, read().LastHeartbeatAt.IsZero())
		store.duringPoolSuppliers = func() { time.Sleep(9 * time.Second) }
		var last time.Time
		full := map[string]any{"local_runner_ids": []string{}}
		for range 3 {
			start := time.Now()
			require.Equal(t, 504, send(token, "true", full))
			current := read()
			require.True(t, start.Equal(current.LastHeartbeatAt))
			if !last.IsZero() {
				require.Less(t, current.LastHeartbeatAt.Sub(last), 75*time.Second)
			}
			last = current.LastHeartbeatAt
			require.True(t, core.ManagerAvailable(current, sessionManagerHeartbeatTTL, time.Now()))
			time.Sleep(30*time.Second - time.Since(start))
		}
		store.duringPoolSuppliers = nil
		require.Equal(t, 200, send(token, "false", map[string]any{}))
		require.False(t, core.ManagerAvailable(read(), sessionManagerHeartbeatTTL, time.Now()))
		require.Equal(t, 200, send(token, "true", full))
		require.True(t, core.ManagerAvailable(read(), sessionManagerHeartbeatTTL, time.Now()))
		time.Sleep(sessionManagerHeartbeatTTL + time.Second)
		require.False(t, core.ManagerAvailable(read(), sessionManagerHeartbeatTTL, time.Now()))
	})
}

func TestManagerHeartbeatSnapshotDoesNotOverrideLeader(t *testing.T) {
	store, m, token := newHeartbeatLivenessFixture(t)
	c := NewSessionPoolController(store, nil)
	require.NoError(t, store.CreateRunner(t.Context(), &core.Runner{ID: "untouched", Pool: "linux", ManagerID: m.ID, Status: core.RunnerIdle}))
	now := time.Now().UTC().Add(sessionRunnerHeartbeatTTL + time.Minute)
	c.now = func() time.Time { return now }
	send := func(headers map[string]string, body any) {
		headers["Authorization"] = "Bearer " + token
		res := callSessionPoolHandler(t, c.HeartbeatManager, http.MethodPost, "/internal/session-managers/"+m.ID+"/heartbeat", body, map[string]string{"id": m.ID}, headers)
		require.Equal(t, http.StatusOK, res.Code)
	}
	send(map[string]string{heartbeat.ReadyHeader: "false"}, map[string]any{})
	accepted := now
	now = now.Add(30 * time.Second)
	send(map[string]string{heartbeat.SnapshotHeader: "true"}, nil)
	current, err := store.GetManager(t.Context(), m.ID)
	require.NoError(t, err)
	require.True(t, current.LastHeartbeatAt.Equal(accepted))
	require.True(t, current.AllocationBlocked)
	runner, err := store.GetRunner(t.Context(), "untouched")
	require.NoError(t, err)
	require.Equal(t, core.RunnerIdle, runner.Status)
}
