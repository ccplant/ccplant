//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// The fixture supplies a real, separately supervised subprocess with a Unix
// HTTP endpoint and deterministic shutdown, independent of model credentials.
const provisionerAgentFixture = `
import http.server, os, signal, socketserver, time

class Handler(http.server.BaseHTTPRequestHandler):
    def address_string(self):
        return "local"

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(str(os.getpid()).encode())

def stop(*_):
    time.sleep(2)
    raise SystemExit(0)

signal.signal(signal.SIGTERM, stop)
path = os.environ["AGENTAPI_LOCAL_SOCKET"]
try:
    os.unlink(path)
except FileNotFoundError:
    pass
with open("/tmp/starts", "a") as log:
    log.write(str(os.getpid()) + "\n")
with socketserver.UnixStreamServer(path, Handler) as server:
    server.serve_forever()
`

const provisionerFixtureScript = `
set -eu
umask 077
mkdir -p /tmp/ccplant /home/agentapi
printf 'header = "Authorization: Bearer %s"\n' "$PROVISIONER_TOKEN" >/tmp/lifecycle.curl
exec /fixture-bin/ccplant agent-provisioner --socket /tmp/ccplant/provisioner.sock --settings-file /fixture/settings.json
`

func TestProvisionerServerStateMachine(t *testing.T) {
	namespace := os.Getenv("E2E_SESSION_MANAGER_NAMESPACE")
	image := os.Getenv("E2E_PROVISIONER_IMAGE")
	if namespace == "" || image == "" {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE and E2E_PROVISIONER_IMAGE are required")
	}

	name := apitest.UniqueName()
	kube := func(ctx context.Context, input string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "kubectl", append([]string{"-n", namespace}, args...)...)
		cmd.Stdin = strings.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("kubectl %s: %w: %s", args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(out)), nil
	}
	settings := func(id string) string {
		b, err := json.Marshal(map[string]any{
			"restart_id": id, "session": map[string]string{"id": name, "agent_type": "codex-acp"},
			"startup": map[string]string{"command_wrapper_template": "exec python3 /fixture/agent.py {{ .Command }}"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	manifest := fmt.Sprintf(`
apiVersion: v1
kind: ConfigMap
metadata:
  name: %[1]s
data:
  settings.json: |
    %[2]s
  agent.py: |%[3]s
  start.sh: |%[4]s
---
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  initContainers:
    - name: binary
      image: %[5]q
      command: ["/bin/sh", "-c", "cp /usr/local/bin/ccplant /fixture-bin/ccplant"]
      volumeMounts: [{name: binary, mountPath: /fixture-bin}]
  containers:
    - name: provisioner
      image: python:3.13-alpine
      command: ["/bin/sh", "/fixture/start.sh"]
      workingDir: /tmp
      env:
        - {name: HOME, value: /home/agentapi}
        - {name: PROVISIONER_PROXY_URL, value: "http://127.0.0.1:1"}
        - {name: PROVISIONER_TOKEN, value: "isolated-e2e-fixture"}
        - {name: AGENTAPI_SESSION_ID, value: %[1]q}
      volumeMounts:
        - {name: config, mountPath: /fixture, readOnly: true}
        - {name: binary, mountPath: /fixture-bin, readOnly: true}
  volumes:
    - name: config
      configMap: {name: %[1]s}
    - name: binary
      emptyDir: {}
`, name, settings("initial"), strings.ReplaceAll(provisionerAgentFixture, "\n", "\n    "),
		strings.ReplaceAll(provisionerFixtureScript, "\n", "\n    "), image)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if _, err := kube(ctx, "", "delete", "pod,configmap", name, "--ignore-not-found", "--timeout=35s"); err != nil {
			t.Error(err)
		}
	})
	if _, err := kube(t.Context(), manifest, "create", "-f", "-"); err != nil {
		t.Fatal(err)
	}
	if _, err := kube(t.Context(), "", "wait", "--for=condition=Ready", "pod/"+name, "--timeout=90s"); err != nil {
		t.Fatal(err)
	}

	socket := func(ctx context.Context, route, payload string) (string, error) {
		return kube(ctx, payload, "exec", "-i", name, "-c", "provisioner", "--",
			"python3", "-c", provisionerFixtureHTTPClient, route)
	}
	status := func(ctx context.Context) (string, string, error) {
		raw, err := socket(ctx, "status", "")
		if err != nil {
			return "", "", err
		}
		var out struct {
			Status string
			ID     string `json:"restart_id"`
		}
		err = json.Unmarshal([]byte(raw), &out)
		return out.Status, out.ID, err
	}
	waitStatus := func(want, id string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
		defer cancel()
		for {
			current, currentID, err := status(ctx)
			if err == nil && current == want && currentID == id {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for %s/%s: last status %s/%s (%v)", want, id, current, currentID, err)
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	agentPID := func() string {
		t.Helper()
		pid, err := socket(t.Context(), "agent", "")
		if err != nil || pid == "" {
			t.Fatalf("ready agent is unavailable: %v", err)
		}
		return pid
	}

	waitStatus("ready", "initial")
	initialPID := agentPID()
	restart := func(payload string) error {
		out, err := socket(t.Context(), "restart", payload)
		if err != nil {
			return err
		}
		if out != fmt.Sprint(http.StatusAccepted) {
			return fmt.Errorf("restart returned %s", out)
		}
		return nil
	}
	payload := settings("same-id")
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- restart(payload) }()
	}
	waitStatus("stopping", "initial")
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	waitStatus("ready", "same-id")
	secondPID := agentPID()
	starts, err := kube(t.Context(), "", "exec", name, "-c", "provisioner", "--", "cat", "/tmp/starts")
	if err != nil || secondPID == initialPID || starts != initialPID+"\n"+secondPID {
		t.Fatalf("concurrent duplicate restart did not start exactly one replacement: %q, %v", starts, err)
	}
	if err := restart(settings("next-id")); err != nil {
		t.Fatal(err)
	}
	waitStatus("ready", "next-id")
	nextPID := agentPID()
	if nextPID == secondPID {
		t.Fatal("old agent served traffic after the new restart became ready")
	}
	if _, err := kube(t.Context(), "", "exec", name, "-c", "provisioner", "--", "kill", "-KILL", nextPID); err != nil {
		t.Fatal(err)
	}
	waitStatus("error", "next-id")
	if err := restart(settings("next-id")); err != nil {
		t.Fatal(err)
	}
	waitStatus("ready", "next-id")
	if agentPID() == nextPID {
		t.Fatal("retry after process exit did not start a replacement")
	}
}

const provisionerFixtureHTTPClient = `
import http.client, socket, sys

class UnixConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(65)
        self.sock.connect(self.host)

route = sys.argv[1]
name = "agent" if route == "agent" else "provisioner"
conn = UnixConnection("/tmp/ccplant/" + name + ".sock")
if route == "restart":
    # Read the fixture credential inside the Pod. Never send it in argv.
    with open("/tmp/lifecycle.curl") as config:
        authorization = config.read().split("Bearer ")[1].strip().strip('"')
    conn.request("POST", "/restart", sys.stdin.read(), {"Host": "localhost", "Authorization": "Bearer " + authorization})
    print(conn.getresponse().status)
else:
    conn.request("GET", "/status", headers={"Host": "localhost"})
    response = conn.getresponse()
    if route == "agent" and response.status != 200:
        raise RuntimeError("agent status: " + str(response.status))
    print(response.read().decode())
`
