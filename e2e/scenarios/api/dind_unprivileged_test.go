//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestDinDUnprivileged proves that a real DinD session has no privileged
// container while remaining able to build an image and run a nested container.
func TestDinDUnprivileged(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}

	c := client(t)
	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool":        pool,
			"agent_type":  envOrDefault("E2E_PARAM_AGENT_TYPE", "pi"),
			"session_ttl": "10m",
			"docker":      map[string]any{"enabled": true},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 90*time.Second)
	pod := unprivilegedDinDPod(t, namespace, runnerID)
	if pod.Spec.HostUsers == nil || *pod.Spec.HostUsers {
		t.Fatalf("DinD pod hostUsers = %v, want false", pod.Spec.HostUsers)
	}
	if pod.Spec.RuntimeClassName != "" {
		t.Fatalf("DinD pod runtimeClassName = %q, want cluster default", pod.Spec.RuntimeClassName)
	}
	var found bool
	for _, container := range pod.Spec.Containers {
		if container.Name != "docker-dind" {
			continue
		}
		found = true
		if container.SecurityContext.Privileged != nil && *container.SecurityContext.Privileged {
			t.Fatal("docker-dind container is privileged")
		}
		if container.SecurityContext.ProcMount != "Unmasked" {
			t.Fatalf("docker-dind procMount = %q, want Unmasked", container.SecurityContext.ProcMount)
		}
		if !containsAll(container.SecurityContext.Capabilities.Add, "SYS_ADMIN", "NET_ADMIN", "SETUID", "SETGID") {
			t.Fatalf("docker-dind added capabilities = %v, want Pod-userns-scoped DinD capabilities", container.SecurityContext.Capabilities.Add)
		}
	}
	if !found {
		t.Fatal("runner pod has no docker-dind container")
	}

	assertDinDBuildAndRun(t, namespace, pod.Metadata.Name)
}

type dindSecurityPod struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		RuntimeClassName string `json:"runtimeClassName"`
		HostUsers        *bool  `json:"hostUsers"`
		Containers       []struct {
			Name            string `json:"name"`
			SecurityContext struct {
				Privileged   *bool  `json:"privileged"`
				ProcMount    string `json:"procMount"`
				Capabilities struct {
					Add []string `json:"add"`
				} `json:"capabilities"`
			} `json:"securityContext"`
		} `json:"containers"`
	} `json:"spec"`
}

func unprivilegedDinDPod(t *testing.T, namespace, runnerID string) dindSecurityPod {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-l", "agentapi.proxy/session-id="+runnerID, "-o", "json").Output()
	if err != nil {
		t.Fatalf("get runner pod with E2E_KUBECTL: %v", err)
	}
	var list struct {
		Items []dindSecurityPod `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode runner pods: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("runner %s matched %d pods, want 1", runnerID, len(list.Items))
	}
	return list.Items[0]
}

func containsAll(actual []string, expected ...string) bool {
	set := make(map[string]struct{}, len(actual))
	for _, value := range actual {
		set[value] = struct{}{}
	}
	for _, value := range expected {
		if _, ok := set[value]; !ok {
			return false
		}
	}
	return true
}

func assertDinDBuildAndRun(t *testing.T, namespace, podName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	fixturePath := "/home/agentapi/workdir/.dind-unprivileged-e2e"
	copyCommand := fmt.Sprintf("rm -rf %[1]s && mkdir -p %[1]s/lib && cp /bin/busybox %[1]s/busybox && loader=$(ldd /bin/busybox | awk '/ld-musl/{print $1; exit}') && test -n \"$loader\" && cp \"$loader\" %[1]s/lib/ && chmod 0755 %[1]s/busybox && chown -R 999:999 %[1]s", fixturePath)
	if output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "docker-dind", "--", "sh", "-ec", copyCommand).CombinedOutput(); err != nil {
		t.Fatalf("prepare static DinD fixture: %v: %s", err, strings.TrimSpace(string(output)))
	}
	buildAndRun := fmt.Sprintf(`
cd %[1]s
printf '%%s\n' 'FROM scratch' 'COPY busybox /busybox' 'COPY lib /lib' 'CMD ["/busybox","echo","dind-unprivileged-ok"]' > Dockerfile
docker build -t ccplant-dind-unprivileged-e2e . >/dev/null
test "$(docker run --rm ccplant-dind-unprivileged-e2e)" = "dind-unprivileged-ok"
docker network create ccplant-dind-unprivileged-e2e >/dev/null
docker run -d --name ccplant-dind-server --network ccplant-dind-unprivileged-e2e --entrypoint /busybox ccplant-dind-unprivileged-e2e sh -c 'while true; do printf "dind-network-ok\n" | /busybox nc -l -p 8080; done' >/dev/null
test "$(docker run --rm --network ccplant-dind-unprivileged-e2e --entrypoint /busybox ccplant-dind-unprivileged-e2e nc -w 5 ccplant-dind-server 8080)" = "dind-network-ok"
docker rm -f ccplant-dind-server >/dev/null
docker network rm ccplant-dind-unprivileged-e2e >/dev/null
docker image rm ccplant-dind-unprivileged-e2e >/dev/null
rm -rf %[1]s
`, fixturePath)
	if output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--", "sh", "-ec", buildAndRun).CombinedOutput(); err != nil {
		t.Fatalf("build image and run nested container through unprivileged DinD: %v: %s", err, strings.TrimSpace(string(output)))
	}
}
