// Package provisioner provides the session Pod provisioner. The provisioner
// exposes local health/status endpoints and pulls provision requests from the
// proxy internal API.
package provisioner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/agentpolicy"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

const (
	restartAutoProvisionDelay = 15 * time.Second
	lifecycleMaxBodyBytes     = 16 << 20
	lifecycleMaxHeaderBytes   = 16 << 10
)

// Status represents the provisioning lifecycle state.
type Status string

const (
	// StatusPending means no provisioning has been triggered yet.
	StatusPending Status = "pending"
	// StatusProvisioning means provisioning is currently in progress.
	StatusProvisioning Status = "provisioning"
	// StatusReady means provisioning completed successfully and agentapi is running.
	StatusReady Status = "ready"
	// StatusError means provisioning failed.
	StatusError    Status = "error"
	statusStopping Status = "stopping"
)

// StatusResponse is the JSON body returned by GET /status.
type StatusResponse struct {
	RestartID string `json:"restart_id,omitempty"`
	Status    Status `json:"status"`
	Message   string `json:"message,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	AgentType string `json:"agent_type,omitempty"`
}

// Server is the agent-provisioner HTTP server.
type Server struct {
	lifecycleMu    sync.Mutex
	processMu      sync.Mutex // Orders ready and exit notifications.
	processExited  bool
	agentCancel    context.CancelFunc
	provisionDone  chan struct{}
	agentExited    chan struct{}
	agentWorkers   sync.WaitGroup
	activeSettings *sessionsettings.SessionSettings
	restartID      string

	port                    int
	host                    string
	socketPath              string
	settingsFile            string // path to optional auto-provision settings file
	httpClient              *http.Client
	filterClient            *http.Client
	filterURL               string
	filterProxyURL          string
	brokerURL               string
	brokerKey               string
	brokerSessionID         string
	brokerPolicy            *agentpolicy.ValidatedPolicy
	brokerAuthorizedTeamIDs []string
	brokerControlToken      string
	githubToken             string
	githubBrokerURL         string
	githubBrokerToken       string

	mu                     sync.RWMutex
	status                 Status
	message                string
	errorCode              string
	phase                  string
	phaseTime              time.Time
	serverCtx              context.Context // long-lived context for provisioning goroutines
	reporter               func(Status, string, string)
	restartSettingsHandler func(*sessionsettings.SessionSettings)
	startupDone            chan struct{}
	lifecycleHost          string
	lifecyclePort          int

	restartProvisionNow     chan struct{}
	restartProvisionNowOnce sync.Once
	herdrRPCMu              sync.Mutex
	herdrRPC                *herdrRPCBroker
}

// New creates a new Server.
//
//   - port:         TCP port to listen on (e.g. 9001)
//   - settingsFile: path to /session-settings/settings.yaml; if this file
//     exists at startup the server auto-provisions from it (Pod restart case).
func New(port int, settingsFile string) *Server {
	return NewWithHost("0.0.0.0", port, settingsFile)
}

// NewWithHost creates a Server bound to a specific local address.
func NewWithHost(host string, port int, settingsFile string) *Server {
	if strings.TrimSpace(host) == "" {
		host = "0.0.0.0"
	}
	s := &Server{
		host:           host,
		port:           port,
		settingsFile:   settingsFile,
		httpClient:     http.DefaultClient,
		filterURL:      "http://127.0.0.1:3129",
		filterProxyURL: "http://127.0.0.1:3128",
		status:         StatusPending,
		phase:          "starting",
		phaseTime:      time.Now(),
		startupDone:    make(chan struct{}),

		restartProvisionNow: make(chan struct{}),
	}
	if socketPath := strings.TrimSpace(os.Getenv("NETWORK_FILTER_CONTROL_SOCKET")); socketPath != "" {
		s.filterURL = "http://unix"
		s.filterClient = unixSocketHTTPClient(socketPath)
	}
	return s
}

// NewWithSocket creates a provisioner server that listens only on a Unix socket.
func NewWithSocket(socketPath, settingsFile string) *Server {
	s := NewWithHost("", 0, settingsFile)
	s.socketPath = socketPath
	return s
}

// ConfigureLifecycleListener exposes only the manager-owned restart lifecycle
// endpoints on TCP while the full provisioner API remains on its Unix socket.
func (s *Server) ConfigureLifecycleListener(host string, port int) {
	s.lifecycleHost = strings.TrimSpace(host)
	s.lifecyclePort = port
}

func (s *Server) lifecycleHandler() http.Handler {
	routes := map[string]struct {
		method      string
		requireAuth bool
		handler     http.HandlerFunc
	}{
		"/status":          {http.MethodGet, false, s.handleStatus},
		"/pause":           {http.MethodPost, false, s.handlePauseAgent},
		"/restart":         {http.MethodPost, false, s.handleRestartAgent},
		"/sandbox-domains": {http.MethodGet, false, s.handleSandboxDomains},
		"/sandbox-policy":  {http.MethodPost, true, s.handleSandboxPolicy},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != route.method {
			w.Header().Set("Allow", route.method)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength > lifecycleMaxBodyBytes {
			http.Error(w, "request body is too large", http.StatusRequestEntityTooLarge)
			return
		}
		if route.requireAuth && !s.authorizeLifecycle(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, lifecycleMaxBodyBytes)
		route.handler(w, r)
	})
}

func (s *Server) StartRestartAutoProvisionNow() {
	if s.restartProvisionNow == nil {
		return
	}
	s.restartProvisionNowOnce.Do(func() { close(s.restartProvisionNow) })
}

func (s *Server) waitForRestartAutoProvision(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	case <-s.restartProvisionNow:
	}
	return true
}

// Start starts the HTTP server and blocks until ctx is cancelled or a fatal
// error occurs.
//
// If settingsFile exists at startup (Pod restart case), provisioning is
// started automatically in the background before the HTTP server begins
// accepting requests.
func (s *Server) Start(ctx context.Context) error {
	// Store the server-level context so that provisioning goroutines survive
	// beyond the HTTP request that triggered them.
	s.serverCtx = ctx
	defer s.closeHerdrRPC()

	// Run an explicitly configured startup pre-script in the background. Agent
	// packages are part of the image, so the default startup path stays offline.
	go s.runStartupScript(ctx)

	// Auto-provision from Secret volume if available (Pod restart case). Give
	// the pull client time to claim an initial provision request first: the
	// restart Secret intentionally exists before the first Pod is created so it
	// can survive an early eviction, but it must not start a second agent in the
	// normal initial-provisioning path.
	if s.settingsFile != "" {
		if _, err := os.Stat(s.settingsFile); err == nil {
			log.Printf("[PROVISIONER] Settings file found at %s – scheduling restart auto-provisioning", s.settingsFile)
			settings, err := sessionsettings.LoadSettings(s.settingsFile)
			if err != nil {
				log.Printf("[PROVISIONER] Failed to load settings for auto-provisioning: %v", err)
			} else {
				go func() {
					if !s.waitForRestartAutoProvision(ctx, restartAutoProvisionDelay) {
						return
					}
					if !s.claimProvisioning() {
						status := s.GetStatus()
						log.Printf("[PROVISIONER] Skipping restart auto-provisioning because status is %s", status)
						return
					}
					log.Printf("[PROVISIONER] No initial provision request claimed; auto-provisioning from %s", s.settingsFile)
					s.mu.RLock()
					handler := s.restartSettingsHandler
					s.mu.RUnlock()
					if handler != nil {
						handler(settings)
					}
					s.runProvision(ctx, settings)
				}()
			}
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/livez", s.handleLivez)
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/status", s.handleStatus)
	mux.HandleFunc("/pause", s.handlePauseAgent)
	mux.HandleFunc("/restart", s.handleRestartAgent)
	mux.HandleFunc("/sandbox-domains", s.handleSandboxDomains)
	mux.HandleFunc("/sandbox-policy", s.handleSandboxPolicy)
	mux.HandleFunc("/one-time-secrets/", s.handleOneTimeSecret)
	mux.HandleFunc("/settings-secrets", s.handleSettingsSecrets)
	mux.HandleFunc("/settings-secrets/", s.handleSettingsSecret)
	mux.HandleFunc("/github-credentials", s.handleGitHubCredentials)
	mux.HandleFunc("/herdr/rpc", s.handleHerdrRPC)
	mux.HandleFunc("/herdr/events", s.handleHerdrEvents)
	mux.HandleFunc("/slack/api/", s.handleSlackPosting)
	mux.HandleFunc("/slack/deliveries/", s.handleSlackPosting)
	mux.HandleFunc("/notifications/send", s.handleCLIBroker)
	mux.HandleFunc("/internal/usage-events", s.handleCLIBroker)
	mux.HandleFunc(executorproxy.AuditPath, s.handleExecutorAudit)
	mux.HandleFunc("/sessions/", s.handleCLIBroker)
	mux.HandleFunc("/", s.handleCLIBroker)

	srv := &http.Server{Handler: mux}
	var listener net.Listener
	var listenErr error
	if s.socketPath != "" {
		if listenErr = prepareLocalSocketPath(s.socketPath); listenErr == nil {
			listener, listenErr = net.Listen("unix", s.socketPath)
		}
		if listenErr == nil {
			listenErr = os.Chmod(s.socketPath, 0o600)
		}
	} else {
		srv.Addr = net.JoinHostPort(s.host, strconv.Itoa(s.port))
		listener, listenErr = net.Listen("tcp", srv.Addr)
	}
	if listenErr != nil {
		return fmt.Errorf("listen provisioner: %w", listenErr)
	}
	var lifecycleListener net.Listener
	var lifecycleServer *http.Server
	if s.socketPath != "" && s.lifecyclePort > 0 {
		host := s.lifecycleHost
		if host == "" {
			host = "0.0.0.0"
		}
		lifecycleServer = &http.Server{
			Handler:           s.lifecycleHandler(),
			MaxHeaderBytes:    lifecycleMaxHeaderBytes,
			ReadHeaderTimeout: 5 * time.Second,
		}
		lifecycleListener, listenErr = net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(s.lifecyclePort)))
		if listenErr != nil {
			_ = listener.Close()
			return fmt.Errorf("listen provisioner lifecycle: %w", listenErr)
		}
	}
	defer func() {
		_ = listener.Close()
		if lifecycleListener != nil {
			_ = lifecycleListener.Close()
		}
		if s.socketPath != "" {
			_ = os.Remove(s.socketPath)
		}
	}()

	// Shutdown when context is cancelled.
	go func() {
		<-ctx.Done()
		status, msg, phase, elapsed := s.snapshot()
		log.Printf("[PROVISIONER] Context cancelled, shutting down HTTP server (status=%s, message=%q, phase=%q, phase_elapsed=%s, err=%v)", status, msg, phase, elapsed.Round(time.Millisecond), ctx.Err())
		_ = srv.Shutdown(context.Background())
		if lifecycleServer != nil {
			_ = lifecycleServer.Shutdown(context.Background())
		}
	}()

	log.Printf("[PROVISIONER] Listening on %s", listener.Addr())
	serveErr := make(chan error, 2)
	go func() { serveErr <- srv.Serve(listener) }()
	if lifecycleServer != nil {
		log.Printf("[PROVISIONER] Lifecycle listening on %s", lifecycleListener.Addr())
		go func() { serveErr <- lifecycleServer.Serve(lifecycleListener) }()
	}
	err := <-serveErr
	if err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("provisioner server error: %w", err)
	}
	return nil
}

func (s *Server) handleGitHubCredentials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	s.mu.RLock()
	directToken, brokerURL, brokerToken := s.githubToken, s.githubBrokerURL, s.githubBrokerToken
	s.mu.RUnlock()
	if directToken != "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"username": "x-access-token", "token": directToken})
		return
	}
	if brokerURL == "" || brokerToken == "" {
		http.Error(w, "GitHub credentials are not configured", http.StatusServiceUnavailable)
		return
	}

	upstreamURL, err := url.Parse(brokerURL)
	if err != nil {
		http.Error(w, "invalid GitHub broker URL", http.StatusServiceUnavailable)
		return
	}
	upstreamURL.RawQuery = r.URL.RawQuery
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstreamURL.String(), nil)
	if err != nil {
		http.Error(w, "invalid GitHub broker request", http.StatusBadRequest)
		return
	}
	upstream.Header.Set("Authorization", "Bearer "+brokerToken)
	upstream.Header.Set("Accept", "application/json")
	resp, err := s.httpClient.Do(upstream)
	if err != nil {
		http.Error(w, "GitHub broker upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close() //nolint:errcheck
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 1<<20))
}

// ConfigureCLIBroker supplies the parent endpoint used for credentialed CLI
// requests. The credential itself is learned from the in-memory provision
// settings and is never accepted from the local caller.
func (s *Server) ConfigureCLIBroker(parentURL, sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.brokerURL = strings.TrimRight(parentURL, "/")
	s.brokerSessionID = sessionID
}

func (s *Server) handleCLIBroker(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	parentURL, apiKey, sessionID, policy := s.brokerURL, s.brokerKey, s.brokerSessionID, s.brokerPolicy
	authorizedTeamIDs := append([]string(nil), s.brokerAuthorizedTeamIDs...)
	controlToken := s.brokerControlToken
	s.mu.RUnlock()
	if parentURL == "" || apiKey == "" || sessionID == "" {
		http.Error(w, "CLI broker is not ready", http.StatusServiceUnavailable)
		return
	}
	if len(authorizedTeamIDs) > 0 && controlToken == "" {
		http.Error(w, "CLI broker team capability is not ready", http.StatusServiceUnavailable)
		return
	}
	if !allowedCLIBrokerRequest(r, sessionID, policy) {
		http.Error(w, "CLI broker request is not allowed", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		http.Error(w, "request body is too large", http.StatusRequestEntityTooLarge)
		return
	}
	if r.URL.Path == "/notifications/send" {
		var notification map[string]any
		if err := json.Unmarshal(body, &notification); err != nil {
			http.Error(w, "invalid notification request", http.StatusBadRequest)
			return
		}
		delete(notification, "user_id")
		notification["session_id"] = sessionID
		body, _ = json.Marshal(notification)
	}
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, parentURL+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, "invalid broker request", http.StatusBadRequest)
		return
	}
	upstream.Header.Set("Authorization", "Bearer "+apiKey)
	if controlToken != "" {
		upstream.Header.Set("X-CCPlant-Session-ID", sessionID)
		upstream.Header.Set("X-CCPlant-Session-Control-Token", controlToken)
		upstream.Header.Set("X-CCPlant-Authorized-Teams", strings.Join(authorizedTeamIDs, ","))
	}
	for _, name := range []string{"Accept", "Content-Type", "Last-Event-ID"} {
		if value := r.Header.Get(name); value != "" {
			upstream.Header.Set(name, value)
		}
	}
	resp, err := http.DefaultClient.Do(upstream)
	if err != nil {
		http.Error(w, "CLI broker upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close() //nolint:errcheck
	for _, name := range []string{"Content-Type", "Cache-Control"} {
		if value := resp.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (s *Server) handleExecutorAudit(w http.ResponseWriter, r *http.Request) {
	if s.socketPath == "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parentURL, id, token, query := s.parentSessionCredential()
	if parentURL == "" || id == "" || token == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, executorproxy.MaxAuditPayload))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	s.forwardSessionRequest(w, r, parentURL, id, token, "/executor-audit-events"+query, bytes.NewReader(body), "application/json", false)
}

func (s *Server) parentSessionCredential() (parentURL, id, token, query string) {
	s.mu.RLock()
	parentURL, id = s.brokerURL, s.brokerSessionID
	var runtime *sessionsettings.ParentRuntimeConfig
	if s.activeSettings != nil && s.activeSettings.ParentRuntime != nil {
		copy := *s.activeSettings.ParentRuntime
		runtime = &copy
	}
	s.mu.RUnlock()
	token = os.Getenv("SESSION_CONTROL_TOKEN")
	if runtime != nil && runtime.Enabled {
		parentURL, id, token = runtime.Endpoint, runtime.SessionID, runtime.Token
		query = "?generation=" + strconv.FormatInt(runtime.Generation, 10)
	}
	return
}

var slackAPIPath = regexp.MustCompile(`^/slack/api/[a-zA-Z][a-zA-Z0-9]*(\.[a-zA-Z][a-zA-Z0-9]*)+$`)

func (s *Server) handleSlackPosting(w http.ResponseWriter, r *http.Request) {
	if s.socketPath == "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	path := r.URL.Path
	readDelivery := strings.HasPrefix(path, "/slack/deliveries/")
	if readDelivery {
		delivery := strings.TrimPrefix(path, "/slack/deliveries/")
		if _, err := uuid.Parse(delivery); err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
	}
	if !readDelivery && !slackAPIPath.MatchString(path) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method != http.MethodGet && (r.Method != http.MethodPost || readDelivery) {
		allow := "GET, POST"
		if readDelivery {
			allow = "GET"
		}
		w.Header().Set("Allow", allow)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parentURL, id, token, query := s.parentSessionCredential()
	if parentURL == "" || id == "" || token == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	params.Del("generation")
	params.Del("token")
	if !readDelivery && len(params) > 0 {
		if query == "" {
			query = "?"
		} else {
			query += "&"
		}
		query += params.Encode()
	}
	var body io.Reader
	if !readDelivery && r.Body != http.NoBody {
		body = r.Body
	}
	s.forwardSessionRequest(w, r, parentURL, id, token, path+query, body, r.Header.Get("Content-Type"), true)
}

func (s *Server) forwardSessionRequest(w http.ResponseWriter, r *http.Request, parentURL, id, token, suffix string, body io.Reader, contentType string, returnBody bool) {
	endpoint := strings.TrimRight(parentURL, "/") + "/internal/session-runtime/" + url.PathEscape(id) + suffix
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, endpoint, body)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	upstream.Header.Set("Authorization", "Bearer "+token)
	if strings.HasPrefix(suffix, "/slack/api/") {
		if body != nil {
			upstream.ContentLength = r.ContentLength
		}
		for _, name := range []string{"Accept", "Content-Encoding", "User-Agent"} {
			if value := r.Header.Get(name); value != "" {
				upstream.Header.Set(name, value)
			}
		}
	}
	if contentType != "" {
		upstream.Header.Set("Content-Type", contentType)
	}
	httpClient := *s.client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := httpClient.Do(upstream)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close() //nolint:errcheck
	if returnBody {
		for _, name := range []string{"Content-Type", "Retry-After", "X-CCPlant-Slack-Delivery-ID", "X-Slack-Req-Id", "X-OAuth-Scopes", "X-Accepted-OAuth-Scopes"} {
			if value := resp.Header.Get(name); value != "" {
				w.Header().Set(name, value)
			}
		}
	}
	w.WriteHeader(resp.StatusCode)
	if returnBody {
		_, _ = io.Copy(w, resp.Body)
	}
}

func allowedCLIBrokerRequest(r *http.Request, sessionID string, policy *agentpolicy.ValidatedPolicy) bool {
	path := r.URL.Path
	if path == "/internal/usage-events" {
		return r.Method == http.MethodPost
	}
	if policy != nil {
		if path == "/"+url.PathEscape(sessionID)+"/message" {
			return r.Method == http.MethodPost && policy.Allows("sessions", "update")
		}
		resource, action, ok := agentpolicy.RequestOperation(r)
		return ok && policy.Allows(resource, action)
	}
	if path == "/notifications/send" {
		return r.Method == http.MethodPost
	}
	escapedID := url.PathEscape(sessionID)
	if path == "/sessions/"+escapedID || strings.HasPrefix(path, "/sessions/"+escapedID+"/") {
		return true
	}
	return path == "/"+escapedID+"/message" && r.Method == http.MethodPost
}

var allowedHerdrMethods = map[string]struct{}{
	"terminal.list":      {},
	"terminal.get":       {},
	"terminal.read":      {},
	"terminal.send":      {},
	"terminal.interrupt": {},
}

// handleHerdrEvents exposes herdr-core's long-lived fact stream as SSE.  The
// first event is a complete terminal snapshot; subsequent events describe
// changes, so browser clients can refresh only when the underlying state moves.
func (s *Server) handleHerdrEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, err := os.Stat(herdrParkMarkerPath()); err == nil {
		http.Error(w, "herdr-core is parked for session suspend", http.StatusServiceUnavailable)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	for r.Context().Err() == nil {
		cmd := exec.CommandContext(r.Context(), "hc", "events", "--json")
		stdout, err := cmd.StdoutPipe()
		if err == nil {
			var stderr bytes.Buffer
			cmd.Stderr = &limitedWriter{writer: &stderr, remaining: 64 << 10}
			err = cmd.Start()
			if err == nil {
				scanner := bufio.NewScanner(stdout)
				scanner.Buffer(make([]byte, 64*1024), 8<<20)
				for scanner.Scan() {
					line := scanner.Bytes()
					if !json.Valid(line) {
						continue
					}
					if _, err := fmt.Fprintf(w, "data: %s\n\n", line); err != nil {
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
						return
					}
					flusher.Flush()
				}
				if scanErr := scanner.Err(); scanErr != nil && r.Context().Err() == nil {
					log.Printf("[PROVISIONER] herdr-core event stream failed: %v", scanErr)
				}
				_ = cmd.Wait()
			}
		}
		if r.Context().Err() != nil {
			return
		}
		// hc can exit while herdr-core is still starting or briefly reconnecting.
		// Keep the HTTP stream alive and retry instead of turning that transient
		// state into an EOF for every browser subscriber.
		if _, err := io.WriteString(w, ": reconnecting\n\n"); err != nil {
			return
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// handleHerdrRPC exposes the small, user-facing part of herdr-core's JSON-RPC
// API. herdr-core speaks JSON-RPC over stdin/stdout through `hc connect`; the
// provisioner is the only process in a session Pod that can reach that local
// transport. Keep the allowlist deliberately narrower than the full API: the
// web UI may inspect and talk to existing terminals, but cannot start or kill
// arbitrary processes.
func (s *Server) handleHerdrRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, err := os.Stat(herdrParkMarkerPath()); err == nil {
		http.Error(w, "herdr-core is parked for session suspend", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "invalid JSON-RPC request", http.StatusBadRequest)
		return
	}
	var request struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
	}
	if err := json.Unmarshal(body, &request); err != nil || request.JSONRPC != "2.0" || len(request.ID) == 0 {
		http.Error(w, "invalid JSON-RPC request", http.StatusBadRequest)
		return
	}
	if _, ok := allowedHerdrMethods[request.Method]; !ok {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      request.ID,
			"error": map[string]interface{}{
				"code": -32601, "message": "Method not found",
			},
		})
		return
	}

	response, err := s.herdrRPCBroker().Call(r.Context(), body)
	if err != nil {
		log.Printf("[PROVISIONER] herdr-core RPC %s failed: %v", request.Method, err)
		http.Error(w, "herdr-core is unavailable", http.StatusBadGateway)
		return
	}
	if !json.Valid(response) {
		log.Printf("[PROVISIONER] herdr-core RPC %s returned invalid JSON", request.Method)
		http.Error(w, "invalid response from herdr-core", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(response)
}

type limitedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, fmt.Errorf("output limit exceeded")
	}
	n, err := w.writer.Write(p)
	w.remaining -= int64(n)
	return n, err
}

// handleOneTimeSecret lets the agent process consume a value without exposing
// the parent runtime bearer token to that process. This server is reachable
// through a Kubernetes Service, so the endpoint is explicitly loopback-only.
func (s *Server) handleOneTimeSecret(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// A Unix-domain listener is already restricted by the socket's 0600 mode and
	// does not provide an IP:port RemoteAddr. Apply the loopback check only to
	// the legacy TCP listener; otherwise every request through the preferred
	// local socket is rejected as malformed.
	if s.socketPath == "" && !isLoopbackRemoteAddr(r.RemoteAddr) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	secretID := strings.TrimPrefix(r.URL.Path, "/one-time-secrets/")
	if secretID == "" || strings.Contains(secretID, "/") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	s.mu.RLock()
	settings := s.activeSettings
	var runtime *sessionsettings.ParentRuntimeConfig
	if settings != nil && settings.ParentRuntime != nil {
		copy := *settings.ParentRuntime
		runtime = &copy
	}
	s.mu.RUnlock()
	if runtime == nil || !runtime.Enabled || runtime.Endpoint == "" || runtime.SessionID == "" || runtime.Token == "" {
		http.Error(w, "parent runtime unavailable", http.StatusServiceUnavailable)
		return
	}

	endpoint := strings.TrimRight(runtime.Endpoint, "/") + "/internal/session-control/" + url.PathEscape(runtime.SessionID) + "/secrets/" + url.PathEscape(secretID)
	query := url.Values{}
	query.Set("generation", fmt.Sprintf("%d", runtime.Generation))
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		http.Error(w, "failed to create parent request", http.StatusInternalServerError)
		return
	}
	req.Header.Set("Authorization", "Bearer "+runtime.Token)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		log.Printf("[PROVISIONER] one-time secret parent request failed: %v", err)
		http.Error(w, "parent runtime unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// handleSettingsSecret proxies an explicitly profile-authorized settings
// Secret read while keeping the parent runtime credential out of the agent.
func (s *Server) handleSettingsSecret(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.socketPath == "" && !isLoopbackRemoteAddr(r.RemoteAddr) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	secretID := strings.TrimPrefix(r.URL.Path, "/settings-secrets/")
	if secretID == "" || strings.Contains(secretID, "/") || r.URL.Query().Get("key") == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	s.mu.RLock()
	settings := s.activeSettings
	var runtime *sessionsettings.ParentRuntimeConfig
	if settings != nil && settings.ParentRuntime != nil {
		copy := *settings.ParentRuntime
		runtime = &copy
	}
	s.mu.RUnlock()
	if runtime == nil || !runtime.Enabled || runtime.Endpoint == "" || runtime.SessionID == "" || runtime.Token == "" {
		http.Error(w, "parent runtime unavailable", http.StatusServiceUnavailable)
		return
	}

	endpoint := strings.TrimRight(runtime.Endpoint, "/") + "/internal/session-control/" + url.PathEscape(runtime.SessionID) + "/settings-secrets/" + url.PathEscape(secretID)
	query := url.Values{}
	query.Set("generation", fmt.Sprintf("%d", runtime.Generation))
	query.Set("key", r.URL.Query().Get("key"))
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		http.Error(w, "failed to create parent request", http.StatusInternalServerError)
		return
	}
	req.Header.Set("Authorization", "Bearer "+runtime.Token)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		log.Printf("[PROVISIONER] settings secret parent request failed: %v", err)
		http.Error(w, "parent runtime unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// handleSettingsSecrets proxies metadata for the settings Secrets authorized
// by the active session profile. Secret values are never returned by this path.
func (s *Server) handleSettingsSecrets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.socketPath == "" && !isLoopbackRemoteAddr(r.RemoteAddr) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	s.mu.RLock()
	settings := s.activeSettings
	var runtime *sessionsettings.ParentRuntimeConfig
	if settings != nil && settings.ParentRuntime != nil {
		copy := *settings.ParentRuntime
		runtime = &copy
	}
	s.mu.RUnlock()
	if runtime == nil || !runtime.Enabled || runtime.Endpoint == "" || runtime.SessionID == "" || runtime.Token == "" {
		http.Error(w, "parent runtime unavailable", http.StatusServiceUnavailable)
		return
	}

	endpoint := strings.TrimRight(runtime.Endpoint, "/") + "/internal/session-control/" + url.PathEscape(runtime.SessionID) + "/settings-secrets"
	query := url.Values{}
	query.Set("generation", fmt.Sprintf("%d", runtime.Generation))
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		http.Error(w, "failed to create parent request", http.StatusInternalServerError)
		return
	}
	req.Header.Set("Authorization", "Bearer "+runtime.Token)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		log.Printf("[PROVISIONER] settings secret list parent request failed: %v", err)
		http.Error(w, "parent runtime unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

func (s *Server) SetRestartSettingsHandler(handler func(*sessionsettings.SessionSettings)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restartSettingsHandler = handler
}

func (s *Server) handleLivez(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// handleHealthz keeps stock runners out of the allocator until their startup
// prefetch has finished. Without this gate a runner can be claimed while the
// network-filter sidecar is still starting, causing ACP package installation
// to fail and the allocated session to time out.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	select {
	case <-s.startupDone:
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"ok":false,"reason":"startup prefetch in progress"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// handleStatus returns the current provisioning state as JSON.
// When the provisioner is in an error state, it returns HTTP 500 so that
// clients can distinguish a permanent failure from a transient startup delay.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	resp := StatusResponse{Status: s.status, Message: s.message, ErrorCode: s.errorCode, RestartID: s.restartID}
	if s.activeSettings != nil {
		resp.AgentType = s.activeSettings.Session.AgentType
	}
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	if resp.Status == StatusError {
		w.WriteHeader(http.StatusInternalServerError)
	}
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		log.Printf("[PROVISIONER] Failed to encode status response: %v", err)
	}
}

func (s *Server) currentAgentType() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.activeSettings != nil && strings.TrimSpace(s.activeSettings.Session.AgentType) != "" {
		return s.activeSettings.Session.AgentType
	}
	return strings.TrimSpace(os.Getenv("AGENTAPI_AGENT_TYPE"))
}

// setStatus updates the provisioning state thread-safely.
func (s *Server) setStatus(st Status, msg string) {
	s.mu.Lock()
	s.setStatusLocked(st, msg)
}

// setStatusLocked commits the snapshot and releases mu before notifying.
func (s *Server) setStatusLocked(st Status, msg string) {
	s.status = st
	s.message = msg
	s.errorCode = classifyProvisionError(msg)
	reporter := s.reporter
	errorCode := s.errorCode
	s.mu.Unlock()
	log.Printf("[PROVISIONER] Status changed to %s%s", st, func() string {
		if msg != "" {
			return ": " + msg
		}
		return ""
	}())
	if reporter != nil {
		reporter(st, msg, errorCode)
	}
}

func (s *Server) setPhase(phase string) {
	s.mu.Lock()
	s.phase = phase
	s.phaseTime = time.Now()
	s.mu.Unlock()
	log.Printf("[PROVISIONER] Phase changed to %s", phase)
}

func (s *Server) snapshot() (Status, string, string, time.Duration) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status, s.message, s.phase, time.Since(s.phaseTime)
}

// GetStatus returns the current status (used by tests).
func (s *Server) GetStatus() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

// claimProvisioning atomically reserves the single provisioning slot.
func (s *Server) claimProvisioning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != StatusPending {
		return false
	}
	s.status = StatusProvisioning
	s.message = ""
	s.errorCode = ""
	return true
}

// SetStatusReporter installs a callback invoked on every status transition.
func (s *Server) SetStatusReporter(fn func(Status, string, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reporter = fn
}

const codexAuthRequiredErrorCode = "codex_auth_required"

func classifyProvisionError(message string) string {
	if strings.Contains(strings.ToLower(message), "authentication required") {
		return codexAuthRequiredErrorCode
	}
	return ""
}

// handleSandboxDomains proxies GET /sandbox-domains to the network filter control
// server (127.0.0.1:3129/domains) and returns the accessed domain list.
// Returns 503 when the network filter is not running (no sandbox sidecar).
func (s *Server) handleSandboxDomains(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !authorizeLifecycleCredential(w, r) {
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.controlURL()+"/domains", nil)
	if err != nil {
		http.Error(w, "invalid network filter request", http.StatusInternalServerError)
		return
	}
	s.authorizeNetworkFilter(req)
	resp, err := s.networkFilterClient().Do(req)
	if err != nil {
		http.Error(w, "network filter not available", http.StatusServiceUnavailable)
		return
	}
	defer resp.Body.Close() //nolint:errcheck

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// handleSandboxPolicy replaces the running network filter policy. This is used
// when a pre-warmed stock Pod is adopted for a session with its own sandbox
// policy, allowing the policy to change without restarting the Pod.
func (s *Server) handleSandboxPolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload sessionsettings.SandboxPolicyPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "invalid network filter policy", http.StatusBadRequest)
		return
	}
	result, err := applyAndVerifyNetworkFilterPolicy(
		r.Context(), s.networkFilterClient(), s.controlURL(), s.proxyURL(),
		strings.TrimSpace(os.Getenv("PROVISIONER_TOKEN")), payload,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Server) client() *http.Client {
	if s.httpClient != nil {
		return s.httpClient
	}
	return http.DefaultClient
}

func (s *Server) networkFilterClient() *http.Client {
	if s.filterClient != nil {
		return s.filterClient
	}
	// Keep manually constructed Servers in tests and integrations compatible.
	return s.client()
}

func (s *Server) controlURL() string {
	if s.filterURL != "" {
		return s.filterURL
	}
	return "http://127.0.0.1:3129"
}

func (s *Server) proxyURL() string {
	if s.filterProxyURL != "" {
		return s.filterProxyURL
	}
	return "http://127.0.0.1:3128"
}

func (s *Server) authorizeNetworkFilter(req *http.Request) {
	if token := strings.TrimSpace(os.Getenv("PROVISIONER_TOKEN")); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

// runStartupScript executes PROVISIONER_PRE_SCRIPT, when explicitly configured,
// as soon as the Pod starts. Agent packages are baked into the image; an empty
// value therefore completes immediately without contacting a package registry.
// Failure is non-fatal: a warning is logged and the server continues normally.
func (s *Server) runStartupScript(ctx context.Context) {
	defer close(s.startupDone)
	script := strings.TrimSpace(os.Getenv("PROVISIONER_PRE_SCRIPT"))
	if script == "" {
		log.Printf("[PROVISIONER] Agent packages are preinstalled; skipping startup pre-script")
		return
	}
	if os.Getenv("AGENTAPI_SCIA_SESSION_SIDECAR_ENABLED") == "true" {
		waitForSciaProxy(ctx, "http://127.0.0.1:18081", 15*time.Second)
	}
	waitForLocalTCP(ctx, "127.0.0.1:3128", 30*time.Second)
	log.Printf("[PROVISIONER] Running startup pre-script")
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Env = withoutProxyEnv(os.Environ())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		log.Printf("[PROVISIONER] Warning: startup pre-script failed (continuing): %v", err)
	} else {
		log.Printf("[PROVISIONER] Startup pre-script complete")
	}
}

func waitForLocalTCP(ctx context.Context, address string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext(ctx, "tcp", address)
		if err == nil {
			_ = conn.Close()
			log.Printf("[PROVISIONER] local network proxy is ready at %s", address)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	log.Printf("[PROVISIONER] Warning: local network proxy did not become ready before timeout: %s", address)
	if data, err := os.ReadFile("/run/nfa/network-filter.log"); err == nil && len(data) > 0 {
		log.Printf("[PROVISIONER] network-filter startup log:\n%s", strings.TrimSpace(string(data)))
	}
}

func withoutProxyEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			filtered = append(filtered, entry)
			continue
		}
		switch key {
		case "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy",
			"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS",
			"AGENTAPI_SCIA_PROXY_URL", "AGENTAPI_SCIA_GOOGLE_CREDENTIAL", "AGENTAPI_SCIA_USER_NAMESPACE":
			continue
		default:
			filtered = append(filtered, entry)
		}
	}
	return filtered
}
