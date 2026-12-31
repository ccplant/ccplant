package esmcontrol

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

func TestManagerReadyLease(t *testing.T) {
	store, server := newTestRedisStore(t)
	check := func(connected, ready bool) {
		alive, err := store.IsManagerConnected(t.Context(), "m")
		require.NoError(t, err)
		require.Equal(t, connected, alive)
		available, err := sessionrunner.AllocationReady(t.Context(), store, "m")
		require.NoError(t, err)
		require.Equal(t, ready, available)
	}
	for range 3 {
		require.NoError(t, store.TouchManager(t.Context(), "m", sessionrunner.UnreadyRunnerInstance))
		server.FastForward(30 * time.Second)
		check(true, false)
	}
	require.NoError(t, store.TouchManager(t.Context(), "m", "runner"))
	server.FastForward(74 * time.Second)
	check(true, true)
	server.FastForward(time.Second)
	check(false, false)
}
