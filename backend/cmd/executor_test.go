package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
)

func TestExecutorServerStreamsOutputAndExit(t *testing.T) {
	dir := t.TempDir()
	configureExecutorAuditFixture(t, dir)
	socket := filepath.Join(dir, "executor.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = runExecutorServer(ctx, socket, "/bin/bash", dir) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("executor socket was not created")
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	managedPath := filepath.Join(dir, "profile", "managed.txt")
	request := executorproxy.Request{
		Args: []string{"bash", "-c", `cat "$0"; printf err >&2; exit 7`, managedPath},
		Cwd:  dir,
		Env:  os.Environ(),
		Files: []executorproxy.ManagedFile{{
			Path: managedPath,
			Data: []byte("out"),
			Mode: 0o600,
		}},
	}
	if err := executorproxy.WriteJSON(conn, request); err != nil {
		t.Fatal(err)
	}
	if err := executorproxy.WriteFrame(conn, executorproxy.FrameStdinEOF, nil); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr string
	for {
		kind, data, err := executorproxy.ReadFrame(conn)
		if err != nil {
			t.Fatal(err)
		}
		switch kind {
		case executorproxy.FrameStdout:
			stdout += string(data)
		case executorproxy.FrameStderr:
			stderr += string(data)
		case executorproxy.FrameExit:
			var exit executorproxy.Exit
			if err := json.Unmarshal(data, &exit); err != nil {
				t.Fatal(err)
			}
			if stdout != "out" || stderr != "err" || exit.Code != 7 {
				t.Fatalf("stdout=%q stderr=%q exit=%#v", stdout, stderr, exit)
			}
			return
		}
	}
}

func TestExecutorServerCancellationKillsChildProcessGroup(t *testing.T) {
	dir := t.TempDir()
	configureExecutorAuditFixture(t, dir)
	socket := filepath.Join(dir, "executor.sock")
	pidFile := filepath.Join(dir, "pids")
	ctx, cancel := context.WithCancel(context.Background())
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_ = runExecutorServer(ctx, socket, "/bin/bash", dir)
	}()
	waitForExecutorSocket(t, socket)

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	request := executorproxy.Request{
		Args: []string{"bash", "-c", `trap '' TERM; sh -c 'trap "" TERM; while :; do sleep 1; done' & echo "$$ $!" > "$0"; wait`, pidFile},
		Cwd:  dir,
		Env:  os.Environ(),
	}
	if err := executorproxy.WriteJSON(conn, request); err != nil {
		t.Fatal(err)
	}
	pids := waitForExecutorPIDs(t, pidFile)

	cancel()
	select {
	case <-serverDone:
	case <-time.After(3 * time.Second):
		t.Fatal("executor server did not stop after cancellation")
	}
	for _, pid := range pids {
		waitForProcessExit(t, pid)
	}
}

func TestExecutorServerTerminationSignalKillsChildProcessGroup(t *testing.T) {
	dir := t.TempDir()
	configureExecutorAuditFixture(t, dir)
	socket := filepath.Join(dir, "executor.sock")
	pidFile := filepath.Join(dir, "pids")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = runExecutorServer(ctx, socket, "/bin/bash", dir) }()
	waitForExecutorSocket(t, socket)

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	request := executorproxy.Request{
		Args: []string{"bash", "-c", `trap '' TERM; sh -c 'trap "" TERM; while :; do sleep 1; done' & echo "$$ $!" > "$0"; wait`, pidFile},
		Cwd:  dir,
		Env:  os.Environ(),
	}
	if err := executorproxy.WriteJSON(conn, request); err != nil {
		t.Fatal(err)
	}
	pids := waitForExecutorPIDs(t, pidFile)
	if err := executorproxy.WriteFrame(conn, executorproxy.FrameSignal, []byte(strconv.Itoa(int(syscall.SIGTERM)))); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		kind, _, err := executorproxy.ReadFrame(conn)
		if err != nil {
			t.Fatalf("executor did not finish after SIGTERM: %v", err)
		}
		if kind == executorproxy.FrameExit {
			break
		}
	}
	for _, pid := range pids {
		waitForProcessExit(t, pid)
	}
}

func TestExecutorSessionCancelKillsAllBashProcessGroups(t *testing.T) {
	dir := t.TempDir()
	configureExecutorAuditFixture(t, dir)
	socket := filepath.Join(dir, "executor.sock")
	pidFile := filepath.Join(dir, "pids")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = runExecutorServer(ctx, socket, "/bin/bash", dir) }()
	waitForExecutorSocket(t, socket)

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	request := executorproxy.Request{
		Args: []string{"bash", "-c", `trap '' TERM; sh -c 'trap "" TERM; while :; do sleep 1; done' & echo "$$ $!" > "$0"; wait`, pidFile},
		Cwd:  dir,
		Env:  os.Environ(),
	}
	if err := executorproxy.WriteJSON(conn, request); err != nil {
		t.Fatal(err)
	}
	pids := waitForExecutorPIDs(t, pidFile)

	cancelCtx, cancelRequest := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelRequest()
	if err := executorproxy.CancelAll(cancelCtx, socket); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		kind, _, err := executorproxy.ReadFrame(conn)
		if err != nil {
			t.Fatalf("executor bash command did not finish after session cancel: %v", err)
		}
		if kind == executorproxy.FrameExit {
			break
		}
	}
	for _, pid := range pids {
		waitForProcessExit(t, pid)
	}
}

