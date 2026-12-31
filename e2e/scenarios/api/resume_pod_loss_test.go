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
	"testing"
	"time"
)

// The parent fixture issues probes for three accepted, overdue resumes.
// Services stay visible throughout. Only the production manager reads Pods.
func TestResumePodLoss(t *testing.T) {
	binary := os.Getenv("E2E_MANAGER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_MANAGER_BINARY to the absolute ccplant binary path")
	}
	type observation struct {
		AllocationID, UID, Reason string
		Generation                int64
		Since                     time.Time
		Missing                   bool
	}
	reports := make(chan map[string]observation, 2)
	ids := []string{"lost", "evicted", "slow"}
	since := time.Now().UTC().Add(-3 * time.Minute)
	probes := map[string]observation{}
	var services []any
	for _, id := range ids {
		probes[id] = observation{AllocationID: "allocation-" + id, Generation: 7, Since: since}
		services = append(services, map[string]any{"metadata": map[string]any{"name": "agentapi-session-" + id + "-svc", "namespace": "fixture", "labels": map[string]string{"agentapi.proxy/session-id": id, "agentapi.proxy/session-pool": "fixture"}}})
	}
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/session-managers/fixture/runtime-profile":
			_, _ = io.WriteString(w, `{"profile":{"version":1}}`)
		case "/internal/session-managers/fixture/heartbeat":
			var input struct {
				Reports map[string]observation `json:"resume_observations"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil && err != io.EOF {
				t.Error(err)
			}
			if len(input.Reports) > 0 {
				select {
				case reports <- input.Reports:
				default:
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"allocated_runner_ids": ids, "resume_probes": probes})
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(parent.Close)
	fallback := newHeartbeatKubernetesFixture(t)
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/services") && strings.Contains(r.URL.Query().Get("labelSelector"), "session-pool"):
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "ServiceList", "items": services})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/services/agentapi-session-"):
			for i, id := range ids {
				if strings.HasSuffix(r.URL.Path, "/agentapi-session-"+id+"-svc") {
					_ = json.NewEncoder(w).Encode(services[i])
					return
				}
			}
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, "/pods/agentapi-session-evicted"):
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Pod","metadata":{"uid":"failed-uid"},"status":{"phase":"Failed","reason":"Evicted"}}`)
		case strings.HasSuffix(r.URL.Path, "/pods/agentapi-session-slow"):
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Pod","metadata":{"uid":"starting-uid"},"status":{"phase":"Pending"}}`)
		case r.Method == http.MethodDelete:
			t.Errorf("unexpected deletion %s", r.URL.Path)
			w.WriteHeader(403)
		default:
			fallback.ServeHTTP(w, r)
		}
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
		"AGENTAPI_K8S_SESSION_NAMESPACE=fixture", "AGENTAPI_K8S_SESSION_PVC_ENABLED=false",
		"AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN=fixture-provisioner",
		"AGENTAPI_SESSION_MANAGER_AUTO_UPGRADE=false",
		"AGENTAPI_KUBERNETES_SESSION_OTEL_COLLECTOR_ENABLED=false",
	}, "session-manager", "--port", port, "--metrics-port", metricsPort)
	liveURL := "http://127.0.0.1:" + port + "/livez"
	waitForBrokerFixture(t, liveURL)

	select {
	case got := <-reports:
		for id, want := range probes {
			if id == "lost" {
				want.Missing = true
			}
			if id == "evicted" {
				want.UID = "failed-uid"
				want.Reason = "Evicted"
			}
			if got[id] != want {
				t.Errorf("%s observation = %+v, want %+v", id, got[id], want)
			}
		}
	case <-time.After(80 * time.Second):
		t.Fatal("manager never reported the requested observations")
	}
}
