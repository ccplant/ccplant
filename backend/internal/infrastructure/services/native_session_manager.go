package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/nativeexecution"
)

// NativeSessionManager runs one agent-provisioner process per session on the host.
// Provision settings are kept in memory and pulled by the unmodified provisioner
// through the existing internal provisioner API.
type NativeSessionManager struct {
	isolation         *NativeIsolation
	mu                sync.RWMutex
	sessions          map[string]*NativeSession
	provisionRequests map[string]*ProvisionRequest
	stateDir          string
	proxyURL          string
	provisionerToken  string
	upstreamAuthToken string
	binaryPath        string
	filesystemSandbox bool
	httpClient        *http.Client
}

type NativeSession struct {
	isolation       *isolatedSession
	mu              sync.RWMutex
	id              string
	request         *entities.RunServerRequest
	rootDir         string
	agentPort       int
	agentSocket     string
	agentTransport  http.RoundTripper
	provisionerPort int
	cmd             *exec.Cmd
	pid             int
	startedAt       time.Time
	updatedAt       time.Time
	lastMessageAt   time.Time
	status          string
	statusMessage   string
	description     string
	annotations     entities.SessionAnnotations
	cancel          context.CancelFunc
	deleteDone      chan struct{}
	deleteErr       error
}

type nativeSessionState struct {
	ID                string                      `json:"id"`
	Request           *entities.RunServerRequest  `json:"request"`
	RootDir           string                      `json:"root_dir"`
	AgentPort         int                         `json:"agent_port"`
	AgentSocket       string                      `json:"agent_socket,omitempty"`
	ProvisionerPort   int                         `json:"provisioner_port"`
	PID               int                         `json:"pid"`
	StartedAt         time.Time                   `json:"started_at"`
	UpdatedAt         time.Time                   `json:"updated_at"`
	LastMessageAt     time.Time                   `json:"last_message_at"`
	Status            string                      `json:"status"`
	StatusMessage     string                      `json:"status_message,omitempty"`
	Annotations       entities.SessionAnnotations `json:"annotations,omitempty"`
	Description       string                      `json:"description,omitempty"`
	FilesystemSandbox bool                        `json:"filesystem_sandbox,omitempty"`
}

func NewNativeSessionManager(stateDir, proxyURL, provisionerToken, upstreamAuthToken, binaryPath string, filesystemSandbox bool, isolation ...*NativeIsolation) (*NativeSessionManager, error) {
	if stateDir == "" {
		return nil, errors.New("native state directory is required")
	}
	if proxyURL == "" {
		return nil, errors.New("native provisioner proxy URL is required")
	}
	if provisionerToken == "" {
		return nil, errors.New("native provisioner token is required")
	}
	absoluteStateDir, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, fmt.Errorf("resolve native state directory: %w", err)
	}
	stateDir = absoluteStateDir
	if binaryPath == "" {
		var err error
		binaryPath, err = os.Executable()
		if err != nil {
			return nil, fmt.Errorf("resolve executable: %w", err)
		}
	}
	if filesystemSandbox && runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("native filesystem sandbox is only supported on macOS")
	}
	if filesystemSandbox {
		if _, err := os.Stat(nativeSandboxExecPath); err != nil {
			return nil, fmt.Errorf("native filesystem sandbox requires %s: %w", nativeSandboxExecPath, err)
		}
	}
	for _, subdir := range []string{"sessions", "deleted"} {
		if err := os.MkdirAll(filepath.Join(stateDir, subdir), 0o700); err != nil {
			return nil, fmt.Errorf("create native state directory: %w", err)
		}
	}
	m := &NativeSessionManager{
		sessions:          make(map[string]*NativeSession),
		provisionRequests: make(map[string]*ProvisionRequest),
		stateDir:          stateDir,
		proxyURL:          strings.TrimRight(proxyURL, "/"),
		provisionerToken:  provisionerToken,
		upstreamAuthToken: upstreamAuthToken,
		binaryPath:        binaryPath,
		filesystemSandbox: filesystemSandbox,
		httpClient:        &http.Client{Timeout: 30 * time.Second},
	}
	if len(isolation) > 0 && isolation[0] != nil {
		m.isolation = isolation[0]
		if filesystemSandbox {
			return nil, errors.New("conflicting native isolation policies")
		}
		if err = m.reconcileIsolation(); err != nil {
			return nil, err
		}
		return m, nil
	}
	if _, err = os.Lstat(filepath.Join(stateDir, "isolated")); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("isolated state cannot be opened in trusted mode")
	}
	m.mu.Lock()
	err = m.restoreSessions()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (m *NativeSessionManager) CreateSession(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	if m.isolation != nil && req != nil && req.ProvisionSettings != nil && req.ProvisionSettings.ParentRuntime != nil {
		return nil, errors.New("parent runtime requires a runner allocation")
	}
	return m.CreateSessionDirect(ctx, id, req, webhookPayload)
}

