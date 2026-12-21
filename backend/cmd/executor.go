package cmd

import (
	"bytes"
	"context"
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
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/pkg/client"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
)

const defaultExecutorSocket = "/run/ccplant-executor/executor.sock"

const executorTerminationGrace = time.Second

var executorManagedFilePaths = []string{
	"/home/agentapi/.gitconfig",
	"/home/agentapi/.local/bin/agentapi-github-credential",
	"/home/agentapi/.local/bin/gh",
}

var ExecutorServerCmd = &cobra.Command{
	Use:   "executor-server",
	Short: "Run commands received over the session executor Unix socket",
	RunE: func(cmd *cobra.Command, _ []string) error {
		socket, _ := cmd.Flags().GetString("socket")
		shell, _ := cmd.Flags().GetString("shell")
		workspaceRoot, _ := cmd.Flags().GetString("workspace-root")
		return runExecutorServer(cmd.Context(), socket, shell, workspaceRoot)
	},
}

var ExecutorClientCmd = &cobra.Command{
	Use:                "executor-client [shell arguments...]",
	Short:              "Run a shell through the session executor Unix socket",
	DisableFlagParsing: true,
	RunE: func(_ *cobra.Command, args []string) error {
		return runExecutorClient(args)
	},
}

func init() {
	ExecutorServerCmd.Flags().String("socket", defaultExecutorSocket, "Unix socket path")
	ExecutorServerCmd.Flags().String("shell", "/bin/bash", "real shell executable")
	ExecutorServerCmd.Flags().String("workspace-root", "/home/agentapi/workdir", "allowed working directory root")
}

func runExecutorServer(ctx context.Context, socket, shell, workspaceRoot string) error {
	if err := os.MkdirAll(filepath.Dir(socket), 0o770); err != nil {
		return err
	}
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	if err := os.Chmod(socket, 0o660); err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	registry := newExecutorProcessRegistry()
	if os.Getenv("CCPLANT_EXECUTOR_AUDIT_DISABLED") == "1" {
		registry.audit = func(context.Context, executorproxy.Request) error { return nil }
	} else if path := os.Getenv("CCPLANT_EXECUTOR_AUDIT_SOCKET"); path != "" {
		httpClient, endpoint := client.UnixSocketHTTPClient("unix://" + path)
		if httpClient == nil {
			return errors.New("invalid executor audit socket")
		}
		defer httpClient.CloseIdleConnections()
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		registry.audit = func(ctx context.Context, request executorproxy.Request) error {
			return sendExecutorAudit(ctx, httpClient, endpoint, request)
		}
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go handleExecutorConnection(ctx, conn, shell, workspaceRoot, registry)
	}
}

type executorProcessRegistry struct {
	mu        sync.Mutex
	processes map[*exec.Cmd]context.CancelFunc
	audit     func(context.Context, executorproxy.Request) error
}

func newExecutorProcessRegistry() *executorProcessRegistry {
	return &executorProcessRegistry{processes: make(map[*exec.Cmd]context.CancelFunc)}
}

func (r *executorProcessRegistry) add(process *exec.Cmd, cancel context.CancelFunc) func() {
	r.mu.Lock()
	r.processes[process] = cancel
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.processes, process)
		r.mu.Unlock()
	}
}

func (r *executorProcessRegistry) cancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, cancel := range r.processes {
		cancel()
	}
}

