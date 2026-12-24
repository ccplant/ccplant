//go:build e2e

package api_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestFrontendWebhookIPAccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "unable to read request body", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "%s %s %s", r.Method, r.URL.RequestURI(), body)
	}))
	defer upstream.Close()

	const github = "/hooks/github/test-id?source=github"
	const custom = "/hooks/custom/test-id"
	const sender = "192.0.2.10"
	const public = "ipAccess.enabled=true,ipAccess.webhook.enabled=true"
	restricted := public + ",ipAccess.webhook.allowedCIDRs[0]=" + sender + "/32,ipAccess.trustedProxyCIDRs[0]=127.0.0.1/32"

	type requestCheck struct {
		method, path, source, forwarded string
		status                          int
	}
	for _, policy := range []struct {
		name, values string
		checks       []requestCheck
	}{
		{"public", public, []requestCheck{
			{http.MethodPost, github, "127.0.0.1", "", 200},
			{http.MethodPost, custom, "127.0.0.2", "", 200},
			{http.MethodGet, custom, "127.0.0.1", "", 405},
			{http.MethodGet, "/api/config", "127.0.0.1", "", 403},
			{http.MethodPost, "/api/v1/internal/test", "127.0.0.1", "", 403},
			{http.MethodPost, "/hooks/custom/test-id/extra", "127.0.0.1", "", 403},
			{http.MethodPost, "/api/proxy/webhooks/test-id/trigger", "127.0.0.1", "", 403},
		}},
		{"independent", "ipAccess.allowedCIDRs[0]=127.0.0.1/32,ipAccess.webhook.enabled=true,ipAccess.webhook.allowedCIDRs[0]=127.0.0.2/32", []requestCheck{
			{http.MethodGet, "/api/config", "127.0.0.1", "", 200},
			{http.MethodPost, custom, "127.0.0.1", "", 403},
			{http.MethodPost, custom, "127.0.0.2", "", 200},
		}},
		{"restricted", restricted, []requestCheck{
			{http.MethodPost, github, "127.0.0.1", sender, 200},
			{http.MethodPost, "/api/proxy" + github, "127.0.0.1", sender, 200},
			{http.MethodPost, custom, "127.0.0.1", "192.0.2.11", 403},
			{http.MethodPost, custom, "127.0.0.1", "", 403},
			{http.MethodPost, "/api/v1" + custom, "127.0.0.1", "", 403},
			{http.MethodPost, "/api/proxy" + github, "127.0.0.1", "", 403},
			{http.MethodPost, custom, "127.0.0.2", sender, 403},
			{http.MethodGet, "/api/config", "127.0.0.1", sender, 403},
		}},
	} {
		t.Run(policy.name, func(t *testing.T) {
			target := startFrontendWebhookProxy(t, upstream.URL, policy.values)
			for _, check := range policy.checks {
				dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(check.source)}}
				transport := &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true}
				client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
				req, err := http.NewRequest(check.method, target+check.path, strings.NewReader("payload"))
				if err != nil {
					t.Fatal(err)
				}
				if check.forwarded != "" {
					req.Header.Set("X-Forwarded-For", check.forwarded)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != check.status {
					t.Errorf("%s %s from %s (forwarded %q) returned %d, want %d", check.method, check.path, check.source, check.forwarded, resp.StatusCode, check.status)
				}
				if check.status == http.StatusOK && string(body) != check.method+" "+strings.TrimPrefix(strings.TrimPrefix(check.path, "/api/v1"), "/api/proxy")+" payload" {
					t.Errorf("upstream did not receive the original request: %q", body)
				}
			}
		})
	}
}

func startFrontendWebhookProxy(t *testing.T, upstream, values string) string {
	t.Helper()
	render := exec.Command("helm", "template", "webhook-qa", "../../../frontend/helm/agentapi-ui",
		"--show-only", "templates/frontend-proxy.yaml", "--set", values)
	output, err := render.CombinedOutput()
	if err != nil {
		t.Fatalf("render frontend chart: %v\n%s", err, output)
	}
	var configMap struct {
		Data map[string]string
	}
	if err := yaml.Unmarshal(output, &configMap); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	dir := t.TempDir()
	config := strings.NewReplacer(
		"/tmp/nginx", dir+"/nginx",
		"${FRONTEND_PROXY_PORT}", address,
		"${FRONTEND_PROXY_RESOLVERS}", "127.0.0.1",
		"${FRONTEND_PROXY_BACKEND}", upstream,
		"${FRONTEND_PROXY_BACKEND_HOST}", strings.TrimPrefix(upstream, "http://"),
		"${FRONTEND_PROXY_NEXT_PORT}", upstream[strings.LastIndex(upstream, ":")+1:],
	).Replace(configMap.Data["nginx.conf.template"])
	file := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("nginx", "-p", dir, "-c", file, "-g", "daemon off;")
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Signal(os.Interrupt)
		_ = command.Wait()
	})
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		conn, err := net.DialTimeout("tcp4", address, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return "http://" + address
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("nginx did not start on %s", address)
	return ""
}