func waitForExecutorSocket(t *testing.T, socket string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("executor socket was not created")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForExecutorPIDs(t *testing.T, path string) []int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			fields := strings.Fields(string(data))
			if len(fields) == 2 {
				pids := make([]int, 0, len(fields))
				for _, field := range fields {
					pid, parseErr := strconv.Atoi(field)
					if parseErr != nil {
						t.Fatalf("parse pid %q: %v", field, parseErr)
					}
					pids = append(pids, pid)
				}
				return pids
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("executor did not write process IDs: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForProcessExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil {
			t.Fatalf("check process %d: %v", pid, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d survived executor cancellation", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExecutorClientBasename(t *testing.T) {
	args, ok := ExecutorClientArgsForBasename([]string{"/bin/bash", "-lc", "true"})
	if !ok || len(args) != 2 || args[0] != "-lc" {
		t.Fatalf("args=%q ok=%v", args, ok)
	}
	if _, ok := ExecutorClientArgsForBasename([]string{"ccplant", "server"}); ok {
		t.Fatal("ccplant must not dispatch as a shell")
	}
}

func TestFilterExecutorEnvironmentRemovesCredentials(t *testing.T) {
	input := []string{
		"PATH=/usr/bin",
		"AWS_REGION=ap-northeast-1",
		"AWS_ACCESS_KEY_ID=access",
		"AWS_SECRET_ACCESS_KEY=secret",
		"AWS_SESSION_TOKEN=session",
		"ANTHROPIC_API_KEY=anthropic",
		"MCP_GITHUB_TOKEN=github",
		"AGENTAPI_GITHUB_BROKER_URL=https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN=lease-token",
		"AGENTAPI_PROXY_ENDPOINT=http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock",
		"DATABASE_PASSWORD=password",
		"GIT_AUTHOR_NAME=Agent",
		"NORMAL_BUILD_FLAG=value",
	}
	want := []string{
		"PATH=/usr/bin",
		"AWS_REGION=ap-northeast-1",
		"AGENTAPI_GITHUB_BROKER_URL=https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN=lease-token",
		"AGENTAPI_PROXY_ENDPOINT=http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock",
		"GIT_AUTHOR_NAME=Agent",
		"NORMAL_BUILD_FLAG=value",
	}
	got := filterExecutorEnvironment(input)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterExecutorEnvironment() = %#v, want %#v", got, want)
	}
}

func TestExecutorManagedFilesAreHydratedAtOriginalPath(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "agent", ".config", "profile")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("profile-value"), 0o640); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal([]string{source})
	if err != nil {
		t.Fatal(err)
	}
	files, err := readExecutorManagedFiles(string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "executor", ".config", "profile")
	files[0].Path = target
	if err := hydrateExecutorManagedFiles(files); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "profile-value" {
		t.Fatalf("content = %q", data)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o, want 640", info.Mode().Perm())
	}
}

func TestExecutorMissingManagedFileIsRemovedAtOriginalPath(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "agent", ".config", "profile")
	encoded, err := json.Marshal([]string{source})
	if err != nil {
		t.Fatal(err)
	}
	files, err := readExecutorManagedFiles(string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || !files[0].Absent {
		t.Fatalf("files = %#v, want one absent file", files)
	}

	target := filepath.Join(dir, "executor", ".config", "profile")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("stale-profile-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	files[0].Path = target
	if err := hydrateExecutorManagedFiles(files); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("stat removed managed file: %v, want not exist", err)
	}
}