func handleExecutorConnection(parent context.Context, conn net.Conn, shell, workspaceRoot string, registry *executorProcessRegistry) {
	defer func() { _ = conn.Close() }()
	var request executorproxy.Request
	if err := executorproxy.ReadJSON(conn, &request); err != nil {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: err.Error()})
		return
	}
	if request.Action == executorproxy.ActionCancelAll {
		registry.cancelAll()
		writeExecutorExit(conn, executorproxy.Exit{})
		return
	}
	if request.Action != "" {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: "unknown executor action"})
		return
	}
	if len(request.Args) == 0 {
		request.Args = []string{"bash"}
	}
	if !withinWorkspace(request.Cwd, workspaceRoot) {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: "working directory is outside executor workspace"})
		return
	}
	if registry.audit == nil {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: "executor audit socket is not configured"})
		return
	}
	if err := hydrateExecutorManagedFiles(request.Files); err != nil {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: err.Error()})
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	process := exec.CommandContext(ctx, shell, request.Args[1:]...)
	// Cancellation also fences invocations waiting for the audit write.
	unregister := registry.add(process, cancel)
	defer unregister()
	process.Dir = request.Cwd
	process.Env = request.Env
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var terminationMu sync.Mutex
	terminationRequested := false
	terminationDone := make(chan struct{})
	defer close(terminationDone)
	terminateProcessGroup := func(signal syscall.Signal, force bool) error {
		if process.Process == nil {
			return os.ErrProcessDone
		}
		if force {
			terminationMu.Lock()
			firstRequest := !terminationRequested
			terminationRequested = true
			terminationMu.Unlock()
			if firstRequest {
				go func(pid int) {
					timer := time.NewTimer(executorTerminationGrace)
					defer timer.Stop()
					select {
					case <-timer.C:
						_ = syscall.Kill(-pid, syscall.SIGKILL)
					case <-terminationDone:
					}
				}(process.Process.Pid)
			}
		}
		err := syscall.Kill(-process.Process.Pid, signal)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	// CommandContext's default cancellation only kills the shell process. A child
	// can then keep running (and keep its pipes open), preventing cancellation from
	// completing. Terminate the whole process group and bound the graceful wait.
	process.Cancel = func() error { return terminateProcessGroup(syscall.SIGTERM, true) }
	process.WaitDelay = executorTerminationGrace
	stdin, err := process.StdinPipe()
	if err != nil {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: err.Error()})
		return
	}
	stdout, _ := process.StdoutPipe()
	stderr, _ := process.StderrPipe()
	if err := registry.audit(ctx, request); err != nil {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: err.Error()})
		return
	}
	if err := process.Start(); err != nil {
		writeExecutorExit(conn, executorproxy.Exit{Code: 126, Error: err.Error()})
		return
	}
	var writeMu sync.Mutex
	copyOutput := func(kind byte, reader io.Reader) {
		buffer := make([]byte, 32*1024)
		for {
			n, readErr := reader.Read(buffer)
			if n > 0 {
				writeMu.Lock()
				_ = executorproxy.WriteFrame(conn, kind, buffer[:n])
				writeMu.Unlock()
			}
			if readErr != nil {
				return
			}
		}
	}
	var outputWG sync.WaitGroup
	outputWG.Add(2)
	go func() { defer outputWG.Done(); copyOutput(executorproxy.FrameStdout, stdout) }()
	go func() { defer outputWG.Done(); copyOutput(executorproxy.FrameStderr, stderr) }()
	go func() {
		for {
			kind, data, readErr := executorproxy.ReadFrame(conn)
			if readErr != nil {
				_ = terminateProcessGroup(syscall.SIGTERM, true)
				return
			}
			switch kind {
			case executorproxy.FrameStdin:
				_, _ = stdin.Write(data)
			case executorproxy.FrameStdinEOF:
				_ = stdin.Close()
			case executorproxy.FrameSignal:
				if number, parseErr := strconv.Atoi(string(data)); parseErr == nil {
					signal := syscall.Signal(number)
					force := signal == syscall.SIGINT || signal == syscall.SIGTERM || signal == syscall.SIGHUP
					_ = terminateProcessGroup(signal, force)
				}
			}
		}
	}()
	waitErr := process.Wait()
	outputWG.Wait()
	terminationMu.Lock()
	wasTerminated := terminationRequested
	terminationMu.Unlock()
	if wasTerminated {
		// The group leader may have exited before descendants. Ensure no child from
		// a cancelled command survives after this request has completed.
		_ = syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
	}
	exit := executorproxy.Exit{}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exit.Code = exitErr.ExitCode()
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				exit.Signal = status.Signal().String()
			}
		} else {
			exit.Code, exit.Error = 126, waitErr.Error()
		}
	}
	writeMu.Lock()
	writeExecutorExit(conn, exit)
	writeMu.Unlock()
}

func sendExecutorAudit(parent context.Context, httpClient *http.Client, endpoint string, request executorproxy.Request) error {
	event := executorproxy.AuditEvent{
		ID: uuid.NewString(), StartedAt: time.Now().UTC(), Directory: request.Cwd, Args: request.Args,
	}
	body, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode executor audit event: %w", err)
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+executorproxy.AuditPath, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create executor audit request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send executor audit event: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("executor audit event rejected: HTTP %d", resp.StatusCode)
	}
	return nil
}

func withinWorkspace(path, root string) bool {
	clean, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return false
	}
	return clean == root || strings.HasPrefix(clean, root+string(filepath.Separator))
}

func writeExecutorExit(w io.Writer, exit executorproxy.Exit) {
	data, _ := json.Marshal(exit)
	_ = executorproxy.WriteFrame(w, executorproxy.FrameExit, data)
}

