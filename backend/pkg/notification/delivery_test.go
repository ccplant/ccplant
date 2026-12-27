package notification

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestNotificationRetry(t *testing.T) {
	for _, change := range []string{"none", "endpoint", "keys", "disable", "delete", "owner", "recreate", "session"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			store := NewJSONStorage(t.TempDir())
			s := Service{store: store}
			sub := Subscription{UserID: "alice", ID: "sub", Endpoint: "original", Revision: "v1", Active: true}
			_, version, err := store.Subscriptions(ctx, "alice", func([]Subscription) ([]Subscription, error) { return []Subscription{sub}, nil })
			require.NoError(t, err)
			calls := 0
			g := deliveryGrant{ctx: ctx, owner: "alice", issuer: "alice", version: version, current: func() bool { return calls == 0 || change != "session" }}
			err = s.attempt(g, sub, func() error {
				calls++
				if calls == 2 {
					return nil
				}
				_, _, e := store.Subscriptions(ctx, "alice", func(rows []Subscription) ([]Subscription, error) {
					switch change {
					case "endpoint":
						rows[0].Endpoint = "replacement"
					case "keys":
						rows[0].Keys = map[string]string{"auth": "changed"}
					case "disable":
						rows[0].Active = false
					case "delete":
						return nil, nil
					case "owner":
						rows[0].UserID = "bob"
					case "recreate":
						rows[0].Revision = "v2"
					}
					return rows, nil
				})
				require.NoError(t, e)
				return errTransient
			})
			if change == "none" {
				require.NoError(t, err)
				require.Equal(t, 2, calls)
			} else {
				require.ErrorIs(t, err, ErrStale)
				require.Equal(t, 1, calls)
			}
		})
	}
}
