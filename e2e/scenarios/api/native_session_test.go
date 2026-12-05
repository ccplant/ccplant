//go:build e2e && linux

package api_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestNativeSessionStateMachine(t *testing.T) {
	binary := os.Getenv("E2E_NATIVE_CCPLANT_BINARY")
	version := os.Getenv("E2E_NATIVE_EXPECTED_VERSION")
	if binary == "" || version == "" || os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Fatal("set E2E_NATIVE_CCPLANT_BINARY, E2E_NATIVE_EXPECTED_VERSION and E2E_PARAM_LIVE_SESSION=true")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var health struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := client(t).Do(ctx, "GET", "/health", nil, &health, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	if health.Status != "ok" || health.Version != version {
		t.Fatalf("preview health = %+v, want version %s", health, version)
	}
	out, err := exec.CommandContext(ctx, binary, "--version").CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), " "+version) {
		t.Fatalf("native binary version = %q, err = %v, want %s", out, err, version)
	}

	// Adopt the fixture and provisioner when deliberately crashing the daemon.
	// This also permits test execution in containers without a reaping PID 1.
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0) })

	root, err := os.MkdirTemp("/tmp", "sm08-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove isolated native state: %v", err)
		}
	})
	stateDir := filepath.Join(root, "state")
	token := hex.EncodeToString(randBytes(t))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	base := "http://" + address
	config := filepath.Join(root, "manager.json")
	cfg, err := json.Marshal(map[string]string{
		"listen": address, "upstream_url": base, "connection_token": token, "state_dir": stateDir, "binary_path": binary,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(root, "agent-fixture")
	// The real provisioner invokes this HTTP-only agent through its normal
	// command wrapper, so no model provider or credentials are needed.
	if err := os.WriteFile(fixture, []byte("#!/bin/sh\nexport E2E_NATIVE_AGENT_FIXTURE=1\nexec "+shellQuote(testExe)+" -test.run '^$'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	httpClient := &http.Client{Timeout: 20 * time.Second}
	call := func(method, path string, body []byte) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(token))
		_, _ = fmt.Fprintf(mac, "%s\n%s\n%s\n", method, path, ts)
		_, _ = mac.Write(body)
		req.Header.Set("X-Timestamp", ts)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, data, err
	}
	requireStatus := func(method, path string, body []byte, want int) []byte {
		t.Helper()
		status, data, err := call(method, path, body)
		if err != nil || status != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s err=%v", method, path, status, want, data, err)
		}
		return data
	}

	logFile, err := os.Create(filepath.Join(root, "manager.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	var daemon *exec.Cmd
	var pgid int
	var sessionRoot string
	stopDaemon := func() {
		if daemon != nil {
			_ = daemon.Process.Kill()
			_ = daemon.Wait()
			daemon = nil
		}
	}
	t.Cleanup(func() {
		stopDaemon()
		if pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			deadline := time.Now().Add(10 * time.Second)
			for syscall.Kill(-pgid, 0) == nil && time.Now().Before(deadline) {
				reapNativeFixtureGroup(pgid)
				time.Sleep(25 * time.Millisecond)
			}
			if syscall.Kill(-pgid, 0) == nil {
				t.Errorf("native process group %d remains", pgid)
			}
		}
		if t.Failed() {
			logs, _ := os.ReadFile(logFile.Name())
			provisioner, _ := os.ReadFile(filepath.Join(sessionRoot, "runtime", "provisioner.log"))
			t.Logf("manager log:\n%s\nprovisioner log:\n%s", logs, provisioner)
		}
	})
	startDaemon := func() {
		t.Helper()
		daemon = exec.CommandContext(ctx, binary, "native-session-manager", "--config", config)
		daemon.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "TMPDIR=" + root, "GIT_ALLOW_PROTOCOL=file"}
		daemon.Stdout, daemon.Stderr = logFile, logFile
		if err := daemon.Start(); err != nil {
			t.Fatal(err)
		}
		awaitNative(t, ctx, "manager health", func() bool {
			status, _, _ := call("GET", "/healthz", nil)
			return status == http.StatusOK
		})
	}
	startDaemon()

	const sessions = "/api/v1/sessions"
	payload, err := json.Marshal(map[string]any{
		"session": map[string]string{"user_id": "e2e-native", "agent_type": "pi"},
		"startup": map[string]string{"command_wrapper_template": "exec " + shellQuote(fixture) + " {{ .Command }}"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(requireStatus("POST", sessions, payload, 201), &created); err != nil || created.ID == "" {
		t.Fatalf("create response = %+v, error = %v", created, err)
	}
	sessionRoot = filepath.Join(stateDir, "sessions", created.ID)
	stateFile := filepath.Join(sessionRoot, "runtime", "state.json")
	control := sessions + "/" + created.ID
	route := "/" + created.ID + "/status"

	readState := func() (state struct {
		PID    int
		Status string
	}) {
		data, _ := os.ReadFile(stateFile)
		_ = json.Unmarshal(data, &state)
		return
	}
	pgid = readState().PID
	if pgid <= 0 {
		t.Fatal("create response preceded saved PID")
	}
	awaitNative(t, ctx, "process, state and route running", func() bool {
		status, data, _ := call("GET", route, nil)
		return status == 200 && string(data) == "native-agent-fixture" && readState().Status == "running"
	})
	var sessionLogs struct {
		Lines  []string `json:"lines"`
		Source string   `json:"source"`
	}
	logsPath := "/internal/esm-management/logs?session_id=" + created.ID + "&tail=200"
	if err := json.Unmarshal(requireStatus("GET", logsPath, nil, 200), &sessionLogs); err != nil {
		t.Fatal(err)
	}
	wantLogSource := filepath.Join(sessionRoot, "runtime", "provisioner.log")
	if sessionLogs.Source != wantLogSource || len(sessionLogs.Lines) == 0 {
		t.Fatalf("native session logs = source %q lines %d, want source %q and non-empty lines", sessionLogs.Source, len(sessionLogs.Lines), wantLogSource)
	}

	// The fixture holds SIGTERM so we can observe the terminating boundary,
	// crash the daemon before cleanup, then watch restart finish deletion.
	deleteResult := make(chan error, 1)
	go func() {
		_, _, err := call("DELETE", control, nil)
		deleteResult <- err
	}()
	awaitNative(t, ctx, "durable termination and closed proxy", func() bool {
		status, _, _ := call("GET", route, nil)
		return readState().Status == "terminating" && status == 503
	})
	if err := syscall.Kill(-pgid, 0); err != nil {
		t.Fatalf("expected process group alive at restart boundary: %v", err)
	}
	stopDaemon()
	select {
	case <-deleteResult:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	done := make(chan struct{})
	reaperDone := make(chan struct{})
	releaseErr := make(chan error, 1)
	release := time.AfterFunc(750*time.Millisecond, func() {
		releaseErr <- os.WriteFile(filepath.Join(sessionRoot, "runtime", "release-fixture"), nil, 0o600)
	})
	defer release.Stop()
	go func() {
		defer close(reaperDone)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			reapNativeFixtureGroup(pgid)
			select {
			case <-done:
				return
			case <-tick.C:
			}
		}
	}()
	defer func() { close(done); <-reaperDone }()
	startDaemon()
	select {
	case err := <-releaseErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	requireStatus("GET", control, nil, 404)
	requireStatus("GET", route, nil, 404)
	requireStatus("DELETE", control, nil, 204)
	if _, err := os.Stat(sessionRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("saved state remains after restart: %v", err)
	}
	if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("process group remains after restart: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "deleted", created.ID)); err != nil {
		t.Fatalf("durable deletion fence missing: %v", err)
	}
}

func randBytes(t *testing.T) []byte {
	t.Helper()
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		t.Fatal(err)
	}
	return value
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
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

func reapNativeFixtureGroup(pgid int) {
	for {
		pid, err := syscall.Wait4(-pgid, nil, syscall.WNOHANG, nil)
		if err != nil || pid == 0 {
			return
		}
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("E2E_NATIVE_AGENT_FIXTURE") == "1" {
		if err := runNativeSessionAgentFixture(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func runNativeSessionAgentFixture() error {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM)
	defer signal.Stop(sig)
	socket := os.Getenv("AGENTAPI_LOCAL_SOCKET")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "native-agent-fixture")
	})}
	go func() { _ = server.Serve(listener) }()
	<-sig
	deadline := time.Now().Add(8 * time.Second)
	release := filepath.Join(os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT"), "runtime", "release-fixture")
	for time.Now().Before(deadline) {
		if _, err := os.Stat(release); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil
}