func (m *NativeSessionManager) CreateSessionDirect(ctx context.Context, id string, req *entities.RunServerRequest, _ []byte) (entities.Session, error) {
	if req == nil {
		return nil, errors.New("native session requires allocation metadata")
	}
	if !validNativeSessionID(id) {
		return nil, fmt.Errorf("invalid native session ID %q", id)
	}
	if m.isolation != nil {
		return m.createIsolated(ctx, id, req)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.sessions[id]; exists {
		return nil, fmt.Errorf("session %s already exists", id)
	}
	if _, err := os.Stat(m.deletionFence(id)); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("session %s has been deleted", id)
	}

	root := filepath.Join(m.stateDir, "sessions", id)
	if err := os.Mkdir(root, 0o700); err != nil {
		return nil, fmt.Errorf("create native session root: %w", err)
	}
	created := false
	defer func() {
		if !created {
			_ = os.RemoveAll(root)
		}
	}()
	home := filepath.Join(root, "home")
	workdir := filepath.Join(root, "workdir")
	runtimeDir := filepath.Join(root, "runtime")
	buildDir := filepath.Join(root, "build")
	tmpDir := filepath.Join(root, "tmp")
	for _, dir := range []string{home, workdir, runtimeDir, buildDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create session directory %s: %w", dir, err)
		}
	}
	herdrRuntimeDir := nativeHerdrRuntimeDir(id)
	if err := os.MkdirAll(herdrRuntimeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create native herdr runtime directory: %w", err)
	}
	if err := os.Chmod(herdrRuntimeDir, 0o700); err != nil {
		return nil, fmt.Errorf("secure native herdr runtime directory: %w", err)
	}
	defer func() {
		if !created {
			_ = os.RemoveAll(herdrRuntimeDir)
		}
	}()
	agentPort, err := reserveTCPPort()
	if err != nil {
		return nil, err
	}
	provisionerPort, err := reserveTCPPort()
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	sessionCtx, cancel := context.WithCancel(context.Background())
	s := &NativeSession{
		id: id, request: req, rootDir: root, agentPort: agentPort,
		provisionerPort: provisionerPort, startedAt: now, updatedAt: now,
		lastMessageAt: now, status: "creating", description: req.InitialMessage, cancel: cancel,
	}
	s.setAgentSocket(filepath.Join(herdrRuntimeDir, "agent.sock"))
	provisionReq := &ProvisionRequest{
		RequestID: id + "-provision-" + rand.Text(), SessionID: id, Type: provisionRequestType,
		Settings: req.ProvisionSettings, Status: "pending", UpdatedAt: now,
	}

	logPath := filepath.Join(runtimeDir, "provisioner.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open provisioner log: %w", err)
	}
	cmd, err := m.newProvisionerCommand(sessionCtx, root, runtimeDir, provisionerPort)
	if err != nil {
		_ = logFile.Close()
		cancel()
		return nil, err
	}
	cmd.Dir = workdir
	cmd.Env = nativeProvisionerEnvironment(os.Environ(),
		"HOME="+home,
		// herdr-core uses XDG_RUNTIME_DIR for its Unix socket. Native session
		// homes can be deeply nested enough to exceed sockaddr_un's path limit.
		"XDG_RUNTIME_DIR="+herdrRuntimeDir,
		"TMPDIR="+tmpDir,
		"CFFIXED_USER_HOME="+home,
		"AGENTAPI_NATIVE_SESSION_ROOT="+root,
		"AGENTAPI_BUILD_DIR="+buildDir,
		"CCPLANT_BINARY_PATH="+m.binaryPath,
		"AGENTAPI_SESSION_ID="+id,
		"AGENTAPI_PORT="+strconv.Itoa(agentPort),
		"AGENTAPI_LOCAL_SOCKET="+s.agentSocket,
		"PROVISIONER_PROXY_URL="+m.proxyURL,
		"PROVISIONER_TOKEN="+deriveSessionControlToken(m.provisionerToken, id),
		"SESSION_CONTROL_TOKEN="+deriveSessionControlToken(m.provisionerToken, id),
		"PROVISIONER_UPSTREAM_AUTH_TOKEN="+m.upstreamAuthToken,
		"POD_NAME=native-"+id,
		"POD_NAMESPACE=native",
		"PROVISIONER_PRE_SCRIPT=true",
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Callbacks and deletion take m.mu. Publish only after committing the PID.
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		cancel()
		return nil, fmt.Errorf("start agent-provisioner: %w", err)
	}
	s.cmd = cmd
	s.pid = cmd.Process.Pid
	if err := m.persistSessionLocked(s); err != nil {
		go func() { _ = cmd.Wait() }()
		cleanupErr := terminateNativeProcessGroup(s.pid, root)
		cancel()
		_ = logFile.Close()
		return nil, errors.Join(err, cleanupErr)
	}
	m.sessions[id] = s
	m.provisionRequests[id] = provisionReq
	created = true
	go func() {
		err := cmd.Wait()
		_ = logFile.Close()
		m.finishNativeSession(s, err)
	}()
	go m.watchNativeSession(sessionCtx, s)
	return s, nil
}

