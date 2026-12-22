//go:build e2e

package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

const (
	brokerMissingMessage = "broker credential is required"
	brokerInvalidMessage = "invalid or expired broker credential"
	brokerStorageMessage = "broker credential store unavailable"
)

func TestGitHubBrokerLeasePreview(t *testing.T) {
	base := strings.TrimRight(os.Getenv("E2E_TARGET_API_URL"), "/")
	if base == "" {
		t.Fatal("E2E_TARGET_API_URL must select the preview API")
	}
	callBrokerLease(t, base, "", http.StatusUnauthorized, brokerMissingMessage)
	callBrokerLease(t, base, uuid.NewString(), http.StatusUnauthorized, brokerInvalidMessage)
}

func TestGitHubBrokerLibSQLFaults(t *testing.T) {
	apiBinary, sqlBinary := os.Getenv("E2E_BROKER_SERVER_BINARY"), os.Getenv("E2E_BROKER_LIBSQL_BINARY")
	if !filepath.IsAbs(apiBinary) || !filepath.IsAbs(sqlBinary) {
		t.Fatal("set E2E_BROKER_SERVER_BINARY and E2E_BROKER_LIBSQL_BINARY to absolute executable paths")
	}
	dir := t.TempDir()
	redisBinary, err := exec.LookPath("redis-server")
	if err != nil {
		t.Fatal(err)
	}
	redisAddr := brokerFixtureAddress(t)
	redisHost, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, redisBinary, nil, "--bind", redisHost, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)
	sqlAddr := brokerFixtureAddress(t)
	startBrokerFixture(t, dir, sqlBinary, nil, "--http-listen-addr", sqlAddr, "--db-path", filepath.Join(dir, "libsql"))
	sqlURL, err := url.Parse("http://" + sqlAddr)
	if err != nil {
		t.Fatal(err)
	}
	waitForBrokerFixture(t, sqlURL.String()+"/health")

	reverseProxy := httputil.NewSingleHostReverseProxy(sqlURL)
	type fault struct {
		key      []byte
		failures int32
		unblock  chan struct{}
		reads    atomic.Int32
	}
	var active atomic.Pointer[fault]
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "failed to read fixture request", http.StatusBadRequest)
			return
		}
		if current := active.Load(); current != nil && bytes.Contains(body, current.key) {
			if current.reads.Add(1) <= current.failures {
				if current.unblock != nil {
					<-current.unblock
				}
				http.Error(w, "fixture storage unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		reverseProxy.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)

	apiAddr := brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(apiAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, apiBinary, []string{
		"AGENTAPI_KV_STORE_BACKEND=libsql",
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_KV_STORE_DATABASE_URL=" + proxy.URL,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
	}, "--port", port)
	base := "http://" + apiAddr
	waitForBrokerFixture(t, base+"/health")

	for _, tc := range []struct {
		name     string
		failures int32
		block    bool
		status   int
		message  string
		reads    int32
	}{
		{"healthy-unknown-lease", 0, false, http.StatusUnauthorized, brokerInvalidMessage, 1},
		{"transient-503-then-unknown-lease", 1, false, http.StatusUnauthorized, brokerInvalidMessage, 2},
		{"persistent-503", 2, false, http.StatusServiceUnavailable, brokerStorageMessage, 2},
		{"native-read-blocked", 1, true, http.StatusServiceUnavailable, brokerStorageMessage, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := uuid.NewString()
			sum := sha256.Sum256([]byte(token))
			current := &fault{key: []byte(fmt.Sprintf("github-broker-%x", sum[:16])), failures: tc.failures}
			if tc.block {
				current.unblock = make(chan struct{})
				defer close(current.unblock)
			}
			active.Store(current)
			defer active.Store(nil)
			started := time.Now()
			callBrokerLease(t, base, token, tc.status, tc.message)
			if tc.block && (time.Since(started) < 4*time.Second || time.Since(started) > 7*time.Second) {
				t.Fatalf("blocked native read returned in %s, expected approximately 5s", time.Since(started))
			}
			if count := current.reads.Load(); count != tc.reads {
				t.Fatalf("lease read count = %d, want %d", count, tc.reads)
			}
		})
	}
}

func callBrokerLease(t *testing.T, base, token string, status int, message string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/internal/sessions/"+uuid.NewString()+"/github-credentials", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 9 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct{ Message string }
	if resp.StatusCode != status {
		t.Fatalf("HTTP status = %d, want %d", resp.StatusCode, status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Message != message || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("message = %q, cache-control = %q", body.Message, resp.Header.Get("Cache-Control"))
	}
}

func brokerFixtureAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func startBrokerFixture(t *testing.T, dir, binary string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "LD_LIBRARY_PATH=" + os.Getenv("LD_LIBRARY_PATH"), "HOME=" + dir}, env...)
	output, err := os.CreateTemp(dir, "fixture-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			logs, _ := os.ReadFile(output.Name())
			t.Logf("%s fixture logs:\n%s", filepath.Base(binary), logs)
		}
	})
}

func waitForBrokerFixture(t *testing.T, healthURL string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(healthURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("fixture did not become healthy at %s", healthURL)
}

func waitForBrokerRedis(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("Redis fixture did not start at %s", addr)
}
