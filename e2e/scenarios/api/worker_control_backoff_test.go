//go:build e2e

package api_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerControlAPIStartupBackoff(t *testing.T) {
	binary := os.Getenv("E2E_WORKER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_WORKER_BINARY to the absolute path of ccplant")
	}

	var checks atomic.Int32
	probes := make(chan time.Time, 3)
	leaseAttempts := make(chan int32, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/internal/worker/slackbots":
			attempt := checks.Add(1)
			if attempt <= 3 {
				probes <- time.Now()
			}
			if attempt <= 2 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		case strings.HasPrefix(r.URL.Path, "/internal/worker/leases/"):
			select {
			case leaseAttempts <- checks.Load():
			default:
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	startBrokerFixture(t, t.TempDir(), binary, []string{
		"AGENTAPI_WORKER_CONTROL_API_URL=" + api.URL,
		"AGENTAPI_WORKER_CONTROL_TOKEN=fixture-token",
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
	}, "worker")

	deadline := time.After(45 * time.Second)
	var previous time.Time
	for i, minimum := range []time.Duration{0, 5 * time.Second, 10 * time.Second} {
		select {
		case probe := <-probes:
			if i > 0 && probe.Sub(previous) < minimum {
				t.Fatalf("probe %d arrived after %s, want at least %s", i+1, probe.Sub(previous), minimum)
			}
			previous = probe
		case <-deadline:
			t.Fatalf("worker did not issue probe %d", i+1)
		}
	}
	select {
	case checksAtLease := <-leaseAttempts:
		if checksAtLease < 3 {
			t.Fatalf("worker attempted to acquire a lease before API recovery after %d probes", checksAtLease)
		}
	case <-deadline:
		t.Fatal("worker did not resume lease acquisition after API recovery")
	}
}