func (m *NativeSessionManager) finishNativeSession(s *NativeSession, processErr error) {
	if s.isolation != nil {
		_ = m.DeleteSession(s.id)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.sessions[s.id] != s || s.status == "terminating" || s.status == "stopped" || s.pid == 0 {
		return
	}
	delete(m.provisionRequests, s.id)
	s.status = "error"
	s.updatedAt = time.Now().UTC()
	if processErr != nil {
		s.statusMessage = processErr.Error()
	}
	_ = m.persistSessionLocked(s)
	if err := terminateNativeProcessGroup(s.pid, s.rootDir); err != nil {
		s.statusMessage = "session cleanup failed: " + err.Error()
		_ = m.persistSessionLocked(s)
	} else {
		s.pid = 0
	}
	s.cancel()
}

func validNativeSessionID(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id
}

func nativeHerdrRuntimeDir(id string) string {
	// Darwin limits sockaddr_un paths to 103 usable bytes. os.TempDir() is
	// commonly a long /var/folders/... path there, so a UUID-sized session
	// suffix plus agent.sock can exceed the kernel limit. Hash the session ID
	// and fall back to the short, system-wide temporary directory while keeping
	// the per-session directory private (0700 at creation).
	sum := sha256.Sum256([]byte(id))
	name := fmt.Sprintf("ccp-hc-%x", sum[:16])
	candidate := filepath.Join(os.TempDir(), name)
	if len(filepath.Join(candidate, "agent.sock")) <= 103 {
		return candidate
	}
	return filepath.Join("/tmp", name)
}

func nativeProvisionerEnvironment(base []string, values ...string) []string {
	overrides := make(map[string]struct{}, len(values)+3)
	for _, value := range values {
		if key, _, ok := strings.Cut(value, "="); ok {
			overrides[key] = struct{}{}
		}
	}
	for _, key := range []string{"AGENTAPI_WORKDIR", "AGENTAPI_REPO_DIR", "CCPLANT_BINARY_PATH"} {
		overrides[key] = struct{}{}
	}
	env := make([]string, 0, len(base)+len(values))
	for _, value := range base {
		key, _, ok := strings.Cut(value, "=")
		if ok {
			if _, overridden := overrides[key]; overridden {
				continue
			}
		}
		env = append(env, value)
	}
	return append(env, values...)
}

func reserveTCPPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("reserve TCP port: %w", err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func (m *NativeSessionManager) ValidateProvisionerToken(token string) bool {
	return token != "" && len(token) == len(m.provisionerToken) && subtle.ConstantTimeCompare([]byte(token), []byte(m.provisionerToken)) == 1
}

func (m *NativeSessionManager) ValidateSessionControlToken(sessionID, token string) bool {
	if m.isolation != nil {
		m.mu.RLock()
		defer m.mu.RUnlock()
		s := m.sessions[sessionID]
		return s != nil && s.isolation != nil && m.provisionRequests[sessionID] != nil && subtle.ConstantTimeCompare([]byte(s.isolation.token), []byte(token)) == 1
	}
	return validateSessionControlToken(m.provisionerToken, sessionID, token)
}

func (m *NativeSessionManager) UsesRemoteProvisioner() bool { return true }

func (m *NativeSessionManager) ConnectProvisioner(_ context.Context, req ProvisionerConnectRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.provisionRequests[req.SessionID]
	if p == nil {
		return fmt.Errorf("provision request for session %s not found", req.SessionID)
	}
	return nil
}

func (m *NativeSessionManager) ClaimProvisionRequest(_ context.Context, sessionID, podName string) (*ProvisionRequest, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.provisionRequests[sessionID]
	if p == nil {
		return nil, false, nil
	}
	if !p.claimableBy(podName) {
		return nil, false, nil
	}
	p.claim(podName)
	copyReq := *p
	return &copyReq, true, nil
}

func (m *NativeSessionManager) UpdateProvisionRequestStatus(_ context.Context, sessionID, requestID string, update ProvisionRequestStatusUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.provisionRequests[sessionID]
	if p == nil {
		return fmt.Errorf("provision request for session %s not found", sessionID)
	}
	next := *p
	changed, err := next.advance(requestID, update)
	if err != nil || !changed {
		return err
	}
	if s := m.sessions[sessionID]; s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		status, message, updatedAt := s.status, s.statusMessage, s.updatedAt
		s.status = update.Status
		s.statusMessage = update.Message
		if update.Status == "ready" {
			s.status = "running"
			s.statusMessage = ""
		}
		s.updatedAt = time.Now().UTC()
		if err := m.persistSessionLocked(s); err != nil {
			s.status, s.statusMessage, s.updatedAt = status, message, updatedAt
			return err
		}
		if s.status == "error" && (s.pid > 0 || s.isolation != nil) {
			go m.finishNativeSession(s, nil)
		}
	}
	*p = next
	return nil
}

func (m *NativeSessionManager) GetSession(id string) entities.Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, ok := m.sessions[id]
	if !ok || session == nil {
		return nil
	}
	return session
}