func runExecutorClient(args []string) error {
	socket := getenvDefault("CCPLANT_EXECUTOR_SOCKET", defaultExecutorSocket)
	deadline := time.Now().Add(30 * time.Second)
	var conn net.Conn
	var err error
	for {
		conn, err = net.DialTimeout("unix", socket, time.Second)
		if err == nil || os.Getenv("CCPLANT_EXECUTOR_REQUIRED") != "1" || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("executor socket unavailable: %w", err)
	}
	defer func() { _ = conn.Close() }()
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	files, err := readExecutorManagedFilesFromPaths(executorManagedFilePaths)
	if err != nil {
		return err
	}
	request := executorproxy.Request{
		Args:  append([]string{"bash"}, args...),
		Cwd:   cwd,
		Env:   filterExecutorEnvironment(os.Environ()),
		Files: files,
	}
	if err := executorproxy.WriteJSON(conn, request); err != nil {
		return err
	}
	var writeMu sync.Mutex
	go func() {
		buffer := make([]byte, 32*1024)
		for {
			n, readErr := os.Stdin.Read(buffer)
			writeMu.Lock()
			if n > 0 {
				_ = executorproxy.WriteFrame(conn, executorproxy.FrameStdin, buffer[:n])
			}
			if readErr != nil {
				_ = executorproxy.WriteFrame(conn, executorproxy.FrameStdinEOF, nil)
				writeMu.Unlock()
				return
			}
			writeMu.Unlock()
		}
	}()
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)
	go func() {
		for sig := range sigCh {
			if unixSig, ok := sig.(syscall.Signal); ok {
				writeMu.Lock()
				_ = executorproxy.WriteFrame(conn, executorproxy.FrameSignal, []byte(strconv.Itoa(int(unixSig))))
				writeMu.Unlock()
			}
		}
	}()
	for {
		kind, data, readErr := executorproxy.ReadFrame(conn)
		if readErr != nil {
			return readErr
		}
		switch kind {
		case executorproxy.FrameStdout:
			_, _ = os.Stdout.Write(data)
		case executorproxy.FrameStderr:
			_, _ = os.Stderr.Write(data)
		case executorproxy.FrameExit:
			var exit executorproxy.Exit
			if err := json.Unmarshal(data, &exit); err != nil {
				return err
			}
			if exit.Error != "" {
				return errors.New(exit.Error)
			}
			if exit.Code != 0 {
				return &executorExitError{code: exit.Code}
			}
			return nil
		}
	}
}

// filterExecutorEnvironment prevents credentials held by the agent process from
// crossing the executor boundary. Configuration values such as regions and
// ordinary build flags remain available; credential-like names fail closed.
func filterExecutorEnvironment(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || executorEnvironmentIsSensitive(name) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func executorEnvironmentIsSensitive(name string) bool {
	upper := strings.ToUpper(name)
	// The GitHub broker token is a short-lived, repository-scoped session lease,
	// not the underlying GitHub credential. The executor needs the pair so the
	// generated git/gh helpers can obtain credentials without exposing the
	// agent container's direct tokens.
	if upper == "AGENTAPI_GITHUB_BROKER_TOKEN" {
		return false
	}
	for _, fragment := range []string{
		"ACCESS_KEY", "API_KEY", "AUTH_TOKEN", "AUTHORIZATION", "BEARER", "COOKIE",
		"CREDENTIAL", "OAUTH", "PASSWORD", "PRIVATE_KEY", "SECRET", "SESSION_TOKEN", "TOKEN",
	} {
		if strings.Contains(upper, fragment) {
			return true
		}
	}
	return upper == "AUTH"
}

func readExecutorManagedFiles(encodedPaths string) ([]executorproxy.ManagedFile, error) {
	if strings.TrimSpace(encodedPaths) == "" {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(encodedPaths), &paths); err != nil {
		return nil, fmt.Errorf("decode executor managed file paths: %w", err)
	}
	return readExecutorManagedFilesFromPaths(paths)
}

func readExecutorManagedFilesFromPaths(paths []string) ([]executorproxy.ManagedFile, error) {
	files := make([]executorproxy.ManagedFile, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				files = append(files, executorproxy.ManagedFile{Path: path, Absent: true})
				continue
			}
			return nil, fmt.Errorf("stat executor managed file %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("executor managed file %s is not a regular file", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read executor managed file %s: %w", path, err)
		}
		files = append(files, executorproxy.ManagedFile{Path: path, Data: data, Mode: uint32(info.Mode().Perm())})
	}
	return files, nil
}

func hydrateExecutorManagedFiles(files []executorproxy.ManagedFile) error {
	for _, file := range files {
		if !filepath.IsAbs(file.Path) {
			return fmt.Errorf("executor managed file path must be absolute: %s", file.Path)
		}
		if file.Absent {
			if err := os.Remove(file.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove absent executor managed file %s: %w", file.Path, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(file.Path), 0o755); err != nil {
			return fmt.Errorf("create executor managed file directory %s: %w", file.Path, err)
		}
		mode := os.FileMode(file.Mode) & os.ModePerm
		if mode == 0 {
			mode = 0o600
		}
		if err := os.WriteFile(file.Path, file.Data, mode); err != nil {
			return fmt.Errorf("write executor managed file %s: %w", file.Path, err)
		}
	}
	return nil
}

type executorExitError struct{ code int }

func (e *executorExitError) Error() string {
	return fmt.Sprintf("executor command exited with code %d", e.code)
}

// ExecutorExitCode preserves the remote command's exit status through Cobra.
func ExecutorExitCode(err error) (int, bool) {
	var exitErr *executorExitError
	if errors.As(err, &exitErr) {
		return exitErr.code, true
	}
	return 0, false
}

func getenvDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// ExecutorClientArgsForBasename dispatches an invocation through the proxy when
// the ccplant binary is mounted over a shell executable.
func ExecutorClientArgsForBasename(argv []string) ([]string, bool) {
	if len(argv) == 0 {
		return nil, false
	}
	base := filepath.Base(argv[0])
	return argv[1:], base == "bash" || base == "sh"
}
