package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labstack/echo/v4"
)

func TestManagerLeaseLossDuringHeartbeat(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		probe bool
	}{
		{"prompt exit", managerHeartbeatStallTimeout - time.Second, true},
		{"stuck", managerHeartbeatStallTimeout, true},
		{"late exit between probes", managerHeartbeatStallTimeout + time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var w managerHeartbeatWatchdog
				e := echo.New()
				e.GET("/livez", w.livez)
				probe := func(want int) {
					t.Helper()
					rec := httptest.NewRecorder()
					e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/livez", nil))
					if rec.Code != want {
						t.Fatalf("livez = %d, want %d", rec.Code, want)
					}
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				release := make(chan struct{})
				started := make(chan struct{})
				attempts := 0
				go runRecoveringLeaderElection(ctx, time.Second, func() (leaderElectionRunner, error) {
					return fakeLeaderElectionRunner{run: func(ctx context.Context) {
						attempts++
						if attempts > 1 {
							w.run(ctx, func(context.Context) { w.progress("resumed"); stop() })
							return
						}
						leader, lose := context.WithCancel(ctx)
						go w.run(leader, func(work context.Context) {
							w.progress("count stock")
							close(started)
							<-work.Done()
							<-release
						})
						<-started
						time.Sleep(10 * time.Second)
						lose()
						if !w.waitForWork() {
							stop()
						}
					}}, nil
				})
				time.Sleep(10 * time.Second)
				synctest.Wait()
				probe(http.StatusOK)
				time.Sleep(managerHeartbeatStallTimeout - time.Second)
				synctest.Wait()
				probe(http.StatusOK)
				time.Sleep(tc.delay - (managerHeartbeatStallTimeout - time.Second))
				stalled := tc.delay >= managerHeartbeatStallTimeout
				if stalled && tc.probe {
					probe(http.StatusServiceUnavailable)
				}
				if attempts != 1 {
					t.Fatalf("elections while old work blocked = %d", attempts)
				}
				close(release)
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if stalled {
					probe(http.StatusServiceUnavailable)
					if attempts != 1 {
						t.Fatal("failed pod reentered election")
					}
				} else {
					probe(http.StatusOK)
					if attempts != 2 || ctx.Err() == nil {
						t.Fatal("heartbeat work did not resume")
					}
				}
			})
		})
	}
}
