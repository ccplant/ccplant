package app

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessioncontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestControlRedisRecovery(t *testing.T) {
	ctx := t.Context()
	r := miniredis.RunT(t)
	cfg := new(config.Config)
	cfg.Redis.Addr = r.Addr()
	type replica struct {
		manager    esmcontrol.Store
		session    sessioncontrol.Store
		allocation sessionrunner.AllocationNotifier
		status     portrepos.RouteStatusEventBus
	}
	start := func() replica {
		n, c := buildSessionAllocationNotifier(cfg)
		require.NotNil(t, c)
		t.Cleanup(func() { _ = c.Close() })
		status, ok := buildStatusEventRepository(cfg).(portrepos.RouteStatusEventBus)
		require.True(t, ok)
		a := replica{buildESMControlStore(cfg), buildSessionControlStore(cfg), n, status}
		require.NotNil(t, a.manager)
		require.NotNil(t, a.session)
		t.Cleanup(func() {
			require.NoError(t, a.manager.(io.Closer).Close())
			require.NoError(t, a.session.(io.Closer).Close())
			require.NoError(t, a.status.(io.Closer).Close())
		})
		return a
	}
	a := start()
	_, err := a.session.AppendEvents(ctx, "existing", []sessioncontrol.Event{{ID: "before", Type: "status"}})
	require.NoError(t, err)
	r.Close()
	b := start()
	for cycle := range 3 {
		if cycle > 0 {
			r.Close()
		}
		require.Error(t, b.manager.TouchManager(ctx, "manager", "runner"))
		require.Error(t, b.session.TouchConnection(ctx, "existing"))
		require.Error(t, b.allocation.Notify(ctx, "pool"))
		require.NoError(t, r.Restart())
		for i, pair := range [][2]replica{{a, b}, {b, a}} {
			sender, reader := pair[0], pair[1]
			id := fmt.Sprintf("%d-%d", cycle, i)
			require.Eventually(t, func() bool {
				return sender.manager.TouchManager(ctx, "manager", "runner") == nil && sender.session.TouchConnection(ctx, "existing") == nil
			}, 5*time.Second, 20*time.Millisecond)
			connected, err := reader.manager.IsManagerConnected(ctx, "manager")
			require.NoError(t, err)
			require.True(t, connected)
			_, err = sender.manager.EnqueueCommand(ctx, "manager", esmcontrol.Command{ID: id, ManagerID: "manager", SessionID: "existing", Path: "/status"})
			require.NoError(t, err)
			commands, err := reader.manager.ReadCommands(ctx, "manager", "", 0, 10)
			require.NoError(t, err)
			require.Len(t, commands, 1)
			require.Equal(t, id, commands[0].ID)
			require.NoError(t, reader.manager.AckCommand(ctx, "manager", commands[0].StreamID))
			// The event predates the outage. Use nonblocking XREAD because
			// miniredis cancels its blocking-command context on Close.
			events, err := reader.session.ReadEvents(ctx, "existing", "0-0", -1, 10)
			require.NoError(t, err)
			require.Len(t, events, 1)
			require.Equal(t, "status", events[0].Type)
			statusCtx, stop := context.WithCancel(ctx)
			updates, err := reader.status.SubscribeRouteStatus(statusCtx)
			require.NoError(t, err)
			require.NoError(t, sender.status.PublishRouteStatusChange(ctx, portrepos.StatusChangeEvent{SessionID: "existing", Status: id}))
			select {
			case update := <-updates:
				require.Equal(t, id, update.Status)
			case <-time.After(2 * time.Second):
				t.Fatal("no cross-replica status update")
			}
			stop()
			ch, cancel, err := reader.allocation.Subscribe(ctx, "pool")
			require.NoError(t, err)
			require.NoError(t, sender.allocation.Notify(ctx, "pool"))
			select {
			case _, ok := <-ch:
				require.True(t, ok)
			case <-time.After(2 * time.Second):
				t.Fatal("no cross-replica allocation notification")
			}
			cancel()
		}
		// Two sets of five command pools and two ESM subscriptions, no live runner polls.
		require.Eventually(t, func() bool { return r.CurrentConnectionCount() <= 14 }, time.Second, 10*time.Millisecond)
	}
}

func TestControlRedisUnconfigured(t *testing.T) {
	cfg := new(config.Config)
	require.Nil(t, buildSessionControlStore(cfg))
	require.Nil(t, buildESMControlStore(cfg))
	n, c := buildSessionAllocationNotifier(cfg)
	require.Nil(t, c)
	ch, cancel, err := n.Subscribe(t.Context(), "pool")
	require.NoError(t, err)
	defer cancel()
	require.NoError(t, n.Notify(t.Context(), "pool"))
	require.Len(t, ch, 1)
}
