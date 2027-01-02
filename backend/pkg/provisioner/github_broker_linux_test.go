package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestIsolatedGitHubBrokerUnixSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provisioner.sock")
	server := NewWithSocket(path, "")
	fence, err := os.CreateTemp(t.TempDir(), "launch")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Close() }()
	server.SetNativeLaunchFence(fence)
	env := map[string]string{"GITHUB_TOKEN": "test-token"}
	configured := server.configureCLIBrokerForSession(&sessionsettings.SessionSettings{Env: env})
	server.configureAgentGitHubBrokerEnv(env, configured, "/session")
	socket := env["AGENTAPI_GITHUB_BROKER_SOCKET"]
	if socket != path || env["GITHUB_TOKEN"] != "" {
		t.Fatal("expected socket-only credentials")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("socket unavailable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/github-credentials", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := unixSocketHTTPClient(socket).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct{ Token string }
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil || body.Token != "test-token" {
		t.Fatal("credential lookup failed")
	}
}
