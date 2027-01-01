package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func newHeartbeatTestManager(t *testing.T, client kubernetes.Interface) (*config.Config, *services.KubernetesSessionManager) {
	t.Helper()
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test", ProvisionerToken: "test-provisioner",
	}}
	manager, err := services.NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Shutdown(time.Second) })
	return cfg, manager
}

func TestManagerHeartbeatResumesAfterUnresponsiveAPIs(t *testing.T) {
	for _, blockedAPI := range []string{"parent", "kubernetes"} {
		t.Run(blockedAPI, func(t *testing.T) {
			var kubeCalls, parentCalls atomic.Int32
			unblocked := make(chan struct{})
			kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if kubeCalls.Add(1) == 1 && blockedAPI == "kubernetes" {
					select {
					case <-r.Context().Done():
						close(unblocked)
					case <-time.After(3 * time.Second):
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"kind":"ServiceList","apiVersion":"v1","items":[]}`)
			}))
			defer kube.Close()
			parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if parentCalls.Add(1) == 1 && blockedAPI == "parent" {
					select {
					case <-r.Context().Done():
						close(unblocked)
					case <-time.After(3 * time.Second):
					}
					return
				}
				_, _ = io.WriteString(w, `{"allocated_runner_ids":[]}`)
			}))
			defer parent.Close()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: kube.URL})
			if err != nil {
				t.Fatal(err)
			}
			cfg, manager := newHeartbeatTestManager(t, client)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			attempt := managerHeartbeatAttempt(parent.URL, "manager", "test", cfg, manager, func(string) {})
			iterations := 0
			runManagerHeartbeatLoop(ctx, 10*time.Millisecond, 300*time.Millisecond, func(attemptCtx context.Context) {
				attempt(attemptCtx)
				iterations++
				if iterations == 2 {
					cancel()
				}
			})
			if iterations != 2 || kubeCalls.Load() != 2 {
				t.Fatalf("iterations = %d, Kubernetes requests = %d", iterations, kubeCalls.Load())
			}
			select {
			case <-unblocked:
			case <-time.After(time.Second):
				t.Fatal("stalled HTTP request was not canceled")
			}
			wantParentCalls := int32(2)
			if blockedAPI == "kubernetes" {
				wantParentCalls = 1
			}
			if parentCalls.Load() != wantParentCalls {
				t.Fatalf("parent requests = %d, want %d", parentCalls.Load(), wantParentCalls)
			}
		})
	}
}

func TestManagerHeartbeatSharesAllocationSnapshot(t *testing.T) {
	var requests atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{"allocated_runner_ids":[],"pools":[{"pool":"one","enabled":true},{"pool":"two","enabled":true},{"pool":"draining","enabled":true,"draining":true}]}`)
	}))
	defer parent.Close()
	client := fake.NewSimpleClientset()
	cfg, manager := newHeartbeatTestManager(t, client)
	manager.ConfigureSessionRunnerPool(parent.URL, "manager", "test", "one")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	managerHeartbeatAttempt(parent.URL, "manager", "test", cfg, manager, func(string) {})(ctx)
	if requests.Load() != 1 {
		t.Fatalf("parent requests = %d, want one", requests.Load())
	}
	stockCounts := 0
	for _, action := range client.Actions() {
		if action.Matches("list", "services") {
			stockCounts++
		}
	}
	// Each enabled pool makes total, ordinary, DinD and identity counts.
	// The draining pool makes two Service lists for purge protection.
	if stockCounts < 11 {
		t.Fatalf("Service lists = %d, expected all pools to reconcile", stockCounts)
	}
}

func TestStartupPurgeRetries503AndPreservesAllocatedRunner(t *testing.T) {
	var requests atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Manager-Allocation-Snapshot") != "true" {
			t.Error("startup purge must request a read-only snapshot")
		}
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path != "/internal/session-managers/manager/heartbeat" {
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, `{"allocated_runner_ids":["allocated"]}`)
	}))
	defer parent.Close()
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: "agentapi-session-allocated-svc", Namespace: "test",
		Labels: map[string]string{
			"app.kubernetes.io/managed-by": "agentapi-proxy", "agentapi.proxy/stock": "true",
			"agentapi.proxy/session-id": "allocated",
		},
	}}
	client := fake.NewSimpleClientset(svc)
	_, manager := newHeartbeatTestManager(t, client)
	manager.ConfigureSessionRunnerPool(parent.URL, "manager", "test", "pool")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := purgeSessionManagerStock(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 {
		t.Fatalf("parent requests = %d, want 2", requests.Load())
	}
	if _, err := client.CoreV1().Services("test").Get(ctx, svc.Name, metav1.GetOptions{}); err != nil {
		t.Fatalf("allocated Service was removed: %v", err)
	}
}

func TestManagerHeartbeatPausesAfterUnauthorized(t *testing.T) {
	var requests atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer parent.Close()
	cfg, manager := newHeartbeatTestManager(t, fake.NewSimpleClientset())
	attempt := managerHeartbeatAttempt(parent.URL, "manager", "test", cfg, manager, func(string) {})
	attempt(t.Context())
	attempt(t.Context())
	if requests.Load() != 1 {
		t.Fatalf("heartbeat requests = %d, want one", requests.Load())
	}
}
