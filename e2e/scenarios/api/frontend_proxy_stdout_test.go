//go:build e2e

package api_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestFrontendProxyStdout(t *testing.T) {
	if os.Getenv("E2E_PARAM_LOCAL_NGINX") != "true" {
		t.Skip("set E2E_PARAM_LOCAL_NGINX=true to run with local Helm and nginx")
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stdout-error" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	rendered, err := exec.CommandContext(t.Context(), "helm", "template", "stdout-e2e",
		"../../../frontend/helm/agentapi-ui", "--show-only", "templates/frontend-proxy.yaml").Output()
	if err != nil {
		t.Fatalf("render frontend-proxy ConfigMap: %v", err)
	}
	var configMap struct {
		Data map[string]string
	}
	if err := yaml.Unmarshal(rendered, &configMap); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	socket := filepath.Join(dir, "proxy.sock")
	config := strings.NewReplacer(
		"/tmp/", dir+"/",
		"${FRONTEND_PROXY_PORT}", "unix:"+socket,
		"${FRONTEND_PROXY_RESOLVERS}", "127.0.0.1",
		"${FRONTEND_PROXY_BACKEND}", upstream.URL,
		"${FRONTEND_PROXY_BACKEND_HOST}", "localhost",
		"${FRONTEND_PROXY_NEXT_PORT}", strings.TrimPrefix(upstream.URL, "http://127.0.0.1:"),
	).Replace(configMap.Data["nginx.conf.template"])
	configPath := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	logFile, err := os.Create(filepath.Join(dir, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	nginx := exec.CommandContext(t.Context(), "nginx", "-e", "stderr", "-g", "daemon off;", "-c", configPath)
	nginx.Stdout = logFile
	nginx.Stderr = os.Stderr
	if err := nginx.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = nginx.Process.Kill()
			_ = nginx.Wait()
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connect to frontend-proxy: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for _, request := range []struct {
		path   string
		status int
	}{
		{"/stdout-access?token=query-marker", http.StatusNoContent},
		{"/stdout-error", http.StatusBadGateway},
	} {
		response, err := client.Get("http://frontend-proxy" + request.path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != request.status {
			t.Fatalf("GET %s: status %d, want %d (read error: %v)", request.path, response.StatusCode, request.status, err)
		}
	}

	if err := nginx.Process.Signal(syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	err = nginx.Wait()
	waited = true
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(logFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	logs := string(contents)
	if !strings.Contains(logs, `"GET /stdout-access HTTP/1.1" 204 `) ||
		!strings.Contains(logs, "upstream prematurely closed connection") ||
		strings.Contains(logs, "query-marker") {
		t.Fatalf("unexpected frontend-proxy stdout:\n%s", logs)
	}
}
