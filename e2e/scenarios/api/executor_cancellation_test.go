//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestExecutorCancellation(t *testing.T) {
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	image := strings.TrimSpace(os.Getenv("E2E_CCPLANT_IMAGE"))
	if namespace == "" || image == "" {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE and E2E_CCPLANT_IMAGE are required")
	}
	if !strings.Contains(image, "@sha256:") {
		t.Fatal("E2E_CCPLANT_IMAGE must use an immutable sha256 digest")
	}

	name := apitest.UniqueName()
	kube := func(ctx context.Context, input string, args ...string) (string, error) {
		cmd := apitest.KubectlCommand(ctx, namespace, args...)
		cmd.Stdin = strings.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("kubectl %s: %w: %s", args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(out)), nil
	}

	manifest := fmt.Sprintf(`
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  volumes:
    - name: audit-socket
      emptyDir: {}
  initContainers:
    - name: audit-fixture
      image: python:3.13-alpine
      restartPolicy: Always
      volumeMounts:
        - {name: audit-socket, mountPath: /audit}
      command: ["python3", "-c"]
      args:
        - |
          import http.server, json, os, socketserver

          class Handler(http.server.BaseHTTPRequestHandler):
              def log_message(self, *args):
                  pass

              def do_POST(self):
                  event = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                  self.send_response(204 if self.path == "/internal/executor-audit-events" and event.get("id") else 400)
                  self.end_headers()

          path = "/audit/audit.sock"
          if os.path.exists(path):
              os.unlink(path)
          with socketserver.UnixStreamServer(path, Handler) as server:
              os.chmod(path, 0o666)
              server.serve_forever()
  containers:
    - name: verify
      volumeMounts:
        - {name: audit-socket, mountPath: /audit}
      image: %[2]q
      command: ["/bin/sh", "-ec"]
      args:
        - |
          socket=/tmp/executor.sock
          workspace=/tmp/workspace
          mkdir -p "$workspace"
          cd "$workspace"
          CCPLANT_EXECUTOR_AUDIT_SOCKET= /usr/local/bin/ccplant executor-server --socket "$socket" --workspace-root "$workspace" --shell /bin/sh >/tmp/executor.log 2>&1 &
          server_pid=$!
          trap 'kill "$server_pid" 2>/dev/null || true' EXIT
          attempts=0
          while [ ! -S "$socket" ]; do
            attempts=$((attempts + 1))
            [ "$attempts" -lt 100 ] || { cat /tmp/executor.log >&2; exit 1; }
            sleep 0.1
          done
          if CCPLANT_EXECUTOR_SOCKET="$socket" /usr/local/bin/ccplant executor-client -c 'touch must-not-run' >/tmp/rejection.log 2>&1; then
            echo 'executor accepted a command without audit' >&2
            exit 1
          fi
          grep -F 'executor audit socket is not configured' /tmp/rejection.log
          test ! -e must-not-run
          kill "$server_pid"
          wait "$server_pid" || true
          socket=/tmp/audit-disabled-executor.sock
          CCPLANT_EXECUTOR_AUDIT_DISABLED=1 CCPLANT_EXECUTOR_AUDIT_SOCKET=/tmp/unreachable-audit.sock \
            /usr/local/bin/ccplant executor-server --socket "$socket" --workspace-root "$workspace" --shell /bin/sh >/tmp/executor.log 2>&1 &
          server_pid=$!
          attempts=0
          while [ ! -S "$socket" ]; do
            attempts=$((attempts + 1))
            [ "$attempts" -lt 100 ] || { cat /tmp/executor.log >&2; exit 1; }
            sleep 0.1
          done
          CCPLANT_EXECUTOR_SOCKET="$socket" /usr/local/bin/ccplant executor-client -c 'touch audit-disabled-ran'
          test -f audit-disabled-ran
          kill "$server_pid"
          wait "$server_pid" || true
          socket=/tmp/audited-executor.sock
          attempts=0
          while [ ! -S /audit/audit.sock ]; do
            attempts=$((attempts + 1))
            [ "$attempts" -lt 100 ] || exit 1
            sleep 0.1
          done
          CCPLANT_EXECUTOR_AUDIT_SOCKET=/audit/audit.sock /usr/local/bin/ccplant executor-server --socket "$socket" --workspace-root "$workspace" --shell /bin/sh >/tmp/executor.log 2>&1 &
          server_pid=$!
          trap 'kill "$server_pid" 2>/dev/null || true' EXIT
          attempts=0
          while [ ! -S "$socket" ]; do
            attempts=$((attempts + 1))
            [ "$attempts" -lt 100 ] || { cat /tmp/executor.log >&2; exit 1; }
            sleep 0.1
          done
          cd "$workspace"
          CCPLANT_EXECUTOR_SOCKET="$socket" CCPLANT_EXECUTOR_REQUIRED=1 \
            /usr/local/bin/ccplant executor-client -c \
            'trap "" TERM; sh -c '\''trap "" TERM; while :; do sleep 1; done'\'' & echo "$$ $!" > /tmp/workspace/pids; wait' &
          client_pid=$!
          attempts=0
          while [ ! -s "$workspace/pids" ]; do
            attempts=$((attempts + 1))
            [ "$attempts" -lt 100 ] || { cat /tmp/executor.log >&2; exit 1; }
            sleep 0.1
          done
          kill -TERM "$client_pid"
          attempts=0
          while kill -0 "$client_pid" 2>/dev/null; do
            attempts=$((attempts + 1))
            [ "$attempts" -lt 50 ] || { echo "executor client did not stop" >&2; exit 1; }
            sleep 0.1
          done
          wait "$client_pid" || true
          for pid in $(cat "$workspace/pids"); do
            attempts=0
            while kill -0 "$pid" 2>/dev/null; do
              attempts=$((attempts + 1))
              [ "$attempts" -lt 50 ] || { echo "cancelled child $pid survived" >&2; exit 1; }
              sleep 0.1
            done
          done
          echo verified-executor-process-group-cancellation
`, name, image)

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if _, err := kube(ctx, "", "delete", "pod", name, "--ignore-not-found", "--timeout=35s"); err != nil {
			t.Error(err)
		}
	})
	if _, err := kube(t.Context(), manifest, "create", "-f", "-"); err != nil {
		t.Fatal(err)
	}
	if _, err := kube(t.Context(), "", "wait", "--for=jsonpath={.status.phase}=Succeeded", "pod/"+name, "--timeout=2m"); err != nil {
		logs, _ := kube(t.Context(), "", "logs", name)
		t.Fatalf("executor cancellation pod failed: %v: %s", err, logs)
	}
	logs, err := kube(t.Context(), "", "logs", name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs, "verified-executor-process-group-cancellation") {
		t.Fatalf("unexpected verification output: %q", logs)
	}
}