func (m *NativeSessionManager) UpdateSessionAnnotations(ctx context.Context, id string, patch entities.UpdateSessionAnnotationsRequest) (entities.SessionAnnotations, error) {
	if err := ctx.Err(); err != nil {
		return entities.SessionAnnotations{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.sessions[id]
	if s == nil {
		return entities.SessionAnnotations{}, fmt.Errorf("session not found: %s", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleteDone != nil {
		return entities.SessionAnnotations{}, fmt.Errorf("session is being deleted: %s", id)
	}
	previous := s.annotations
	s.annotations = applySessionAnnotationPatch(previous, patch)
	if err := m.persistSessionLocked(s); err != nil {
		s.annotations = previous
		return entities.SessionAnnotations{}, err
	}
	return s.annotations, nil
}

func (m *NativeSessionManager) ListSessions(filter entities.SessionFilter) []entities.Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]entities.Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		if filter.UserID != "" && s.UserID() != filter.UserID {
			continue
		}
		if filter.Scope != "" && s.Scope() != filter.Scope {
			continue
		}
		if filter.TeamID != "" && s.TeamID() != filter.TeamID {
			continue
		}
		if filter.Status != "" && s.Status() != filter.Status {
			continue
		}
		result = append(result, s)
	}
	return result
}

// ActiveSessionCount returns the number of native workloads that have not
// reached a terminal state. Finished sessions may remain available for
// inspection until they are explicitly deleted, but must not be reported as
// active in manager heartbeats.
func (m *NativeSessionManager) ActiveSessionCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	count := 0
	for _, s := range m.sessions {
		if s != nil && nativeSessionStatusActive(s.Status()) {
			count++
		}
	}
	return count
}

