//go:build e2e

package api_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRunnerGoBin(t *testing.T) {
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	pod := os.Getenv("E2E_PARAM_RUNNER_POD")
	if namespace == "" || pod == "" {
		t.Fatal("manager_namespace and runner_pod must identify a running runner in the dedicated preview")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	const check = `
test "$(id -u)" -ne 0
test -d /tmp/gobin
test "$(stat -c '%u' /tmp/gobin)" -eq 0
test ! -w /tmp/gobin
test -z "${GOBIN:-}"
test "${GOPATH:-}" = "$HOME/go"
case ":$PATH:" in
  *:/tmp/gobin:*) exit 1 ;;
esac
case ":$PATH:" in
  *:"$HOME/go/bin":*) ;;
  *) exit 1 ;;
esac
`
	output, err := apitest.KubectlCommand(ctx, namespace, "exec", pod, "-c", "agentapi", "--", "sh", "-ex", "-c", check).CombinedOutput()
	if err != nil {
		t.Fatalf("verify Go binary paths in runner %s: %v\n%s", pod, err, output)
	}
}
