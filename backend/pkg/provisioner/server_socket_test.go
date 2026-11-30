package provisioner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestServerListensOnUnixSocketWithoutTCP(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "provisioner.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewWithSocket(socketPath, "").Start(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if info, err := os.Stat(socketPath); err == nil && info.Mode()&os.ModeSocket != 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("provisioner Unix socket was not created")
		}
		time.Sleep(10 * time.Millisecond)
	}

	resp, err := unixSocketHTTPClient(socketPath).Get("http://unix/livez")
	if err != nil {
		cancel()
		t.Fatalf("GET /livez through Unix socket: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		cancel()
		t.Fatalf("GET /livez status = %d, want 200", resp.StatusCode)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("server shutdown: %v", err)
	}
	if _, err := os.Stat(socketPath); !os.IsNotExist(err) {
		t.Fatalf("socket remains after shutdown: %v", err)
	}
}

func TestSocketServerRestrictedLifecycleListener(t *testing.T) {
	t.Setenv("PROVISIONER_TOKEN", "manager-secret")
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()

	socketPath := filepath.Join(t.TempDir(), "provisioner.sock")
	server := NewWithSocket(socketPath, "")
	server.ConfigureLifecycleListener("127.0.0.1", port)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()

	baseURL := "http://" + net.JoinHostPort("127.0.0.1", fmt.Sprint(port))
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, requestErr := http.Get(baseURL + "/status") //nolint:gosec,noctx
		if requestErr == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /status status = %d", resp.StatusCode)
			}
			if bytes.Contains(body, []byte("manager-secret")) {
				t.Fatal("GET /status exposed the lifecycle credential")
			}
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("lifecycle listener was not ready: %v", requestErr)
		}
		time.Sleep(10 * time.Millisecond)
	}

	resp, err := http.Post(baseURL+"/pause", "application/json", nil) //nolint:gosec,noctx
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated pause status = %d", resp.StatusCode)
	}
	resp, err = http.Post(baseURL+"/sandbox-policy", "application/json", strings.NewReader(`{}`)) //nolint:gosec,noctx
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated sandbox policy status = %d", resp.StatusCode)
	}
	resp, err = http.Get(baseURL + "/sandbox-policy") //nolint:gosec,noctx
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
		t.Fatalf("GET /sandbox-policy status = %d Allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	resp, err = http.Get(baseURL + "/livez") //nolint:gosec,noctx
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("non-lifecycle endpoint status = %d, want 404", resp.StatusCode)
	}
	for _, path := range []string{"/debug/pprof", "/settings-secrets", "/one-time-secrets/example", "/herdr/rpc"} {
		resp, err = http.Get(baseURL + path) //nolint:gosec,noctx
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("non-allowlisted %s status = %d, want 404", path, resp.StatusCode)
		}
	}
	resp, err = http.Post(baseURL+"/status", "application/json", nil) //nolint:gosec,noctx
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodGet {
		t.Fatalf("POST /status status = %d Allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	oversized, _ := http.NewRequest(http.MethodPost, baseURL+"/restart", strings.NewReader(strings.Repeat("x", lifecycleMaxBodyBytes+1)))
	resp, err = http.DefaultClient.Do(oversized)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized restart status = %d", resp.StatusCode)
	}
	headerRequest, _ := http.NewRequest(http.MethodGet, baseURL+"/status", nil)
	headerRequest.Header.Set("X-Oversized", strings.Repeat("x", lifecycleMaxHeaderBytes*2))
	resp, err = http.DefaultClient.Do(headerRequest)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("oversized header status = %d", resp.StatusCode)
	}

	server.mu.Lock()
	server.restartID = "restart-owner"
	server.status = StatusProvisioning
	server.mu.Unlock()
	callRestart := func(client *http.Client, url string) error {
		req, requestErr := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"restart_id":"restart-owner"}`))
		if requestErr != nil {
			return requestErr
		}
		req.Header.Set("Authorization", "Bearer manager-secret")
		response, requestErr := client.Do(req)
		if requestErr != nil {
			return requestErr
		}
		defer response.Body.Close() //nolint:errcheck
		if response.StatusCode != http.StatusAccepted {
			return fmt.Errorf("restart status = %d", response.StatusCode)
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, call := range []struct {
		client *http.Client
		url    string
	}{{http.DefaultClient, baseURL + "/restart"}, {unixSocketHTTPClient(socketPath), "http://unix/restart"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- callRestart(call.client, call.url)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			cancel()
			t.Fatal(err)
		}
	}
	server.mu.RLock()
	if server.restartID != "restart-owner" || server.status != StatusProvisioning {
		t.Fatalf("concurrent transports changed owner/status: %q/%q", server.restartID, server.status)
	}
	server.mu.RUnlock()

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("server shutdown: %v", err)
	}
	connection, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), 100*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		t.Fatal("lifecycle port remained open after shutdown")
	}
}
