package apitest

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

// KubectlCommand centralizes the Kubernetes executable boundary for live E2E
// fixtures. E2E_KUBECTL may point at a remote-cluster wrapper; it is executed
// directly, without a shell or implicit argument parsing.
func KubectlCommand(ctx context.Context, namespace string, args ...string) *exec.Cmd {
	executable := strings.TrimSpace(os.Getenv("E2E_KUBECTL"))
	if executable == "" {
		executable = "kubectl"
	}
	commandArgs := make([]string, 0, len(args)+2)
	commandArgs = append(commandArgs, "-n", namespace)
	commandArgs = append(commandArgs, args...)
	return exec.CommandContext(ctx, executable, commandArgs...)
}