func TestExecutorWaitsForAuditBeforeStartingShell(t *testing.T) {
	dir := t.TempDir()
	auditSocket := filepath.Join(dir, "audit.sock")
	listener, err := net.Listen("unix", auditSocket)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "executed")
	event := make(chan executorproxy.AuditEvent, 1)
	audit := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != executorproxy.AuditPath || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body executorproxy.AuditEvent
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		event <- body
		w.WriteHeader(http.StatusServiceUnavailable)
	})}
	t.Cleanup(func() { _ = audit.Close() })
	go func() { _ = audit.Serve(listener) }()
	t.Setenv("CCPLANT_EXECUTOR_AUDIT_SOCKET", auditSocket)

	socket := filepath.Join(dir, "executor.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = runExecutorServer(ctx, socket, "/bin/bash", dir) }()
	waitForExecutorSocket(t, socket)
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	args := []string{"bash", "-c", `touch "$1"`, "audit-test", marker}
	if err := executorproxy.WriteJSON(conn, executorproxy.Request{Args: args, Cwd: dir}); err != nil {
		t.Fatal(err)
	}
	kind, data, err := executorproxy.ReadFrame(conn)
	if err != nil || kind != executorproxy.FrameExit {
		t.Fatalf("read executor exit frame: kind=%d err=%v", kind, err)
	}
	var exit executorproxy.Exit
	if err := json.Unmarshal(data, &exit); err != nil {
		t.Fatal(err)
	}
	if exit.Code != 126 || !strings.Contains(exit.Error, "HTTP 503") {
		t.Fatalf("unexpected executor result: %+v", exit)
	}
	select {
	case recorded := <-event:
		if recorded.Directory != dir || !reflect.DeepEqual(recorded.Args, args) || recorded.ID == "" {
			t.Fatal("unexpected audit event")
		}
	default:
		t.Fatal("executor did not send an audit event")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("shell ran without an audit acknowledgement: %v", err)
	}
}

func TestExecutorCancelFencesPendingAudit(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "executed")
	auditing := make(chan struct{})
	registry := newExecutorProcessRegistry()
	registry.audit = func(ctx context.Context, _ executorproxy.Request) error {
		close(auditing)
		<-ctx.Done()
		return nil
	}
	server, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go handleExecutorConnection(ctx, server, "/bin/bash", dir, registry)
	deadline, _ := ctx.Deadline()
	if err := peer.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	request := executorproxy.Request{
		Args: []string{"bash", "-c", `touch "$1"`, "audit-test", marker},
		Cwd:  dir,
	}
	if err := executorproxy.WriteJSON(peer, request); err != nil {
		t.Fatal(err)
	}
	select {
	case <-auditing:
	case <-ctx.Done():
		t.Fatal("executor did not reach the audit write")
	}
	registry.cancelAll()
	kind, data, err := executorproxy.ReadFrame(peer)
	if err != nil || kind != executorproxy.FrameExit {
		t.Fatalf("read executor exit frame: kind=%d err=%v", kind, err)
	}
	var exit executorproxy.Exit
	if err := json.Unmarshal(data, &exit); err != nil || exit.Code != 126 {
		t.Fatalf("unexpected result after cancellation: %+v, %v", exit, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("cancelled shell ran after the audit call: %v", err)
	}
}

func configureExecutorAuditFixture(t *testing.T, dir string) {
	t.Helper()
	socket := filepath.Join(dir, "audit.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event executorproxy.AuditEvent
		if r.URL.Path != executorproxy.AuditPath || r.Method != http.MethodPost ||
			json.NewDecoder(r.Body).Decode(&event) != nil || event.ID == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	t.Setenv("CCPLANT_EXECUTOR_AUDIT_SOCKET", socket)
}

func TestExecutorRejectsMissingAuditSocket(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CCPLANT_EXECUTOR_AUDIT_SOCKET", "")
	socket := filepath.Join(dir, "executor.sock")
	go func() { _ = runExecutorServer(t.Context(), socket, "/bin/bash", dir) }()
	waitForExecutorSocket(t, socket)
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	marker := filepath.Join(dir, "executed")
	if err := executorproxy.WriteJSON(conn, executorproxy.Request{
		Args: []string{"bash", "-c", `touch "$1"`, "audit-test", marker},
		Cwd:  dir,
		Env:  []string{"CCPLANT_EXECUTOR_AUDIT_DISABLED=1"},
	}); err != nil {
		t.Fatal(err)
	}
	kind, data, err := executorproxy.ReadFrame(conn)
	var result executorproxy.Exit
	if err != nil || kind != executorproxy.FrameExit || json.Unmarshal(data, &result) != nil ||
		result.Code != 126 || !strings.Contains(result.Error, "audit socket is not configured") {
		t.Fatalf("expected audit rejection, got %+v, %v", result, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("shell ran without a configured audit socket: %v", err)
	}
}

func TestExecutorClientRejectsUnavailableExecutor(t *testing.T) {
	t.Setenv("CCPLANT_EXECUTOR_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	t.Setenv("CCPLANT_EXECUTOR_REQUIRED", "")
	t.Setenv("CCPLANT_EXECUTOR_REAL_SHELL", filepath.Join(t.TempDir(), "unexpected-shell"))
	if err := runExecutorClient([]string{"-c", "exit 0"}); err == nil ||
		!strings.Contains(err.Error(), "executor socket unavailable") {
		t.Fatalf("expected unavailable executor error, got %v", err)
	}
}