func nativeSessionStatusActive(status string) bool {
	switch strings.ToLower(status) {
	case "error", "failed", "exited", "stopped", "terminated":
		return false
	default:
		return true
	}
}

func (m *NativeSessionManager) deletionFence(id string) string {
	return filepath.Join(m.stateDir, "deleted", id)
}

func (m *NativeSessionManager) recordDeletion(id string) error {
	// Runner IDs are unique. Keep a marker even if a delayed allocation's
	// DELETE arrives before its create operation.
	err := os.Mkdir(m.deletionFence(id), 0o700)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

func (m *NativeSessionManager) DeleteSession(id string) error {
	if !validNativeSessionID(id) {
		return fmt.Errorf("invalid native session ID %q", id)
	}
	m.mu.Lock()
	s := m.sessions[id]
	if s == nil {
		err := m.recordDeletion(id)
		m.mu.Unlock()
		return err
	}
	rel, pathErr := filepath.Rel(filepath.Join(m.stateDir, "sessions"), s.rootDir)
	if pathErr != nil || rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		m.mu.Unlock()
		return fmt.Errorf("unsafe session state path for %s", id)
	}
	s.mu.Lock()
	if s.deleteDone != nil {
		done := s.deleteDone
		s.mu.Unlock()
		m.mu.Unlock()
		<-done
		s.mu.RLock()
		err := s.deleteErr
		s.mu.RUnlock()
		return err
	}
	if s.status != "terminating" {
		if s.isolation != nil {
			s.isolation.lease.Revoke()
		}
		status, updatedAt := s.status, s.updatedAt
		s.status, s.updatedAt = "terminating", time.Now().UTC()
		if s.pid > 0 {
			if err := nativeexecution.WithStartLock(s.rootDir, func() error {
				return m.persistSessionLocked(s)
			}); err != nil {
				s.status, s.updatedAt = status, updatedAt
				s.mu.Unlock()
				m.mu.Unlock()
				return fmt.Errorf("persist native session termination: %w", err)
			}
		}
	}
	delete(m.provisionRequests, id)
	fenceErr := m.recordDeletion(id)
	if fenceErr != nil && s.isolation == nil {
		s.mu.Unlock()
		m.mu.Unlock()
		return fmt.Errorf("record native session deletion: %w", fenceErr)
	}
	s.deleteDone = make(chan struct{})
	s.deleteErr = nil
	done := s.deleteDone
	pid := s.pid
	cancel := s.cancel
	s.mu.Unlock()
	m.mu.Unlock()
	var err error
	if s.isolation != nil {
		cancel()
		err = errors.Join(fenceErr, s.isolation.lease.Stop())
		if err == nil {
			err = os.RemoveAll(s.rootDir)
		}
	} else {
		err = terminateNativeProcessGroup(pid, s.rootDir)
	}
	if cancel != nil {
		cancel()
	}
	m.mu.Lock()
	s.mu.Lock()
	s.deleteErr = err
	if err == nil {
		s.status = "stopped"
		delete(m.sessions, id)
	} else {
		s.statusMessage = "session cleanup failed: " + err.Error()
		s.updatedAt = time.Now().UTC()
	}
	close(done)
	if err != nil {
		s.deleteDone = nil
	}
	s.mu.Unlock()
	m.mu.Unlock()
	return err
}

