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

func TestServerBinarySplit(t *testing.T) {
	namespace := os.Getenv("E2E_SESSION_MANAGER_NAMESPACE")
	image := os.Getenv("E2E_PROVISIONER_IMAGE")
	if namespace == "" || image == "" {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE and E2E_PROVISIONER_IMAGE are required")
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
  containers:
    - name: verify
      image: %[2]q
      command: ["/bin/sh", "-ec"]
      args:
        - |
          grep -Eq '^ID=debian$' /etc/os-release
          cli_help=$(/usr/local/bin/ccplant --help)
          server_help=$(/usr/local/bin/ccplant-server --help)
          if printf '%%s\n' "$cli_help" | grep -Eq '^[[:space:]]+(server|kv-store)[[:space:]]'; then
            echo 'ccplant unexpectedly exposes a CGO-backed command' >&2
            exit 1
          fi
          printf '%%s\n' "$server_help" | grep -Eq '^[[:space:]]+kv-store[[:space:]]'
          /usr/local/bin/ccplant-server kv-store --help >/dev/null
          /usr/local/bin/ccplant-server server --help >/dev/null
          if ldd /usr/local/bin/ccplant >/tmp/ccplant-ldd 2>&1; then
            echo 'ccplant unexpectedly has dynamic dependencies' >&2
            cat /tmp/ccplant-ldd >&2
            exit 1
          fi
          ldd /usr/local/bin/ccplant-server | grep -q 'libc.so'
          echo verified-server-binary-split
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
		logs, _ := kube(t.Context(), "", "logs", name, "-c", "verify")
		t.Fatalf("binary verification pod failed: %v: %s", err, logs)
	}
	logs, err := kube(t.Context(), "", "logs", name, "-c", "verify")
	if err != nil {
		t.Fatal(err)
	}
	if logs != "verified-server-binary-split" {
		t.Fatalf("unexpected verification output: %q", logs)
	}
}
