package notification

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/require"
)

func TestNotificationRetry(t *testing.T) {
	for _, change := range []string{"none", "endpoint", "keys", "disable", "delete", "owner", "recreate", "session", "settings", "channels"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			store := NewJSONStorage(t.TempDir())
			s := Service{store: store}
			sub := Subscription{UserID: "alice", ID: "sub", Endpoint: "original", Revision: "v1", Active: true}
			_, version, err := store.Subscriptions(ctx, "alice", func([]Subscription) ([]Subscription, error) { return []Subscription{sub}, nil })
			require.NoError(t, err)
			calls := 0
			g := deliveryGrant{ctx: ctx, owner: "alice", issuer: "alice", version: version, current: func() bool { return calls == 0 || change != "session" }}
			s.preferences = func(context.Context, string) (Preferences, error) {
				if calls > 0 && change == "settings" {
					return Preferences{Revision: "replacement"}, nil
				}
				if calls > 0 && change == "channels" {
					return Preferences{Channels: []string{"slack"}}, nil
				}
				return Preferences{}, nil
			}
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

type unavailableHistory struct{ Store }

func (unavailableHistory) History(context.Context, string, func([]NotificationHistory) ([]NotificationHistory, error)) ([]NotificationHistory, error) {
	return nil, errors.New("storage offline")
}

func TestNotificationDeliveredOnce(t *testing.T) {
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/conversations.open":
			_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"D1"}}`))
		case "/chat.postMessage":
			posts.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"channel":"D1","ts":"123.1"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	ctx := t.Context()
	store := NewJSONStorage(t.TempDir())
	sub := Subscription{UserID: "alice", ID: "sub", Type: SubscriptionTypeSlack, Endpoint: "U1", Active: true}
	_, _, err := store.Subscriptions(ctx, "alice", func([]Subscription) ([]Subscription, error) { return []Subscription{sub}, nil })
	require.NoError(t, err)
	s := Service{store: store, slack: &SlackService{client: slack.New("fixture", slack.OptionAPIURL(server.URL+"/"))}, preferences: func(context.Context, string) (Preferences, error) { return Preferences{Slack: "U1"}, nil }}
	g := deliveryGrant{ctx: ctx, issuer: "alice", owner: "alice"}
	send := func() error { return s.deliver(g, "title", "body", "manual", map[string]any{}) }
	require.NoError(t, send())
	require.EqualValues(t, 1, posts.Load())
	rows, err := store.History(ctx, "alice", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].Delivered)
	s.store = unavailableHistory{store}
	require.ErrorIs(t, send(), ErrHistoryWrite)
	require.EqualValues(t, 2, posts.Load())
}
