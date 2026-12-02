//go:build e2e

package api_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestProvisionRequestStateMachine(t *testing.T) {
	manager := sessionManagerClient(t)
	namespace := os.Getenv("E2E_SESSION_MANAGER_NAMESPACE")
	master := os.Getenv("E2E_SESSION_MANAGER_PROVISIONER_TOKEN")
	if namespace == "" || master == "" {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE and E2E_SESSION_MANAGER_PROVISIONER_TOKEN are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	for _, terminal := range []string{"ready", "error"} {
		t.Run(terminal, func(t *testing.T) {
			id := apitest.UniqueName()
			service := "agentapi-session-" + id + "-svc"
			sessionPath := "/sessions/" + id
			allocPath := "/allocations/external/" + id
			provisionPath := "/" + id + "/provision-requests"
			mac := hmac.New(sha256.New, []byte(master))
			_, _ = mac.Write([]byte("session-control-auth:v1\x00" + id))
			provisioner := *manager
			provisioner.baseURL = strings.TrimSuffix(manager.baseURL, sessionManagerRoutePrefix) + "/internal/session-provisioners"
			provisioner.token = base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

			call := func(c *sessionManagerTestClient, method, path string, in, out any, want int) {
				t.Helper()
				status, err := c.do(ctx, method, path, in, out)
				if err != nil {
					t.Fatal(err)
				}
				if status != want {
					t.Fatalf("%s %s returned %d, want %d", method, path, status, want)
				}
			}

			// A selector-free session Service is sufficient for GetSession to restore
			// the session. Synthetic provisioners exercise the production pull routes
			// without racing a real agent or scheduling a workload.
			t.Cleanup(func() {
				clean, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				for _, path := range []string{sessionPath + "/pending-allocation", sessionPath, sessionPath + "/provision-request"} {
					status, err := manager.do(clean, http.MethodDelete, path, nil, nil)
					if err != nil || (status != http.StatusOK && status != http.StatusNoContent && status != http.StatusNotFound) {
						t.Errorf("cleanup %s returned %d: %v", path, status, err)
					}
				}
				if err := apitest.KubectlCommand(clean, namespace, "delete", "service", service, "--ignore-not-found", "--wait=false").Run(); err != nil {
					t.Errorf("cleanup service: %v", err)
				}
			})
			fixture := apitest.KubectlCommand(ctx, namespace, "create", "-f", "-")
			fixture.Stdin = strings.NewReader(fmt.Sprintf(`apiVersion: v1
kind: Service
metadata:
  name: %s
  labels:
    agentapi.proxy/session-id: %s
    agentapi.proxy/user-id: e2e-provision
  annotations:
    agentapi.proxy/agent-type: codex-acp
spec:
  ports:
    - port: 9000
`, service, id))
			if err := fixture.Run(); err != nil {
				t.Fatalf("create session Service: %v", err)
			}
			call(manager, http.MethodPost, allocPath, map[string]any{
				"manager_id": id, "provision_settings": map[string]any{},
				"request": map[string]string{"user_id": "e2e-provision", "scope": "user"},
			}, nil, http.StatusAccepted)

			type request struct {
				ID    string `json:"request_id"`
				Owner string `json:"claimed_by"`
			}
			type result struct {
				code    int
				request request
				err     error
			}
			get := func(pod string) result {
				var req request
				code, err := provisioner.do(ctx, http.MethodGet, provisionPath+"?pod_name="+pod, nil, &req)
				return result{code: code, request: req, err: err}
			}
			start := make(chan struct{})
			results := make(chan result, 2)
			for _, pod := range []string{"pod-a", "pod-b"} {
				go func() { <-start; results <- get(pod) }()
			}
			close(start)
			var winner request
			for range 2 {
				res := <-results
				if res.err != nil {
					t.Fatal(res.err)
				}
				switch res.code {
				case http.StatusOK:
					if winner.ID != "" {
						t.Fatal("two provisioners claimed the same request")
					}
					winner = res.request
				case http.StatusNoContent:
				default:
					t.Fatalf("unexpected claim status %d", res.code)
				}
			}
			if winner.ID == "" || winner.Owner == "" {
				t.Fatal("no provisioner claimed the request")
			}

			connect := func(pod string) {
				call(&provisioner, http.MethodPost, "/connect", map[string]string{"session_id": id, "pod_name": pod}, nil, http.StatusOK)
			}
			report := func(id, status, pod, message string, want int) {
				call(&provisioner, http.MethodPost, provisionPath+"/"+id+"/status", map[string]string{
					"status": status, "pod_name": pod, "message": message,
				}, nil, want)
			}
			type session struct {
				Status    string    `json:"status"`
				UpdatedAt time.Time `json:"updated_at"`
			}
			readSession := func() session {
				var s session
				call(manager, http.MethodGet, sessionPath, nil, &s, http.StatusOK)
				return s
			}
			waitSessionStatus := func(want string) session {
				t.Helper()
				deadline := time.Now().Add(10 * time.Second)
				for {
					s := readSession()
					if s.Status == want {
						return s
					}
					if time.Now().After(deadline) {
						t.Fatalf("terminal session status = %s, want %s", s.Status, want)
					}
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(100 * time.Millisecond):
					}
				}
			}
			connect("replacement")
			report(winner.ID, terminal, "replacement", "", http.StatusInternalServerError)
			report(winner.ID, "provisioning", winner.Owner, "", http.StatusOK)
			report(winner.ID, terminal, winner.Owner, "first", http.StatusOK)
			wantStatus := terminal
			if terminal == "ready" {
				wantStatus = "active"
			}
			// The request Secret commit and its projection into the canonical
			// session are separate operations. A different manager replica may
			// serve the read before it replays the committed result.
			first := waitSessionStatus(wantStatus)

			version := func() string {
				raw, err := apitest.KubectlCommand(ctx, namespace, "get", "secret",
					"agentapi-provision-request-"+id, "-o", "jsonpath={.metadata.resourceVersion}").Output()
				if err != nil || len(raw) == 0 {
					t.Fatalf("read request resourceVersion: %v", err)
				}
				return string(raw)
			}
			priorVersion := version()
			report(winner.ID, terminal, winner.Owner, "replay", http.StatusOK)
			connect(winner.Owner)
			// A load-balanced read may come from another replica whose local
			// activity timestamp differs. The durable request version and the
			// projected state are the replay invariants.
			if got := readSession(); got.Status != first.Status || version() != priorVersion {
				t.Fatalf("terminal replay or same-owner connect changed session/request: before=%+v after=%+v", first, got)
			}
			connect("replacement")
			if stale := get(winner.Owner); stale.err != nil || stale.code != http.StatusNoContent {
				t.Fatalf("old owner claim returned %d: %v", stale.code, stale.err)
			}
			replacement := get("replacement")
			if replacement.err != nil {
				t.Fatal(replacement.err)
			}
			if terminal == "error" {
				requireManagerStatus(t, replacement.code, http.StatusNoContent)
				if version() != priorVersion {
					t.Fatal("error request was requeued")
				}
				return
			}
			requireManagerStatus(t, replacement.code, http.StatusOK)
			if replacement.request.ID == "" || replacement.request.ID == winner.ID || replacement.request.Owner != "replacement" {
				t.Fatal("replacement did not claim a distinct generation")
			}
			report(winner.ID, "error", "replacement", "stale generation", http.StatusInternalServerError)
			report(replacement.request.ID, "error", "replacement", "replacement failed", http.StatusOK)
			_ = waitSessionStatus("error")
		})
	}
}
