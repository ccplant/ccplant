//go:build e2e

package api_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSessionManagerHeartbeatRecovery(t *testing.T) {
	binary := os.Getenv("E2E_MANAGER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_MANAGER_BINARY to the absolute path of the ccplant binary")
	}

	var startupRequests atomic.Int32
	heartbeats := make(chan time.Time, 8)
	stalledRequestCanceled := make(chan struct{})
	var attempts atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/session-managers/fixture/runtime-profile":
			_, _ = io.WriteString(w, `{"profile":{"version":1}}`)
		case "/internal/session-managers/fixture/heartbeat":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			if len(body) == 0 {
				switch startupRequests.Add(1) {
				case 1:
					w.WriteHeader(http.StatusServiceUnavailable)
				case 2:
					_, _ = io.WriteString(w, `{"allocated_runner_ids":[]}`)
				default:
					t.Error("unexpected extra allocation snapshot request")
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				return
			}
			select {
			case heartbeats <- time.Now():
			default:
				t.Error("too many heartbeats")
			}
			switch attempts.Add(1) {
			case 1:
				<-r.Context().Done()
				close(stalledRequestCanceled)
			case 2, 3:
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				_, _ = io.WriteString(w, `{"allocated_runner_ids":[],"pools":[{"pool":"one","enabled":true},{"pool":"two","enabled":true}]}`)
			}
		case "/internal/external-session-manager/control/commands":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(parent.Close)
	kube := httptest.NewServer(newHeartbeatKubernetesFixture(t))
	t.Cleanup(kube.Close)

	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	config := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: fixture
contexts:
- name: fixture
  context: {cluster: fixture, user: fixture}
clusters:
- name: fixture
  cluster: {server: %s}
users:
- name: fixture
  user: {}
`, kube.URL)
	if err := os.WriteFile(kubeconfig, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	port := heartbeatFixturePort(t)
	metricsPort := heartbeatFixturePort(t)
	startBrokerFixture(t, dir, binary, []string{
		"KUBECONFIG=" + kubeconfig,
		"AGENTAPI_SESSION_MANAGER_UPSTREAM_URL=" + parent.URL,
		"AGENTAPI_SESSION_MANAGER_ID=fixture",
		"AGENTAPI_SESSION_MANAGER_CONNECTION_TOKEN=fixture-token",
		"AGENTAPI_SESSION_MANAGER_HMAC_SECRET=fixture-hmac",
		"AGENTAPI_SESSION_MANAGER_INTERNAL_API_TOKEN=fixture-internal",
		"AGENTAPI_K8S_SESSION_NAMESPACE=fixture",
		"AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN=fixture-provisioner",
		"AGENTAPI_SESSION_MANAGER_AUTO_UPGRADE=false",
		"AGENTAPI_KUBERNETES_SESSION_OTEL_COLLECTOR_ENABLED=false",
	}, "session-manager", "--port", port, "--metrics-port", metricsPort)
	liveURL := "http://127.0.0.1:" + port + "/livez"
	waitForBrokerFixture(t, liveURL)
	deadline := time.After(110 * time.Second)
	probes := time.NewTicker(time.Second)
	defer probes.Stop()
	var previous time.Time
	for attempt := 0; attempt < 4; {
		select {
		case stamp := <-heartbeats:
			if attempt > 0 && stamp.Sub(previous) < 25*time.Second {
				t.Fatalf("unexpected extra heartbeat after %s", stamp.Sub(previous))
			}
			previous = stamp
			attempt++
		case <-probes.C:
		case <-deadline:
			t.Fatalf("heartbeat %d did not reach parent", attempt+1)
		}
		checkHeartbeatFixtureLiveness(t, liveURL)
	}
	select {
	case <-stalledRequestCanceled:
	default:
		t.Fatal("unresponsive parent request was not canceled before the next attempt")
	}
	// Wait for the successful heartbeat to finish reconciling both pools.
	select {
	case stamp := <-heartbeats:
		if stamp.Sub(previous) < 25*time.Second {
			t.Fatalf("pool reconciliation issued an extra heartbeat after %s", stamp.Sub(previous))
		}
	case <-time.After(35 * time.Second):
		t.Fatal("heartbeat stopped after pool reconciliation")
	}
	checkHeartbeatFixtureLiveness(t, liveURL)

	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://127.0.0.1:" + metricsPort + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	metrics, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(metrics), "\nagentapi_session_manager_heartbeat_last_progress_timestamp_seconds ") {
		t.Fatalf("missing heartbeat progress metric (status %d, read error %v)", response.StatusCode, err)
	}
}

func heartbeatFixturePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return fmt.Sprint(listener.Addr().(*net.TCPAddr).Port)
}

func checkHeartbeatFixtureLiveness(t *testing.T, url string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("manager liveness = %d during recoverable parent outage", response.StatusCode)
	}
}

func newHeartbeatKubernetesFixture(t *testing.T) http.Handler {
	var mu sync.Mutex
	var lease []byte
	var leaseContentType string
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/leases") {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method {
			case http.MethodGet:
				if lease == nil {
					http.NotFound(w, r)
					return
				}
			case http.MethodPost, http.MethodPut:
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("invalid Lease: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				lease = body
				leaseContentType = r.Header.Get("Content-Type")
			}
			// Client-go may use Kubernetes protobuf for the Lease. Echo the
			// stored representation so the same typed client can read it back.
			w.Header().Set("Content-Type", leaseContentType)
			_, _ = w.Write(lease)
			return
		}
		for _, resource := range []struct{ name, kind, version string }{
			{"services", "Service", "v1"}, {"pods", "Pod", "v1"},
			{"secrets", "Secret", "v1"}, {"persistentvolumeclaims", "PersistentVolumeClaim", "v1"},
			{"deployments", "Deployment", "apps/v1"},
		} {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/"+resource.name) {
				_, _ = fmt.Fprintf(w, `{"kind":"%sList","apiVersion":"%s","items":[]}`, resource.kind, resource.version)
				return
			}
		}
		http.NotFound(w, r)
	})
}
