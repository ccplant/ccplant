package app

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestManagerHeartbeatSlowScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var scan runnerHeartbeatScan
		ids := []string{"a", "b", "c", "d"}
		list := func(context.Context) ([]string, error) { return ids, nil }
		var attempted []string
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var previous time.Time
		runManagerHeartbeatLoop(ctx, managerHeartbeatInterval, managerHeartbeatTimeout, func(iteration context.Context) {
			recovering := len(attempted) >= 3
			inventory, ready := scan.collect(iteration, list, func(ctx context.Context, id string) (string, error) {
				attempted = append(attempted, id)
				if !recovering {
					select {
					case <-time.After(26 * time.Second):
						t.Fatal("unbounded scan")
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}
				return "running", nil
			})
			deadline, _ := iteration.Deadline()
			require.GreaterOrEqual(t, time.Until(deadline), 10*time.Second)
			if !previous.IsZero() {
				require.Less(t, time.Since(previous), 75*time.Second)
			}
			previous = time.Now()
			require.Equal(t, recovering, ready)
			if !recovering {
				raw, err := json.Marshal(inventory)
				require.NoError(t, err)
				require.JSONEq(t, `{"local_runner_ids":["a","b","c","d"]}`, string(raw))
				return
			}
			require.Equal(t, ids, *inventory.IDs)
			require.Equal(t, "running", inventory.Statuses["d"])
			require.Equal(t, []string{"a", "b", "c", "d"}, attempted[:4])
			cancel()
		})
	})
}

func TestManagerHeartbeatPartialStatusesKeepServiceInventory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var scan runnerHeartbeatScan
		ids := []string{"a", "b", "c"}
		for _, id := range ids {
			inventory, ready := scan.collect(t.Context(), func(context.Context) ([]string, error) { return ids, nil }, func(context.Context, string) (string, error) { time.Sleep(12 * time.Second); return "running", nil })
			require.True(t, ready)
			require.Equal(t, ids, *inventory.IDs)
			require.Equal(t, map[string]string{id: "running"}, inventory.Statuses)
		}
	})
}