func terminateNativeProcessGroup(pid int, root string) error {
	if strings.TrimSpace(root) == "" || filepath.Clean(root) == string(filepath.Separator) {
		return errors.New("unsafe session state path")
	}
	if pid > 0 {
		if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("terminate process group: %w", err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if syscall.Kill(-pid, 0) != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if syscall.Kill(-pid, 0) == nil {
			if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return fmt.Errorf("kill process group: %w", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) && syscall.Kill(-pid, 0) == nil {
				time.Sleep(25 * time.Millisecond)
			}
			if syscall.Kill(-pid, 0) == nil {
				return errors.New("process group still exists after SIGKILL")
			}
		}
	}
	return cleanupNativeSessionDirs(root)
}

func cleanupNativeSessionDirs(root string) error {
	// Tool-managed caches can contain read-only directories. In particular, Go
	// deliberately stores downloaded modules under 0555 directories, which
	// prevents RemoveAll from unlinking their children on macOS. Native session
	// roots are private disposable trees, so restore owner write permission on
	// directories before removing them. WalkDir does not follow symlinks.
	permissionErr := makeNativeSessionTreeRemovable(root)
	stateErr := os.RemoveAll(root)
	herdrErr := os.RemoveAll(nativeHerdrRuntimeDir(filepath.Base(root)))
	if stateErr == nil {
		permissionErr = nil
	}
	if stateErr != nil {
		stateErr = fmt.Errorf("remove session state: %w", stateErr)
	}
	if herdrErr != nil {
		herdrErr = fmt.Errorf("remove session herdr runtime: %w", herdrErr)
	}
	return errors.Join(permissionErr, stateErr, herdrErr)
}

func makeNativeSessionTreeRemovable(root string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o200 != 0 {
			return nil
		}
		if err := os.Chmod(path, info.Mode().Perm()|0o200); err != nil {
			return fmt.Errorf("make session directory removable %s: %w", path, err)
		}
		return nil
	})
}

func (m *NativeSessionManager) SendMessage(ctx context.Context, id, message string) error {
	s := m.nativeSession(id)
	if s == nil {
		return fmt.Errorf("session %s not found", id)
	}
	addr := s.Addr()
	if addr == "" {
		return fmt.Errorf("session %s runtime unavailable", id)
	}
	path := "/message"
	payload, _ := json.Marshal(map[string]string{"content": message, "type": "user"})
	if s.request != nil && strings.HasSuffix(s.request.AgentType, "-acp") {
		acpSessionID, err := m.getACPSessionID(ctx, s, addr)
		if err != nil {
			return err
		}
		path = "/rpc"
		payload, _ = json.Marshal(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      time.Now().UnixNano(),
			"method":  "session/prompt",
			"params": map[string]interface{}{
				"sessionId": acpSessionID,
				"prompt":    []map[string]string{{"type": "text", "text": message}},
			},
		})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.runtimeClient(m.httpClient).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("message returned %d: %s", resp.StatusCode, body)
	}
	s.mu.Lock()
	if s.status == "running" {
		s.lastMessageAt, s.updatedAt = time.Now().UTC(), time.Now().UTC()
		_ = m.persistSessionLocked(s)
	}
	s.mu.Unlock()
	return nil
}

func (m *NativeSessionManager) getACPSessionID(ctx context.Context, s *NativeSession, addr string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/session", nil)
	if err != nil {
		return "", err
	}
	resp, err := s.runtimeClient(m.httpClient).Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("ACP session returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.SessionID == "" {
		return "", errors.New("ACP session ID is empty")
	}
	return result.SessionID, nil
}

