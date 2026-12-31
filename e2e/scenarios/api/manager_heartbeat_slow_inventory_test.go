//go:build e2e

package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagerHeartbeatSlowInventory(t *testing.T) {
	binary := os.Getenv("E2E_MANAGER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_MANAGER_BINARY to the absolute path of the ccplant binary")
	}
	type pulse struct {
		at    time.Time
		ready string
		IDs   json.RawMessage `json:"local_runner_ids"`
	}
	pulses := make(chan pulse, 8)
	var snapshot atomic.Bool
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/session-managers/fixture/runtime-profile":
			_, _ = io.WriteString(w, `{"profile":{"version":1}}`)
		case "/internal/session-managers/fixture/heartbeat":
			if r.Header.Get("Authorization") != "Bearer fixture-token" {
				t.Error("missing manager authentication")
				w.WriteHeader(401)
				return
			}
			if r.Header.Get("X-Manager-Allocation-Snapshot") == "true" {
				snapshot.Store(true)
			} else {
				p := pulse{at: time.Now(), ready: r.Header.Get("X-Manager-Allocation-Ready")}
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Errorf("heartbeat: %v", err)
					return
				}
				select {
				case pulses <- p:
				default:
					t.Error("unexpected extra heartbeat")
				}
			}
			_, _ = io.WriteString(w, `{"allocated_runner_ids":[]}`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(parent.Close)
	base := newHeartbeatKubernetesFixture(t)
	var scans atomic.Int32
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if snapshot.Load() && strings.HasSuffix(r.URL.Path, "/services") && strings.Contains(r.URL.Query().Get("labelSelector"), "app.kubernetes.io/name=agentapi-session,agentapi.proxy/session-pool") && scans.Add(1) <= 3 {
			select {
			case <-r.Context().Done():
			case <-time.After(26 * time.Second):
				t.Error("manager did not bound its Kubernetes scan")
			}
			return
		}
		base.ServeHTTP(w, r)
	}))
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
	deadline := time.After(130 * time.Second)
	previous := time.Now()
	for i := range 4 {
		select {
		case p := <-pulses:
			if gap := p.at.Sub(previous); gap >= 75*time.Second {
				t.Fatalf("heartbeat gap %s", gap)
			}
			previous = p.at
			if i < 3 {
				if p.ready != "false" || p.IDs != nil || scans.Load() != int32(i+1) {
					t.Fatalf("scan %d should omit inventory and suppress allocations: %+v", i+1, p)
				}
			} else if p.ready != "true" || string(p.IDs) != "[]" {
				t.Fatalf("missing complete inventory after recovery: %+v", p)
			}
			checkHeartbeatFixtureLiveness(t, liveURL)
		case <-deadline:
			t.Fatalf("missing heartbeat %d", i+1)
		}
	}
}
