//go:build e2e

package api_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestDinkReservedSlots(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("live session required")
	}
	namespace, runner := startDinDRunner(t)
	pod := unprivilegedDinDPod(t, namespace, runner).Metadata.Name
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	kubectl := func(args ...string) string {
		output, err := apitest.KubectlCommand(ctx, namespace, args...).Output()
		if err != nil {
			t.Fatalf("kubectl %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(output))
	}
	account := kubectl("get", "pod", pod, "-o", "jsonpath={.spec.serviceAccountName}")
	hash, ok := strings.CutPrefix(account, "dink-instance-")
	if !ok || len(hash) != 24 {
		t.Fatalf("unexpected daemon account %q", account)
	}
	as := "--as=system:serviceaccount:" + namespace + ":" + account
	for _, check := range [][]string{{"list", "configmaps"}, {"get", "secrets"}, {"get", "pods/" + pod}, {"create", "pods/" + pod, "--subresource=exec"}} {
		args := append([]string{"auth", "can-i", as}, check...)
		out, err := apitest.KubectlCommand(ctx, namespace, args...).Output()
		if err == nil || strings.TrimSpace(string(out)) != "no" {
			t.Fatalf("expected denial for %v: %s %v", check, out, err)
		}
	}
	denied, err := apitest.KubectlCommand(ctx, namespace, "create", "configmap", "unreserved-"+hash, as, "--dry-run=server", "--from-literal=check=true").CombinedOutput()
	if err == nil || !strings.Contains(string(denied), "reserved slot") {
		t.Fatalf("missing admission rejection: %v %s", err, denied)
	}
	docker := func(args ...string) string {
		cmd := append([]string{"exec", pod, "-c", "agentapi", "--", "docker"}, args...)
		output, err := apitest.KubectlCommand(ctx, namespace, cmd...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v %s", args[0], err, output)
		}
		return strings.TrimSpace(string(output))
	}
	child := "dink-" + hash + "-container-0"
	var previous string
	for range 2 {
		docker("run", "-d", "--name", "slot-check", "busybox:1.37", "sleep", "180")
		uid := kubectl("get", "pod", child, "-o", "jsonpath={.metadata.uid}")
		if uid == "" || uid == previous {
			t.Fatal("missing new child Pod UID")
		}
		previous = uid
		if result := docker("exec", "slot-check", "sh", "-ec", "test ! -e /var/run/secrets/kubernetes.io/serviceaccount/token && echo tokenless"); result != "tokenless" {
			t.Fatalf("exec output %q", result)
		}
		docker("rm", "-f", "slot-check")
		kubectl("wait", "--for=delete", "pod/"+child, "--timeout=40s")
	}
}
