//go:build cgo

package kvstore

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	_ "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqldriver"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqlpool"
)

func TestRemoteLibSQLReadErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		reset         bool
		wantTransient bool
	}{
		{"unavailable", http.StatusServiceUnavailable, false, true},
		{"gateway timeout", http.StatusGatewayTimeout, false, true},
		{"throttled", http.StatusTooManyRequests, false, true},
		{"unauthorized", http.StatusUnauthorized, false, false},
		{"connection closed", 0, false, true},
		{"connection reset", 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v3/pipeline" {
					http.NotFound(w, r)
					return
				}
				if tc.status == 0 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					if tc.reset {
						if err := conn.(*net.TCPConn).SetLinger(0); err != nil {
							t.Error(err)
						}
					}
					_ = conn.Close()
					return
				}
				http.Error(w, "fixture response", tc.status)
			}))
			defer server.Close()
			db, err := libsqlpool.Open(server.URL, "")
			require.NoError(t, err)
			defer db.Close()
			store := &LibSQLStore{db: db, remote: true}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err = store.Get(ctx, KindSecret, "fixture", "github-broker-fixture")
			require.Error(t, err)
			if tc.wantTransient {
				require.ErrorIs(t, err, ErrTransientRead)
			} else {
				require.NotErrorIs(t, err, ErrTransientRead)
			}
		})
	}
}

func TestRemoteLibSQLReconnect(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1)%2 == 1 {
			panic(http.ErrAbortHandler)
		}
		http.Error(w, "stop", http.StatusUnauthorized)
	}))
	defer server.Close()
	db, err := libsqlpool.Open(server.URL, "")
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	store := &LibSQLStore{db: db, remote: true}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = store.Get(ctx, KindSecret, "fixture", "github-broker-fixture")
	require.ErrorContains(t, err, "status=401")
	require.EqualValues(t, 2, calls.Load())
	_, err = store.List(ctx, Query{Kind: KindSecret, Namespace: "fixture", LabelSelector: "app=fixture"})
	require.ErrorContains(t, err, "status=401")
	require.EqualValues(t, 4, calls.Load())
}