func (m *NativeSessionManager) StopAgent(ctx context.Context, id string) error {
	s := m.nativeSession(id)
	if s == nil {
		return fmt.Errorf("session %s not found", id)
	}
	addr := s.Addr()
	if addr == "" {
		return fmt.Errorf("session %s runtime unavailable", id)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/stop", nil)
	resp, err := s.runtimeClient(m.httpClient).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("stop returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (m *NativeSessionManager) GetMessages(ctx context.Context, id string) ([]portrepos.Message, error) {
	s := m.nativeSession(id)
	if s == nil {
		return nil, fmt.Errorf("session %s not found", id)
	}
	addr := s.Addr()
	if addr == "" {
		return nil, fmt.Errorf("session %s runtime unavailable", id)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/messages", nil)
	resp, err := s.runtimeClient(m.httpClient).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("messages returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Messages []portrepos.Message `json:"messages"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result.Messages, nil
}

func (m *NativeSessionManager) Shutdown(_ time.Duration) error {
	m.mu.RLock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.mu.RUnlock()
	for _, id := range ids {
		_ = m.DeleteSession(id)
	}
	return nil
}

func (m *NativeSessionManager) nativeSession(id string) *NativeSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[id]
}

// persistSessionLocked serializes snapshots and their writes with lifecycle changes.
func (m *NativeSessionManager) persistSessionLocked(s *NativeSession) error {
	state := nativeSessionState{ID: s.id, Request: s.request, RootDir: s.rootDir, AgentPort: s.agentPort,
		AgentSocket: s.agentSocket, ProvisionerPort: s.provisionerPort, PID: s.pid, StartedAt: s.startedAt, UpdatedAt: s.updatedAt,
		LastMessageAt: s.lastMessageAt, Status: s.status, StatusMessage: s.statusMessage, Description: s.description, Annotations: s.annotations,
		FilesystemSandbox: m.filesystemSandbox}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal native session state: %w", err)
	}
	path := filepath.Join(s.rootDir, "runtime", "state.json")
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func (m *NativeSessionManager) restoreSessions() error {
	entries, err := os.ReadDir(filepath.Join(m.stateDir, "sessions"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		sessionDir := filepath.Join(m.stateDir, "sessions", entry.Name())
		path := filepath.Join(sessionDir, "runtime", "state.json")
		data, err := os.ReadFile(path)
		if err != nil {
			_ = os.RemoveAll(sessionDir)
			continue
		}
		var state nativeSessionState
		if json.Unmarshal(data, &state) != nil || state.ID != entry.Name() || !validNativeSessionID(state.ID) || state.Request == nil || state.PID <= 0 {
			_ = os.RemoveAll(sessionDir)
			continue
		}
		savedRoot, err := filepath.Abs(state.RootDir)
		if err != nil || savedRoot != sessionDir {
			continue
		}
		if state.FilesystemSandbox != m.filesystemSandbox {
			continue
		}
		if state.Status == "terminating" || state.Status == "stopped" {
			if err := m.recordDeletion(state.ID); err != nil {
				return err
			}
		}
		if !nativeProcessGroupMatchesSession(state.PID, state.RootDir) {
			if err := cleanupNativeSessionDirs(sessionDir); err != nil {
				return err
			}
			continue
		}
		// The provision request is in-memory only. Incomplete sessions have
		// no way to finish provisioning after restart.
		_, fenceErr := os.Stat(m.deletionFence(state.ID))
		if fenceErr != nil && !errors.Is(fenceErr, os.ErrNotExist) {
			return fenceErr
		}
		socket := state.AgentSocket
		if socket == "" {
			legacySocket := filepath.Join(sessionDir, "runtime", "agent", "agent.sock")
			if info, err := os.Stat(legacySocket); err == nil && info.Mode()&os.ModeSocket != 0 {
				socket = legacySocket
			}
		}
		s := &NativeSession{id: state.ID, request: state.Request, rootDir: sessionDir,
			agentPort: state.AgentPort, provisionerPort: state.ProvisionerPort, pid: state.PID,
			startedAt: state.StartedAt, updatedAt: state.UpdatedAt, lastMessageAt: state.LastMessageAt,
			status: state.Status, statusMessage: state.StatusMessage, description: state.Description, annotations: state.Annotations}
		s.setAgentSocket(socket)
		if state.Status != "running" || fenceErr == nil ||
			!nativeProcessMatchesSession(state.PID, state.RootDir) || !s.runtimeHealthy() {
			if err := terminateNativeProcessGroup(state.PID, sessionDir); err != nil {
				return fmt.Errorf("clean up unrestorable native session %s: %w", state.ID, err)
			}
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		m.sessions[state.ID] = s
		go m.watchNativeSession(ctx, s)
	}
	return nil
}

func (m *NativeSessionManager) watchNativeSession(ctx context.Context, s *NativeSession) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.Status() != "running" || s.runtimeHealthy() {
				failures = 0
			} else {
				failures++
			}
			if failures >= 3 {
				m.finishNativeSession(s, errors.New("native agent health check failed"))
				return
			}
		}
	}
}

func nativeProcessMatchesSession(pid int, root string) bool {
	needle := "AGENTAPI_NATIVE_SESSION_ROOT=" + root
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
		for _, entry := range bytes.Split(data, []byte{0}) {
			if string(entry) == needle {
				return err == nil
			}
		}
		return false
	}
	if runtime.GOOS == "darwin" {
		data, err := exec.Command("ps", "eww", "-p", strconv.Itoa(pid), "-o", "command=").Output()
		return err == nil && bytes.Contains(data, []byte(needle))
	}
	return false
}

func nativeProcessGroupMatchesSession(group int, root string) bool {
	if nativeProcessMatchesSession(group, root) {
		return true
	}
	if syscall.Kill(-group, 0) != nil {
		return false
	}
	// The provisioner may have exited between the termination write and
	// manager restart. Linux and macOS can still identify its group by a
	// surviving member that inherited the session root.
	var pids []string
	switch runtime.GOOS {
	case "linux":
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return false
		}
		for _, entry := range entries {
			pids = append(pids, entry.Name())
		}
	case "darwin":
		data, err := exec.Command("ps", "-axo", "pid=").Output()
		if err != nil {
			return false
		}
		pids = strings.Fields(string(data))
	}
	for _, value := range pids {
		pid, err := strconv.Atoi(value)
		if err != nil || pid <= 0 {
			continue
		}
		if pgid, err := syscall.Getpgid(pid); err == nil && pgid == group && nativeProcessMatchesSession(pid, root) {
			return true
		}
	}
	return false
}

