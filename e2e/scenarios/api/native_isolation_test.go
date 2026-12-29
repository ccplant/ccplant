//go:build e2e && (linux || darwin)

package api_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

func randBytes(t *testing.T) []byte {
	t.Helper()
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		t.Fatal(err)
	}
	return value
}

func awaitNative(t *testing.T, ctx context.Context, description string, condition func() bool) {
	t.Helper()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", description, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func isolationCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Report only fixed diagnostic categories. Never retain or print raw logs,
// command lines, environment values or response bodies.
type isolationDiagnostic struct {
	once   sync.Once
	reason string
}

func (d *isolationDiagnostic) Write(b []byte) (int, error) {
	for _, reason := range []string{"invalid Darwin stage", "invalid Darwin environment", "invalid lease directory", "invalid root helper", "unsafe tool", "reserved UID", "quarantined", "stage readiness", "stage exited", "sandbox", "permission denied", "operation not permitted", "address already in use", "no such file or directory", "connection refused", "native launch", "failed to start agent"} {
		if bytes.Contains(b, []byte(reason)) {
			d.once.Do(func() { d.reason = reason })
			break
		}
	}
	return len(b), nil
}

func startIsolationProcess(t *testing.T, ctx context.Context, cmd *exec.Cmd, stage string, ready func() bool) {
	t.Helper()
	diagnostic := &isolationDiagnostic{}
	cmd.Stdout, cmd.Stderr = diagnostic, diagnostic
	cmd.WaitDelay = time.Second
	isolationCheck(t, cmd.Start())
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
		if t.Failed() && diagnostic.reason != "" {
			t.Logf("%s: %s", stage, diagnostic.reason)
		}
	})
	awaitNative(t, ctx, stage, func() bool {
		select {
		case <-done:
			t.Fatalf("%s: process exited early (%s)", stage, cmd.ProcessState)
		default:
		}
		return ready()
	})
}

type isolationAPI struct {
	base, token string
	client      http.Client
}

func (a isolationAPI) call(ctx context.Context, method, path string, body []byte, want int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(a.token))
	fmt.Fprintf(mac, "%s\n%s\n%s\n", method, path, ts)
	mac.Write(body)
	req.Header.Set("X-Timestamp", ts)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		return nil, fmt.Errorf("%s %s: %s, want %d", method, path, resp.Status, want)
	}
	return io.ReadAll(resp.Body)
}

func isolationUID(t *testing.T, key string) int {
	n, err := strconv.Atoi(os.Getenv(key))
	isolationCheck(t, err)
	if n < 10000 || n > 1000000000 {
		t.Fatalf("invalid reserved UID for %s", key)
	}
	return n
}

func startIsolationManager(t *testing.T, ctx context.Context, root, home, helper, binary, tools string, manager, first int, afterManagerStop func(), extra ...string) (isolationAPI, string) {
	return startIsolationManagerWithParent(t, ctx, root, home, helper, binary, tools, manager, first, afterManagerStop, "", "", extra...)
}

func startIsolationManagerWithParent(t *testing.T, ctx context.Context, root, home, helper, binary, tools string, manager, first int, afterManagerStop func(), upstream, managerID string, extra ...string) (isolationAPI, string) {
	socket := root + "/helper.sock"
	h := exec.Command(helper, "--directory", root, "--binary", binary, "--tools", tools, "--manager-uid", strconv.Itoa(manager), "--first-uid", strconv.Itoa(first), "--slots", "2")
	h.Args = append(h.Args, extra...)
	h.Dir = root
	h.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + root}
	startIsolationProcess(t, ctx, h, "helper socket", func() bool {
		fi, err := os.Stat(socket)
		return err == nil && int(fi.Sys().(*syscall.Stat_t).Uid) == manager
	})
	if afterManagerStop != nil {
		t.Cleanup(afterManagerStop)
	}
	listen := func() net.Listener {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		isolationCheck(t, err)
		return l
	}
	canary := listen()
	t.Cleanup(func() { canary.Close() })
	l := listen()
	addr := l.Addr().String()
	isolationCheck(t, l.Close())
	api := isolationAPI{base: "http://" + addr, token: hex.EncodeToString(randBytes(t)), client: http.Client{Timeout: 25 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if upstream == "" {
		upstream = api.base
	}
	config, err := json.Marshal(map[string]any{
		"listen": addr, "upstream_url": upstream, "manager_id": managerID, "connection_token": api.token,
		"state_dir": home + "/state", "binary_path": binary, "isolation_helper": socket,
		"labels": map[string]string{"native_isolation": runtime.GOOS + "-v1"},
	})
	isolationCheck(t, err)
	cfg := home + "/config.json"
	isolationCheck(t, os.WriteFile(cfg, config, 0600))
	isolationCheck(t, os.Chown(cfg, manager, manager))
	cmd := exec.Command(binary, "native-session-manager", "--config", cfg, "--isolation-helper", socket)
	cmd.Dir = home
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + home, "GIT_ALLOW_PROTOCOL=file", "NATIVE_MANAGER_CANARY=" + hex.EncodeToString(randBytes(t))}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(manager), Gid: uint32(manager)}}
	startIsolationProcess(t, ctx, cmd, "isolated manager", func() bool { _, err := api.call(ctx, "GET", "/healthz", nil, 200); return err == nil })
	return api, canary.Addr().String()
}

const sessions = "/api/v1/sessions"

func (api isolationAPI) create(t *testing.T, ctx context.Context, owner, wrapper string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"session": map[string]string{"user_id": owner, "agent_type": "pi"},
		"startup": map[string]string{"command_wrapper_template": wrapper},
	})
	isolationCheck(t, err)

	data, err := api.call(ctx, "POST", sessions, payload, 201)
	isolationCheck(t, err)
	var response struct {
		ID string `json:"session_id"`
	}
	isolationCheck(t, json.Unmarshal(data, &response))
	id := response.ID
	if id == "" {
		t.Fatal("missing session id")
	}
	return id
}
