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

func TestACPFilesystemCallbacks(t *testing.T) {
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
kind: ConfigMap
metadata:
  name: %[1]s
data:
  fake-agent.sh: |
    #!/bin/sh
    set -eu

    IFS= read -r initialize
    printf '%%s\n' "$initialize" | grep -F '"method":"initialize"' >/dev/null
    printf '%%s\n' "$initialize" | grep -F '"readTextFile":true' >/dev/null
    printf '%%s\n' "$initialize" | grep -F '"writeTextFile":true' >/dev/null
    printf '{"jsonrpc":"2.0","id":"1","result":{"protocolVersion":1,"agentCapabilities":{}}}\n'

    IFS= read -r session_new
    printf '%%s\n' "$session_new" | grep -F '"method":"session/new"' >/dev/null
    printf '{"jsonrpc":"2.0","id":"2","result":{"sessionId":"fixture-session"}}\n'
    sleep 1

    printf '{"jsonrpc":"2.0","id":101,"method":"fs/read_text_file","params":{"sessionId":"fixture-session","path":"/tmp/acp-workspace/read.txt","line":2,"limit":1}}\n'
    IFS= read -r read_response
    printf '%%s\n' "$read_response" | grep -F '"result":{"content":"two\n"}' >/dev/null
    if printf '%%s\n' "$read_response" | grep -F '"text"' >/dev/null; then
      echo 'read response used legacy text field' >&2
      exit 1
    fi

    printf '{"jsonrpc":"2.0","id":102,"method":"fs/write_text_file","params":{"sessionId":"fixture-session","path":"/tmp/acp-workspace/created.txt","content":"created"}}\n'
    IFS= read -r write_response
    printf '%%s\n' "$write_response" | grep -F '"result":{}' >/dev/null
    test "$(cat /tmp/acp-workspace/created.txt)" = created

    printf '{"jsonrpc":"2.0","id":103,"method":"fs/write_text_file","params":{"sessionId":"fixture-session","path":"/tmp/outside.txt","content":"blocked"}}\n'
    IFS= read -r outside_response
    printf '%%s\n' "$outside_response" | grep -F '"code":-32602' >/dev/null
    test ! -e /tmp/outside.txt

    printf '{"jsonrpc":"2.0","id":104,"method":"fs/write_text_file","params":{"sessionId":"fixture-session","path":"/tmp/acp-workspace/escape/escaped.txt","content":"blocked"}}\n'
    IFS= read -r symlink_response
    printf '%%s\n' "$symlink_response" | grep -F '"code":-32000' >/dev/null
    test ! -e /tmp/acp-outside/escaped.txt

    printf '{"jsonrpc":"2.0","id":105,"method":"fs/read_text_file","params":{"sessionId":"foreign-session","path":"/tmp/acp-workspace/read.txt"}}\n'
    IFS= read -r foreign_response
    printf '%%s\n' "$foreign_response" | grep -F '"code":-32602' >/dev/null

    printf '{"jsonrpc":"2.0","id":106,"method":"fs/read_text_file","params":{"sessionId":"fixture-session","path":"read.txt"}}\n'
    IFS= read -r relative_response
    printf '%%s\n' "$relative_response" | grep -F '"code":-32602' >/dev/null
---
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  containers:
    - name: verify
      image: %[2]q
      command: ["/bin/sh", "-ec"]
      args:
        - |
          mkdir -p /tmp/acp-workspace /tmp/acp-outside
          printf 'one\ntwo\nthree\n' > /tmp/acp-workspace/read.txt
          ln -s /tmp/acp-outside /tmp/acp-workspace/escape
          /usr/local/bin/ccplant acp-server --cwd /tmp/acp-workspace -- /fixtures/fake-agent.sh
          test "$(cat /tmp/acp-workspace/created.txt)" = created
          test ! -e /tmp/outside.txt
          test ! -e /tmp/acp-outside/escaped.txt
          echo verified-acp-filesystem-callback-boundary
      volumeMounts:
        - name: fixture
          mountPath: /fixtures
          readOnly: true
  volumes:
    - name: fixture
      configMap:
        name: %[1]s
        defaultMode: 0555
`, name, image)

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
	if _, err := kube(t.Context(), "", "wait", "--for=jsonpath={.status.phase}=Succeeded", "pod/"+name, "--timeout=2m"); err != nil {
		logs, _ := kube(t.Context(), "", "logs", name)
		t.Fatalf("ACP filesystem callback pod failed: %v: %s", err, logs)
	}
	logs, err := kube(t.Context(), "", "logs", name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs, "verified-acp-filesystem-callback-boundary") {
		t.Fatalf("unexpected verification output: %q", logs)
	}
}