func (s *NativeSession) setAgentSocket(path string) {
	if path != "" {
		s.agentSocket = path
		s.agentTransport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
			DisableKeepAlives: true,
		}
	}
}

// RuntimeProxyTransport is used by the native manager's HMAC-authenticated proxy.
func (s *NativeSession) RuntimeProxyTransport() http.RoundTripper {
	if s.agentTransport == nil {
		return nil
	}
	return s.agentTransport
}

func (s *NativeSession) runtimeClient(fallback *http.Client) *http.Client {
	if s.agentTransport == nil {
		return fallback
	}
	client := &http.Client{Transport: s.agentTransport, Timeout: fallback.Timeout}
	if s.isolation != nil {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return client
}

func (s *NativeSession) runtimeHealthy() bool {
	client := s.runtimeClient(&http.Client{Timeout: 2 * time.Second})
	resp, err := client.Get("http://" + s.Addr() + "/status")
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (s *NativeSession) ID() string { return s.id }
func (s *NativeSession) Request() *entities.RunServerRequest {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.request
}
func (s *NativeSession) Addr() string {
	if s.Status() != "running" {
		return ""
	}
	if s.agentSocket != "" {
		return "native-agent"
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(s.agentPort))
}
func (s *NativeSession) UserID() string { return s.request.UserID }
func (s *NativeSession) Scope() entities.ResourceScope {
	if s.request.Scope == "" {
		return entities.ScopeUser
	}
	return s.request.Scope
}
func (s *NativeSession) TeamID() string          { return s.request.TeamID }
func (s *NativeSession) Tags() map[string]string { return s.request.Tags }
func (s *NativeSession) Status() string          { s.mu.RLock(); defer s.mu.RUnlock(); return s.status }
func (s *NativeSession) StartedAt() time.Time    { return s.startedAt }
func (s *NativeSession) UpdatedAt() time.Time    { s.mu.RLock(); defer s.mu.RUnlock(); return s.updatedAt }
func (s *NativeSession) LastMessageAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastMessageAt
}
func (s *NativeSession) Description() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.description
}
func (s *NativeSession) Annotations() entities.SessionAnnotations {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.annotations
}

func (s *NativeSession) StatusMessage() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.statusMessage
}
func (s *NativeSession) Cancel() {
	if s.cancel != nil {
		s.cancel()
	}
}

func (m *NativeSessionManager) CurrentProvisionClaim(ctx context.Context, session, id, pod string) (*ProvisionRequest, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.provisionRequests[session]
	if ctx.Err() != nil || p == nil {
		return nil, false
	}
	var valid bool
	if m.isolation != nil {
		valid = m.matchesIsolatedClaim(p, session, id, pod)
	} else {
		valid = p.matchesClaim(session, id, pod)
	}
	if !valid {
		return nil, false
	}
	snapshot := *p
	return &snapshot, true
}
