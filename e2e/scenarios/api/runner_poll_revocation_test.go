//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunnerPollRevocation(t *testing.T) {
	binary := os.Getenv("E2E_MANAGER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_MANAGER_BINARY to the absolute path of ccplant")
	}
	var polls atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/internal/session-runners/allocations/next" || r.URL.Query().Get("pool") != "fixture" || r.Header.Get("X-Session-Runner-ID") != "runner" || r.Header.Get("Authorization") != "Bearer runner-token" {
			t.Error("unexpected poll or runner credentials")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch polls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer parent.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, binary, "agent-provisioner", "--host", "127.0.0.1", "--port", "0", "--settings-file", filepath.Join(dir, "settings.json"))
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PROVISIONER_PROXY_URL=" + parent.URL, "PROVISIONER_TOKEN=fixture", "AGENTAPI_SESSION_ID=runner", "AGENTAPI_SESSION_RUNNER_POOL=fixture", "AGENTAPI_SESSION_RUNNER_ID=runner", "AGENTAPI_SESSION_RUNNER_TOKEN=runner-token"}
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || !bytes.Contains(output, []byte("runner registration rejected (HTTP 401)")) || polls.Load() != 3 {
		t.Fatalf("expected exit on 401 after 503 and 204, polls=%d exit=%v context=%v", polls.Load(), err, ctx.Err())
	}
}
