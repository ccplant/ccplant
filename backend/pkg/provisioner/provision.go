package provisioner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/agentpolicy"
	"github.com/takutakahashi/agentapi-proxy/pkg/nativeexecution"
	"github.com/takutakahashi/agentapi-proxy/pkg/proxybinary"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

const (
// webhookPayloadPath is the well-known path where the webhook payload JSON
// is exposed inside the session container.
// For non-stock sessions this file is provided by a read-only Kubernetes
// Secret volume mount.  For stock sessions (pre-warmed pods) the volume is
// absent; the provisioner writes the file itself from SessionSettings so
// that both paths behave identically.
)

var errSessionStateBackendUnavailable = errors.New("session persistence backend is unavailable")
var errSessionSuspendUnsupported = errors.New("session suspend endpoint is unavailable")

var runtimeHome = provisionerHome()
var claudeMDPath = filepath.Join(runtimeHome, ".claude", "CLAUDE.md")
var workdirRepoPath = envPath("AGENTAPI_REPO_DIR", filepath.Join(runtimeHome, "workdir", "repo"))
var webhookPayloadPath = nativeRuntimePath("webhook", "payload.json", "/opt/webhook/payload.json")
var codexRequirementsPath = nativeRuntimePath("codex", "requirements.toml", "/etc/codex/requirements.toml")
var acpHistoryPath = nativeRuntimePath("acp-posts", "history.jsonl", "/opt/acp-posts/history.jsonl")
var piAgentInstructionsPath = filepath.Join(runtimeHome, ".pi", "agent", "AGENTS.md")
var piSettingsPath = filepath.Join(runtimeHome, ".pi", "agent", "settings.json")
var antigravityAgentInstructionsPath = filepath.Join(runtimeHome, ".gemini", "AGENTS.md")
var antigravitySettingsPath = filepath.Join(runtimeHome, ".gemini", "antigravity-cli", "settings.json")
var antigravityMCPConfigPath = filepath.Join(runtimeHome, ".gemini", "config", "mcp_config.json")

const sessionRestoreMarkerPrefix = "agentapi-session-restore-complete-"
const sessionProvisionAbortedMarkerPrefix = "agentapi-session-provision-aborted-"

const mountedSettingsSanitizeTimeout = 2 * time.Minute

func sessionRestoreMarkerPath(sessionID string) string {
	return filepath.Join(os.TempDir(), sessionRestoreMarkerPrefix+sessionID)
}

func sessionProvisionAbortedMarkerPath(sessionID string) string {
	return filepath.Join(os.TempDir(), sessionProvisionAbortedMarkerPrefix+sessionID)
}

func workspaceRestoredMarkerPath() string {
	return filepath.Join(filepath.Dir(workdirRepoPath), ".agentapi", "workspace-restored")
}

func workspaceAlreadyRestored(sourceID string) bool {
	if data, err := os.ReadFile(workspaceRestoredMarkerPath()); err == nil && strings.TrimSpace(string(data)) == sourceID {
		return true
	}
	volumePath := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH"))
	if volumePath == "" {
		return false
	}
	info, err := os.Stat(volumePath)
	return err == nil && info.Mode().IsRegular()
}

func recordWorkspaceRestored(sourceID string) error {
	path := workspaceRestoredMarkerPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(sourceID), 0o600)
}

func scheduleSessionSuspendFromReady(ctx context.Context) error {
	proxy := sessionControlProxyURL()
	token := os.Getenv("SESSION_CONTROL_TOKEN")
	sessionID := sessionControlSessionID()
	if proxy == "" || token == "" || sessionID == "" {
		return nil
	}
	requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, proxy+"/internal/session-state/"+url.PathEscape(sessionID)+"/suspend", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNotImplemented {
		return fmt.Errorf("%w: HTTP %d", errSessionSuspendUnsupported, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("schedule session suspend returned HTTP %d", resp.StatusCode)
	}
	return nil
}

const (
	readySuspendRetryInitial = time.Second
	readySuspendRetryMax     = 30 * time.Second
)

func retryScheduleSessionSuspendFromReady(ctx context.Context, sessionID string, initialBackoff, maxBackoff time.Duration) {
	backoff := initialBackoff
	for {
		if err := scheduleSessionSuspendFromReady(ctx); err == nil {
			return
		} else if errors.Is(err, errSessionSuspendUnsupported) {
			log.Printf("[PROVISIONER] Idle suspend is unavailable for session %s; automatic scheduling disabled: %v", sessionID, err)
			return
		} else {
			log.Printf("[PROVISIONER] Failed to schedule idle suspend after setup for session %s; retrying in %s: %v", sessionID, backoff, err)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = minDuration(backoff*2, maxBackoff)
	}
}

const (
	containerJavaScriptRuntime  = "/usr/local/bin/node"
	containerCodexACPEntrypoint = "/home/agentapi/.npm-global/bin/codex-acp"
)

func envPath(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func provisionerHome() string {
	if strings.TrimSpace(os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT")) != "" {
		return envPath("HOME", "/home/agentapi")
	}
	return "/home/agentapi"
}

func nativeRuntimePath(parts ...string) string {
	fallback := parts[len(parts)-1]
	parts = parts[:len(parts)-1]
	if root := strings.TrimSpace(os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT")); root != "" {
		pathParts := append([]string{root, "runtime"}, parts...)
		return filepath.Join(pathParts...)
	}
	return fallback
}

func isolatedRuntimePath(name, fallback string) string {
	if os.Getenv("CCPLANT_ISOLATED") == "1" {
		return nativeRuntimePath(name, fallback)
	}
	return fallback
}

func normalizeNativeSettings(settings *sessionsettings.SessionSettings) {
	root := strings.TrimSpace(os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT"))
	if root == "" || settings == nil {
		return
	}
	rewrite := func(path string) string {
		if path == acp.ProfileInstructionsPath {
			return isolatedRuntimePath("acp-profile-instructions", path)
		}
		if path == "/home/agentapi" {
			return runtimeHome
		}
		if strings.HasPrefix(path, "/home/agentapi/") {
			return filepath.Join(runtimeHome, strings.TrimPrefix(path, "/home/agentapi/"))
		}
		return path
	}
	if settings.Repository != nil {
		settings.Repository.CloneDir = rewrite(settings.Repository.CloneDir)
		if settings.Repository.CloneDir == "" {
			settings.Repository.CloneDir = workdirRepoPath
		}
	}
	for i := range settings.Repositories {
		settings.Repositories[i].CloneDir = rewrite(settings.Repositories[i].CloneDir)
	}
	for i := range settings.Files {
		settings.Files[i].Path = rewrite(settings.Files[i].Path)
	}
	for i, path := range settings.RemoveFiles {
		settings.RemoveFiles[i] = rewrite(path)
	}
	for i, path := range settings.UnsyncedFilePaths {
		settings.UnsyncedFilePaths[i] = rewrite(path)
	}
	for i := range settings.Storages {
		settings.Storages[i].MountPath = rewrite(settings.Storages[i].MountPath)
	}
	if settings.Env == nil {
		settings.Env = make(map[string]string)
	}
	if runtime.GOOS == "darwin" && os.Getenv("CCPLANT_ISOLATED") == "1" {
		settings.Env["AGENTAPI_NATIVE_SESSION_ROOT"] = root
		settings.Env["CCPLANT_ISOLATED"] = "1"
	}
	settings.Env["HOME"] = runtimeHome
	settings.Env["AGENTAPI_WORKDIR"] = envPath("AGENTAPI_WORKDIR", filepath.Dir(workdirRepoPath))
	settings.Env["AGENTAPI_CLONE_DIR"] = workdirRepoPath
	settings.Env["AGENTAPI_PORT"] = envPath("AGENTAPI_PORT", "8080")
	if settings.Session.AgentType == "pi" {
		settings.Env["PI_ACP_PI_COMMAND"] = "pi"
	}
	if binaryPath := strings.TrimSpace(os.Getenv("CCPLANT_BINARY_PATH")); binaryPath != "" {
		settings.Env["CCPLANT_BINARY_PATH"] = binaryPath
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		if strings.Contains(settings.Env[key], "127.0.0.1:18081") {
			delete(settings.Env, key)
		}
	}
	// These paths are generated by the Kubernetes SCIA sidecar and do not exist
	// on a native host. Leaving one behind breaks Codex/Node TLS initialization.
	for _, key := range []string{
		"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS",
	} {
		value := settings.Env[key]
		if strings.HasPrefix(value, "/etc/scia/") || strings.HasPrefix(value, "/tmp/scia-") {
			delete(settings.Env, key)
		}
	}
	delete(settings.Env, "AGENTAPI_SCIA_PROXY_URL")
	delete(settings.Env, "AGENTAPI_SCIA_SESSION_SIDECAR_ENABLED")
	settings.OtelCollector = nil
	settings.Sandbox = nil
}

// runProvision executes the full provisioning sequence and then supervises
// the agentapi subprocess.
//
// Sequence:
//  1. Run sessionsettings.SetupSettings() from the received in-memory settings
//  2. Restore managed files
//  3. Prepare the process-only session environment
//  4. Expose managed instructions and MCP servers to agents
//  5. cd into the cloned repo if present
//  6. Start agentapi (or an ACP bridge) as a subprocess
//  7. Wait for agentapi to become ready
//  8. Send the initial message if specified in settings
//  9. Set status to "ready"; supervise the subprocess
func (s *Server) runProvision(parent context.Context, settings *sessionsettings.SessionSettings) {
	s.runProvisionWithConversation(parent, settings, false)
}

func (s *Server) runProvisionWithConversation(parent context.Context, settings *sessionsettings.SessionSettings, unprompted bool) {
	markerPath := sessionRestoreMarkerPath(settings.Session.ID)
	abortedMarkerPath := sessionProvisionAbortedMarkerPath(settings.Session.ID)
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	s.agentCancel = cancel
	s.activeSettings = settings
	s.restartID = settings.RestartID
	s.provisionDone = make(chan struct{})
	provisionDone := s.provisionDone
	s.agentExited = make(chan struct{})
	exited := s.agentExited
	s.processExited = false
	s.status, s.message, s.errorCode = StatusProvisioning, "", ""
	s.mu.Unlock()
	defer close(provisionDone)
	processStarted := false
	restoreMarked := false
	protectVolume := protectedConversationVolume(settings)
	defer func() {
		if !processStarted {
			cancel()
			close(exited)
		}
		if (!processStarted || protectVolume) && !restoreMarked && !settings.RestartInPlace && !settings.Paused {
			if err := os.WriteFile(abortedMarkerPath, []byte(time.Now().UTC().Format(time.RFC3339Nano)), 0o600); err != nil {
				log.Printf("[PROVISIONER] Failed to record aborted provisioning for session %s: %v", settings.Session.ID, err)
			}
		}
	}()

	// Keep the parent credential inside the provisioner. Agent processes never
	// receive AGENTAPI_KEY.
	if settings.Env == nil {
		settings.Env = make(map[string]string)
	}
	githubCredentialsConfigured := s.configureCLIBrokerForSession(settings)
	delete(settings.Env, "AGENTAPI_KEY")
	settings.BrokerIdentity = ""
	settings.Env["AGENTAPI_PROXY_ENDPOINT"] = "unix:///tmp/ccplant/provisioner.sock"
	if s.nativeControl != nil {
		settings.Env["AGENTAPI_PROXY_ENDPOINT"] = "unix://" + s.socketPath
	}
	s.configureAgentGitHubBrokerEnv(settings.Env, githubCredentialsConfigured, os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT"))
	for _, path := range []string{markerPath, abortedMarkerPath} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			s.setStatus(StatusError, fmt.Sprintf("failed to reset session restore marker: %v", err))
			return
		}
	}
	if settings.Paused {
		s.setStatus(Status("paused"), "")
		return
	}
	normalizeNativeSettings(settings)
	injectUsageReportingHook(settings)
	startedAt := time.Now()
	s.setPhase("provision:start")
	log.Printf("[PROVISIONER] Starting provisioning for session %s", settings.Session.ID)
	defer func() {
		if ctx.Err() != nil {
			status, msg, phase, elapsed := s.snapshot()
			log.Printf("[PROVISIONER] Provisioning stopped because context was cancelled (session=%s, status=%s, message=%q, phase=%q, phase_elapsed=%s, total_elapsed=%s, err=%v)", settings.Session.ID, status, msg, phase, elapsed.Round(time.Millisecond), time.Since(startedAt).Round(time.Millisecond), ctx.Err())
		}
	}()

	// Confirm the generation with the parent before setup or agent execution.
	// A delayed Pod whose allocation was requeued must never run the old prompt.
	if err := s.confirmRuntimeStart(ctx, settings.ParentRuntime); err != nil {
		s.setStatus(StatusError, fmt.Sprintf("runtime start rejected: %v", err))
		return
	}

	// A claimed stock Pod may still expose the previous revision of its
	// projected Secret briefly after the manager updates settings.yaml. Never
	// start an agent while that stale file still contains the bootstrap key.
	s.setPhase("provision:wait-mounted-settings")
	if err := waitForMountedSettingsSanitized(ctx, s.settingsFile, mountedSettingsSanitizeTimeout); err != nil {
		s.setStatus(StatusError, "mounted session settings were not sanitized: "+err.Error())
		return
	}

	// Enforce the concrete network policy before setup, pre-scripts, registry
	// login, or any user-controlled process can make an outbound connection.
	// Kubernetes sessions fail closed when the network-filter is unavailable.
	s.setPhase("provision:apply-network-policy")
	if err := configureNetworkFilterPolicy(ctx, settings.Sandbox); err != nil {
		s.setStatus(StatusError, "failed to enforce network sandbox: "+err.Error())
		return
	}

	// ── Step 1.5: write webhook payload file ─────────────────────────────────
	// The session manager sends the payload in the provision request. Write it
	// to the well-known path inside the session instead of relying on a
	// ConfigMap/Secret volume that an external manager may be unable to mount.
	s.setPhase("provision:write-webhook-payload")
	if settings.WebhookPayload != "" {
		writeWebhookPayloadFile(settings.WebhookPayload)
	}

	// ── Step 2: run setup ─────────────────────────────────────────────────────
	compileOpts := sessionsettings.DefaultCompileOptions()
	managedStorage := true
	if err := s.restoreObjectStoragesMatching(ctx, settings, &managedStorage); err != nil {
		s.setStatus(StatusError, "failed to restore managed session state: "+err.Error())
		return
	}

	restoreSource := settings.Session.ResumeFrom
	restoreRequired := restoreSource != "" || settings.Restart
	resumeVolume := false
	agentCWD := workdirRepoPath
	restoredConnectionState := false
	restoreCompleted := true
	if restoreSource == "" && shouldImplicitlyRestoreSessionState(settings) {
		// Pod replacement keeps the proxy session ID. Use that stable ID as the
		// implicit snapshot key so restart recovery needs no API parameter.
		restoreSource = settings.Session.ID
	}
	settings.WorkspaceKept = restoreSource != "" && workspaceAlreadyRestored(restoreSource)

	opts := sessionsettings.SetupOptions{
		CompileOptions:            compileOpts,
		PEMOutputPath:             isolatedRuntimePath("github-app/app.pem", "/tmp/github-app/app.pem"),
		NotificationSubscriptions: nativeRuntimePath("notification-subscriptions-source", "/notification-subscriptions-source"),
		NotificationsDir:          filepath.Join(runtimeHome, "notifications"),
		RegisterMarketplaces:      true,
	}
	s.setPhase("provision:session-setup")
	log.Printf("[PROVISIONER] Running session setup")
	if err := sessionsettings.SetupSettings(settings, opts); err != nil {
		s.setStatus(StatusError, fmt.Sprintf("setup failed: %v", err))
		return
	}
	log.Printf("[PROVISIONER] Session setup complete")
	if restoreSource != "" && !settings.RestartInPlace {
		s.setPhase("provision:restore-session-state")
		// A missing marker in the archive must not reuse one left on disk.
		if err := os.Remove(filepath.Join(runtimeHome, ".session", "model-connection.json")); err != nil && !os.IsNotExist(err) {
			s.setStatus(StatusError, "failed to prepare restored connection identity")
			return
		}
		restoreCWD := sessionRestoreDirectory(restoreSource, workdirRepoPath, settings.Repository != nil && strings.TrimSpace(settings.Repository.FullName) != "")
		found, err := s.restoreSessionState(ctx, restoreSource, restoreCWD, settings.WorkspaceKept, settings.ParentRuntime)
		// A replacement pod may have an explicit ResumeFrom or may infer it
		// from the public session ID. Never substitute a live thread for a
		// missing template, an unreadable archive, or another session.
		if err == nil && protectVolume && restoreSource == settings.Session.ID && settings.WorkspaceKept {
			resumeVolume, unprompted, err = volumeConversationState(restoreCWD, settings, found)
		}
		if ignoreStartupRestoreFailure(settings, err, found, restoreRequired) {
			log.Printf("[PROVISIONER] Session state restore failed while auto-suspend is enabled; continuing with fresh state: %v", sessionRestoreFailure(err, found, restoreSource))
			restoreRequired = false
		} else if errors.Is(err, errSessionStateBackendUnavailable) && !settings.Restart && !protectVolume {
			restoreCompleted = false
			log.Printf("[PROVISIONER] Session state restore skipped; continuing without persisted state: %v", err)
		} else if err != nil {
			s.setStatus(StatusError, fmt.Sprintf("session state restore failed: %v", err))
			return
		} else if !found && restoreRequired && !resumeVolume {
			s.setStatus(StatusError, fmt.Sprintf("session state restore failed: snapshot %s was not found", restoreSource))
			return
		} else if found || resumeVolume {
			// A snapshot can contain a repo/ directory even without a configured
			// repository. Start beside the restored .acp-session-id in that case.
			agentCWD = restoreCWD
			restoredConnectionState = found
			log.Printf("[PROVISIONER] Restored persisted ACP state for proxy session %s from %s", settings.Session.ID, restoreSource)
		}
		if restoreCompleted {
			if err := recordWorkspaceRestored(restoreSource); err != nil {
				s.setStatus(StatusError, fmt.Sprintf("failed to record workspace restore: %v", err))
				return
			}
		}
	}
	markRestored := func() bool {
		if err := os.WriteFile(markerPath, []byte(time.Now().UTC().Format(time.RFC3339Nano)), 0o600); err != nil {
			s.setStatus(StatusError, fmt.Sprintf("failed to record session restore completion: %v", err))
			return false
		}
		restoreMarked = true
		return true
	}
	// A volume restore is not complete until the adapter accepts the saved
	// conversation. Do not let a failed launch overwrite the recovery point.
	if restoreCompleted && !protectVolume && !markRestored() {
		return
	}

	if settings.Restart {
		// Remove obsolete managed files before regenerating config at those paths.
		for _, path := range settings.RemoveFiles {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				s.setStatus(StatusError, "failed to remove obsolete managed file")
				return
			}
		}
		settings.RemoveFiles = nil
		if err := cleanRestartFiles(settings, compileOpts.OutputDir); err != nil {
			s.setStatus(StatusError, "failed to remove obsolete settings")
			return
		}
		if err := sessionsettings.CompileSettings(settings, compileOpts); err != nil {
			s.setStatus(StatusError, "failed to apply restart settings")
			return
		}
	}
	// ── Step 2.3: docker login for DinD registries ───────────────────────────
	s.setPhase("provision:post-setup")
	if settings.Docker != nil && settings.Docker.Enabled {
		s.agentWorkers.Add(1)
		go func() { defer s.agentWorkers.Done(); s.runDockerLogins(ctx, settings.Docker) }()
	}

	// ── Step 2.5: restore managed files from provision payload ───────────────
	// Files are embedded in SessionSettings.Files by the proxy at session creation
	// time (read from agentapi-agent-files-{userID} Secret).
	// Write each file to its path so agents can use them immediately.
	if len(settings.Files) > 0 {
		if err := writeFiles(settings.Files); err != nil {
			if settings.Restart {
				s.setStatus(StatusError, "failed to apply managed files")
				return
			}
			log.Printf("[PROVISIONER] Warning: failed to write managed files: %v", err)
		}
		if err := restoreAntigravityAuthBundle(settings.Files); err != nil {
			if settings.Restart {
				s.setStatus(StatusError, "failed to restore Antigravity authentication")
				return
			}
			log.Printf("[PROVISIONER] Warning: failed to restore Antigravity authentication: %v", err)
		}
		// Re-apply compiled hooks into settings.json in case a managed settings.json
		// overwrote the hooks that were generated during the compile step above.
		// This preserves user customisations while ensuring oneshot/managed
		// hooks injected by the proxy are always present.
		if settings.Claude.SettingsJSON != nil {
			claudeSettingsPath := filepath.Join(compileOpts.OutputDir, ".claude", "settings.json")
			if err := mergeHooksIntoSettingsFile(claudeSettingsPath, settings.Claude.SettingsJSON); err != nil {
				log.Printf("[PROVISIONER] Warning: failed to re-apply hooks to settings.json: %v", err)
			}
		}
	} else if settings.Credentials != "" {
		// Backward compat: old sessions only have Credentials (= ~/.codex/auth.json).
		if err := writeCredentials(settings.Credentials); err != nil {
			log.Printf("[PROVISIONER] Warning: failed to write credentials (legacy): %v", err)
		} else {
			log.Printf("[PROVISIONER] Restored credentials to ~/.codex/auth.json (legacy)")
		}
	}
	// A managed .gitconfig may have been restored after SetupSettings installed
	// the session-scoped helper. Reapply the broker configuration so Git retains
	// the user's other settings while credentials still flow through provisioner.
	if err := sessionsettings.ConfigureGitHubTokenBroker(settings); err != nil {
		s.setStatus(StatusError, fmt.Sprintf("failed to restore GitHub credential broker configuration: %v", err))
		return
	}
	managedStorage = false
	if err := s.restoreObjectStoragesMatching(ctx, settings, &managedStorage); err != nil {
		s.setStatus(StatusError, "failed to restore persistent storage: "+err.Error())
		return
	}

	if err := prepareConnectionIdentity(settings, compileOpts.OutputDir, restoreRequired || restoredConnectionState, resumeVolume && !restoredConnectionState); err != nil {
		s.setStatus(StatusError, err.Error())
		return
	}
	if err := cleanModelConnectionFiles(settings, compileOpts.OutputDir); err != nil {
		s.setStatus(StatusError, "failed to prepare connection files: "+err.Error())
		return
	}

	// ── Step 2.7: write managed Codex requirements ─────────────────────────
	// Codex only auto-trusts hooks from the managed requirements layer.  The
	// user-layer ~/.codex/hooks.json is still generated for visibility, but
	// /etc/codex/requirements.toml is what makes hooks run without approval.
	if err := writeCodexRequirements(settings.Codex.HooksJSON); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write Codex managed requirements: %v", err)
	}

	// Step 3: prepare the process-only session environment.
	s.setPhase("provision:load-env")
	envMap := cloneEnvironment(settings.Env)
	if settings.Session.AgentType == "antigravity" && managedFilePresent(settings.Files, sessionsettings.FileTypeGoogleADC) {
		envMap["AGY_ADC_AUTH"] = "true"
	}
	log.Printf("[PROVISIONER] Prepared %d in-memory env vars", len(envMap))
	prepareSciaCABundle(ctx, envMap)
	stopEndpoint, err := prepareModelEndpoint(settings, compileOpts.OutputDir, envMap)
	if err != nil {
		s.setStatus(StatusError, err.Error())
		return
	}
	defer stopEndpoint()

	// ── Step 4: expose managed instructions and MCP servers to agents ──────
	s.setPhase("provision:write-agent-files")
	if err := writePiAgentInstructions(claudeMDPath, piAgentInstructionsPath); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write Pi AGENTS.md: %v", err)
	}
	if err := writePiSettings(piSettingsPath, piMCPServers(settings)); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write Pi settings: %v", err)
	}
	if err := copyAgentInstructions(claudeMDPath, antigravityAgentInstructionsPath, "Antigravity"); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write Antigravity AGENTS.md: %v", err)
	}
	if err := writeAntigravityMCPConfig(antigravityMCPConfigPath, piMCPServers(settings)); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write Antigravity MCP config: %v", err)
	}

	// ── Step 5: cd into cloned repo ───────────────────────────────────────────
	s.setPhase("provision:chdir")
	if _, err := os.Stat(agentCWD); err == nil {
		log.Printf("[PROVISIONER] Changing to session directory %s", agentCWD)
		if err := os.Chdir(agentCWD); err != nil {
			log.Printf("[PROVISIONER] Warning: failed to chdir to %s: %v", agentCWD, err)
		}
	}
	if os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT") != "" {
		if cwd, err := os.Getwd(); err == nil {
			if err := trustNativeWorkspace(filepath.Join(runtimeHome, ".claude.json"), cwd); err != nil {
				log.Printf("[PROVISIONER] Warning: failed to mark native workspace trusted: %v", err)
			}
		}
	}
	if cwd, err := os.Getwd(); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to resolve Antigravity workspace: %v", err)
	} else if err := writeAntigravitySettings(antigravitySettingsPath, cwd); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write Antigravity settings: %v", err)
	}

	// ── Step 5.5: run pre-script ─────────────────────────────────────────────
	// Executes the optional shell pre-script before starting the agent.
	// Pre-scripts are used for setup tasks such as pre-fetching npm packages.
	// Failure is non-fatal: a warning is logged and provisioning continues.
	if settings.Startup.PreScript != "" && !settings.Restart {
		s.setPhase("provision:pre-script")
		log.Printf("[PROVISIONER] Running pre-script")
		if err := s.runPreScript(ctx, settings.Startup.PreScript, envMap); err != nil {
			log.Printf("[PROVISIONER] Warning: pre-script failed (continuing): %v", err)
		} else {
			log.Printf("[PROVISIONER] Pre-script complete")
		}
	}

	// ── Step 6: start otelcol subprocess if in-process mode ──────────────────
	// Must be started before agentapi so metrics scraping begins as soon as
	// Claude Code starts emitting metrics on its prometheus port.
	if settings.OtelCollector != nil && settings.OtelCollector.Enabled {
		s.agentWorkers.Add(1)
		go func() { defer s.agentWorkers.Done(); s.runOtelcol(ctx, settings.OtelCollector) }()
	}

	// ── Step 7: build and start the agent subprocess ──────────────────────────
	s.setPhase("provision:start-agent")
	if s.socketPath != "" {
		if err := installSlackPostingSkill(runtimeHome, settings.Session.AgentType); err != nil {
			log.Printf("[PROVISIONER] Warning: failed to install embedded Slack posting skill: %v", err)
		}
	}
	agentSocket := localAgentSocketPath()
	envMap["AGENTAPI_LOCAL_SOCKET"] = agentSocket
	if !usesACPUnixSocket(settings.Session.AgentType) {
		s.setStatus(StatusError, fmt.Sprintf("agent type %q does not support the required Unix-only AgentAPI transport", settings.Session.AgentType))
		return
	}
	agentCmd, agentArgs := s.buildAgentCommand(settings, envMap)
	agentEnv := sessionProcessEnvironment(os.Environ(), settings.UnsetEnv, envMap)
	if parentID, err := ensureHerdrNotificationBridge(ctx, agentEnv, settings.Session.AgentType, agentSocket); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to start herdr notification bridge: %v", err)
	} else {
		agentEnv = mergeEnv(agentEnv, map[string]string{"HC_TERMINAL_ID": parentID})
		log.Printf("[PROVISIONER] Herdr notifications will be delivered through parent terminal %s", parentID)
	}
	if !unprompted && (resumeVolume || shouldRequireConversationResume(settings)) {
		agentArgs = append([]string{agentArgs[0], "--require-resume"}, agentArgs[1:]...)
	}
	if settings.Startup.CommandWrapperTemplate != "" {
		rendered, err := sessionsettings.RenderCommandWrapper(
			settings.Startup.CommandWrapperTemplate,
			append([]string{agentCmd}, agentArgs...),
		)
		if err != nil {
			s.setStatus(StatusError, fmt.Sprintf("failed to render command wrapper: %v", err))
			return
		}
		agentCmd = "/bin/sh"
		agentArgs = []string{"-c", rendered}
		log.Printf("[PROVISIONER] Starting agent through session profile command wrapper")
	} else {
		log.Printf("[PROVISIONER] Starting agent: %s %v", agentCmd, agentArgs)
	}

	cmd := exec.CommandContext(ctx, agentCmd, agentArgs...)
	nativeRoot := strings.TrimSpace(os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT"))
	if nativeRoot == "" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	} else {
		// Keep the native agent in the provisioner's group so the manager can
		// reap both even after a daemon restart.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	}
	cmd.WaitDelay = 10 * time.Second
	cmd.Env = agentEnv
	cmd.Stdout = os.Stdout
	var agentStderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(os.Stderr, &agentStderr)

	start := cmd.Start
	if nativeRoot != "" {
		if s.nativeFence != nil {
			start = func() error { return s.startIsolatedAgent(ctx, cmd) }
		} else {
			start = func() error { return nativeexecution.Start(nativeRoot, cmd.Start) }
		}
	}
	if err := start(); err != nil {
		s.setStatus(StatusError, fmt.Sprintf("failed to start agent: %v", err))
		return
	}
	log.Printf("[PROVISIONER] Agent process started (pid %d)", cmd.Process.Pid)
	processStarted = true
	agentDone := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		s.recordAgentExit(err)
		agentDone <- err
		if nativeRoot == "" {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		close(exited)
	}()

	// ── Step 8: wait for agentapi to be ready ─────────────────────────────────
	s.setPhase("provision:wait-agentapi-ready")
	agentapiURL := "http://unix"

	log.Printf("[PROVISIONER] Waiting for agentapi to be ready at unix:%s", agentSocket)
	readinessCtx, cancelReadiness := context.WithCancel(ctx)
	readyResult := make(chan error, 1)
	go func() {
		readyResult <- waitForAgentAPIWithClient(readinessCtx, unixSocketHTTPClient(agentSocket), agentapiURL, 120)
	}()
	var readinessErr error
	select {
	case readinessErr = <-readyResult:
		cancelReadiness()
	case processErr := <-agentDone:
		cancelReadiness()
		if classifyProvisionError(agentStderr.String()) == codexAuthRequiredErrorCode {
			s.setStatus(StatusError, "Codex authentication required")
		} else {
			s.setStatus(StatusError, fmt.Sprintf("agent process exited before becoming ready: %v", processErr))
		}
		return
	}
	if readinessErr != nil {
		_ = cmd.Process.Kill()
		<-agentDone
		if classifyProvisionError(agentStderr.String()) == codexAuthRequiredErrorCode {
			s.setStatus(StatusError, "Codex authentication required")
		} else {
			s.setStatus(StatusError, fmt.Sprintf("agentapi not ready: %v", readinessErr))
		}
		return
	}
	log.Printf("[PROVISIONER] agentapi is ready")
	if restoreCompleted && protectVolume && !markRestored() {
		cancel()
		<-agentDone
		return
	}

	// ── Step 9: send initial message ─────────────────────────────────────────
	// Never replay a potentially side-effecting initial prompt on volume
	// recovery, even if the old pod died before writing its sent marker.
	if settings.InitialMessage != "" && !settings.Restart && !resumeVolume {
		s.setPhase("provision:send-initial-message")
		log.Printf("[PROVISIONER] Sending initial message")
		agentType := settings.Session.AgentType
		waitSec := 2
		if v := os.Getenv("INITIAL_MESSAGE_WAIT_SECOND"); v != "" {
			if _, err := fmt.Sscanf(v, "%d", &waitSec); err != nil {
				log.Printf("[PROVISIONER] Warning: invalid INITIAL_MESSAGE_WAIT_SECOND=%q: %v", v, err)
			}
		}
		sendInitialMessage(ctx, agentapiURL, settings.InitialMessage, agentType, waitSec, strings.TrimSpace(settings.Session.ResumeFrom) != "", initialMessageMarkerPath(runtimeHome, settings.Session.ID))
	}

	// ── Step 10: mark ready and supervise ────────────────────────────────────
	if !s.publishAgentReady(ctx) {
		cancel()
		s.setStatus(StatusError, "agent process stopped before ready")
		return
	}
	// Private Darwin sessions are ephemeral and have no suspend endpoint.
	if s.nativeControl == nil {
		s.agentWorkers.Add(1)
		go func() {
			defer s.agentWorkers.Done()
			retryScheduleSessionSuspendFromReady(ctx, settings.Session.ID, readySuspendRetryInitial, readySuspendRetryMax)
		}()
	}

	// ── Step 11: launch acp-posts subprocess if SlackParams provided ─────────
	if settings.SlackParams != nil && settings.SlackParams.Channel != "" {
		s.agentWorkers.Add(1)
		go func() {
			defer s.agentWorkers.Done()
			s.runAcpPosts(ctx, settings.SlackParams, settings.Session.AgentType)
		}()
	}

	// ── Step 12: start files sync goroutine ───────────────────────────────────
	// Syncs managedFilePaths through the authenticated session control API.
	// Runs in-process instead of as a sidecar so that UserID is always set
	// (stock pool pods have empty UserID at pod creation time).
	s.agentWorkers.Add(1)
	go func() {
		defer s.agentWorkers.Done()
		s.runFilesSync(ctx, settings)
	}()
	s.runStorageSync(ctx, settings)

}

// recordAgentExit finishes reporting before agentExited closes. Restart drains
// that channel before it installs the next generation.
func (s *Server) recordAgentExit(err error) {
	s.processMu.Lock()
	defer s.processMu.Unlock()
	s.mu.Lock()
	s.processExited = true
	if s.status != StatusReady {
		s.mu.Unlock()
		return
	}
	message := "agent process exited with code 0"
	if err != nil {
		message = fmt.Sprintf("agent process exited: %v", err)
	}
	s.setStatusLocked(StatusError, message)
}

func (s *Server) publishAgentReady(ctx context.Context) bool {
	s.processMu.Lock()
	defer s.processMu.Unlock()
	s.mu.Lock()
	if s.processExited || ctx.Err() != nil || s.status != StatusProvisioning {
		s.mu.Unlock()
		return false
	}
	s.phase = "provision:ready"
	s.phaseTime = time.Now()
	s.setStatusLocked(StatusReady, "")
	return true
}

func (s *Server) configureAgentGitHubBrokerEnv(env map[string]string, credentialsConfigured bool, nativeSessionRoot string) {
	if !credentialsConfigured {
		return
	}
	socket := "/tmp/ccplant/provisioner.sock"
	if strings.TrimSpace(nativeSessionRoot) != "" {
		if runtime.GOOS != "linux" || s.nativeFence == nil || s.socketPath == "" {
			return
		}
		socket = s.socketPath
	}
	env["AGENTAPI_GITHUB_BROKER_SOCKET"] = socket
	delete(env, "AGENTAPI_GITHUB_BROKER_URL")
	delete(env, "AGENTAPI_GITHUB_BROKER_TOKEN")
	delete(env, "GITHUB_TOKEN")
}

func (s *Server) configureCLIBrokerForSession(settings *sessionsettings.SessionSettings) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.brokerKey = settings.BrokerCredential()
	s.brokerSessionID = settings.Session.ID
	s.githubToken = settings.Env["GITHUB_TOKEN"]
	s.githubBrokerURL = settings.Env["AGENTAPI_GITHUB_BROKER_URL"]
	s.githubBrokerToken = settings.Env["AGENTAPI_GITHUB_BROKER_TOKEN"]
	policy, err := agentpolicy.Parse(settings.PolicyYAML)
	if err != nil {
		log.Printf("[PROVISIONER] Refusing invalid agent policy: %v", err)
		policy = agentpolicy.DenyAll()
	}
	s.brokerPolicy = policy
	s.brokerAuthorizedTeamIDs = append([]string(nil), settings.AuthorizedTeamIDs...)
	s.brokerControlToken = settings.AuthorizedTeamCapabilityToken
	if s.brokerControlToken == "" && len(s.brokerAuthorizedTeamIDs) == 0 {
		// Backward compatibility for settings created before the parent-signed
		// broker capability was introduced. The legacy token may only clear
		// ambient team scope; it cannot authorize any team.
		s.brokerControlToken = os.Getenv("SESSION_CONTROL_TOKEN")
	}
	if endpoint := strings.TrimSpace(settings.Env["AGENTAPI_PROXY_ENDPOINT"]); endpoint != "" && !strings.HasPrefix(endpoint, "unix:") && !strings.HasPrefix(endpoint, "http+unix:") {
		s.brokerURL = strings.TrimRight(endpoint, "/")
	}
	return s.githubToken != "" || (s.githubBrokerURL != "" && s.githubBrokerToken != "")
}

func waitForMountedSettingsSanitized(ctx context.Context, path string, timeout time.Duration) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err == nil {
			mounted, parseErr := sessionsettings.LoadSettingsFromBytes(data)
			if parseErr == nil {
				if _, present := mounted.Env["AGENTAPI_KEY"]; !present && mounted.BrokerIdentity == "" {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for %s to drop bootstrap credentials", path)
		case <-ticker.C:
		}
	}
}

func usesACPUnixSocket(agentType string) bool {
	switch agentType {
	case "claude-acp", "codex-acp", "pi", "cursor", "antigravity":
		return true
	default:
		return false
	}
}

func shouldImplicitlyRestoreSessionState(settings *sessionsettings.SessionSettings) bool {
	return settings != nil && settings.Session.PersistenceEnabled && strings.TrimSpace(os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT")) == ""
}

func protectedConversationVolume(settings *sessionsettings.SessionSettings) bool {
	return settings != nil && (settings.Session.AgentType == "claude-acp" || settings.Session.AgentType == "codex-acp") &&
		strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH")) != ""
}

// An empty Codex shutdown checkpoint still requires connection checks and
// initial-message suppression. Only the requirement to load a rollout differs.
func volumeConversationState(cwd string, settings *sessionsettings.SessionSettings, restored bool) (resume, unprompted bool, err error) {
	agentType := settings.Session.AgentType
	volume := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH"))
	unprompted = !settings.Restart && agentType == "codex-acp" && sessionstate.UnpromptedCodex(volume, runtimeHome, cwd)
	if restored || unprompted {
		return true, unprompted, nil
	}
	// Before the first checkpoint both the ID and transcript can survive on
	// the PVC. An ID alone does not establish that a rollout exists.
	id, err := sessionstate.ReadSessionID(cwd)
	if err != nil || id == "" {
		return false, false, err
	}
	resume, err = sessionstate.HasTranscript(runtimeHome, agentType, id)
	return resume, false, err
}

func ignoreStartupRestoreFailure(settings *sessionsettings.SessionSettings, restoreErr error, found, required bool) bool {
	if settings == nil || settings.Restart || protectedConversationVolume(settings) || settings.Session.AutoSuspendEnabled == nil || !*settings.Session.AutoSuspendEnabled {
		return false
	}
	if restoreErr == nil && (found || !required) {
		return false
	}
	// A failed startup restore becomes a fresh conversation when auto-suspend is
	// enabled. Clear the explicit source so the ACP bridge does not fail again
	// under --require-resume after provisioning deliberately accepted the loss.
	settings.Session.ResumeFrom = ""
	return true
}

func sessionRestoreFailure(restoreErr error, found bool, source string) error {
	if restoreErr != nil {
		return restoreErr
	}
	if !found {
		return fmt.Errorf("snapshot %s was not found", source)
	}
	return nil
}

func shouldRequireConversationResume(settings *sessionsettings.SessionSettings) bool {
	return settings != nil && (settings.Restart || strings.TrimSpace(settings.Session.ResumeFrom) != "")
}

func injectUsageReportingHook(settings *sessionsettings.SessionSettings) {
	if settings == nil || !settings.UsageReportingEnabled {
		return
	}
	agentType := settings.Session.AgentType
	command := fmt.Sprintf("%s client report-usage --agent-type %s >> /tmp/usage-report.log 2>&1", proxybinary.ShellReference(), shellQuote(agentType))
	hook := map[string]interface{}{"hooks": []interface{}{map[string]interface{}{"type": "command", "command": command, "timeout": 15}}}
	appendStop := func(root map[string]interface{}) map[string]interface{} {
		if root == nil {
			root = map[string]interface{}{}
		}
		hooks, _ := root["hooks"].(map[string]interface{})
		if hooks == nil {
			hooks = map[string]interface{}{}
		}
		// Usage must run before destructive oneshot hooks remove the session.
		hooks["Stop"] = append([]interface{}{hook}, asInterfaceSlice(hooks["Stop"])...)
		root["hooks"] = hooks
		return root
	}
	settings.Claude.SettingsJSON = appendStop(settings.Claude.SettingsJSON)
	settings.Codex.HooksJSON = appendStop(settings.Codex.HooksJSON)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func sessionRestoreDirectory(source, repo string, hasRepository bool) string {
	if hasRepository {
		return repo
	}
	if info, err := os.Lstat(repo); err == nil && info.IsDir() {
		if strings.HasPrefix(source, "tpl_") {
			return repo
		}
		// Sessions without a configured repository may still have started
		// inside repo/. Resume beside the live marker if the root has none.
		if os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH") != "" {
			_, rootErr := os.Lstat(filepath.Join(filepath.Dir(repo), ".acp-session-id"))
			marker, err := os.Lstat(filepath.Join(repo, ".acp-session-id"))
			if os.IsNotExist(rootErr) && err == nil && marker.Mode().IsRegular() {
				return repo
			}
		}
	}
	return filepath.Dir(repo)
}

func (s *Server) restoreSessionState(ctx context.Context, sourceID, cwd string, keepWorkspace bool, runtime ...*sessionsettings.ParentRuntimeConfig) (bool, error) {
	unpack := sessionstate.Unpack
	if keepWorkspace {
		unpack = sessionstate.UnpackMissing
	}
	if volumePath := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH")); volumePath != "" {
		if _, err := sessionstate.TryRemoveStaleVolumeTemps(filepath.Dir(volumePath)); err != nil {
			log.Printf("[PROVISIONER] Failed to remove stale session state temporary archives: %v", err)
		}
		archive, err := os.Open(volumePath)
		if os.IsNotExist(err) {
			// A template starts with a fresh PVC, so its portable snapshot must
			// be fetched from the execution plane's template store. Ordinary
			// volume-backed resumes remain entirely local.
			if !strings.HasPrefix(sourceID, "tpl_") {
				return false, nil
			}
		} else if err != nil {
			return false, err
		} else {
			defer func() { _ = archive.Close() }()
			if keepWorkspace {
				err = sessionstate.UnpackVolume(archive, runtimeHome, cwd)
			} else {
				err = unpack(archive, runtimeHome, cwd)
			}
			if err != nil {
				return false, err
			}
			return true, nil
		}
	}
	proxy := strings.TrimRight(os.Getenv("SESSION_STATE_PROXY_URL"), "/")
	if proxy == "" {
		proxy = strings.TrimRight(os.Getenv("PROVISIONER_PROXY_URL"), "/")
	}
	token := os.Getenv("PROVISIONER_TOKEN")
	if proxy == "" || token == "" {
		return false, fmt.Errorf("provisioner proxy credentials are missing")
	}
	statePathID := sourceID
	stateQuery := ""
	if strings.HasPrefix(sourceID, "tpl_") {
		statePathID = sessionControlSessionID()
		if statePathID == "" {
			return false, fmt.Errorf("AGENTAPI_SESSION_ID is required to restore a template snapshot")
		}
		stateQuery = "?snapshot_id=" + url.QueryEscape(sourceID)
	}
	restoreCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	directReq, directErr := http.NewRequestWithContext(restoreCtx, http.MethodGet, proxy+"/internal/session-state/"+url.PathEscape(statePathID)+"/download-url"+stateQuery, nil)
	direct := stateQuery != "" && len(runtime) > 0 && runtime[0] != nil && runtime[0].Enabled
	if !direct && directErr == nil {
		directReq.Header.Set("Authorization", "Bearer "+token)
		directResp, err := s.httpClient.Do(directReq)
		if err != nil {
			return false, errSessionStateBackendUnavailable
		}
		if directResp.StatusCode == http.StatusOK {
			var signed struct {
				URL string `json:"url"`
			}
			decodeErr := json.NewDecoder(io.LimitReader(directResp.Body, 64<<10)).Decode(&signed)
			_ = directResp.Body.Close()
			if decodeErr != nil || signed.URL == "" {
				return false, fmt.Errorf("invalid direct restore response")
			}
			objectReq, reqErr := http.NewRequestWithContext(restoreCtx, http.MethodGet, signed.URL, nil)
			if reqErr != nil {
				return false, reqErr
			}
			objectResp, reqErr := sessionStateObjectClient(signed.URL).Do(objectReq)
			if reqErr != nil {
				return false, errSessionStateBackendUnavailable
			}
			defer func() { _ = objectResp.Body.Close() }()
			if objectResp.StatusCode == http.StatusNotFound {
				return false, nil
			}
			if objectResp.StatusCode != http.StatusOK {
				return false, errSessionStateBackendUnavailable
			}
			if err := unpack(objectResp.Body, runtimeHome, cwd); err != nil {
				return false, err
			}
			return true, nil
		}
		_ = directResp.Body.Close()
		if directResp.StatusCode == http.StatusNotFound {
			return false, nil
		}
		if directResp.StatusCode == http.StatusServiceUnavailable {
			return false, errSessionStateBackendUnavailable
		}
		if directResp.StatusCode != http.StatusNotImplemented {
			return false, fmt.Errorf("direct restore endpoint returned HTTP %d", directResp.StatusCode)
		}
	}
	target := proxy + "/internal/session-state/" + url.PathEscape(statePathID) + stateQuery
	if direct {
		var e error
		target, e = runtime[0].PersistenceURL(sourceID)
		if e != nil {
			return false, e
		}
		token = runtime[0].Token
	}
	req, err := http.NewRequestWithContext(restoreCtx, http.MethodGet, target, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := *s.httpClient
	if direct {
		client.CheckRedirect = denyPersistenceRedirect
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return false, errSessionStateBackendUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return false, fmt.Errorf("backend returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if err := unpack(resp.Body, runtimeHome, cwd); err != nil {
		return false, err
	}
	return true, nil
}

func sessionStateObjectClient(rawURL string) *http.Client {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return http.DefaultClient
	}
	hostname := parsed.Hostname()
	if strings.Contains(hostname, ".") && !strings.HasSuffix(hostname, ".svc") && !strings.HasSuffix(hostname, ".cluster.local") {
		return http.DefaultClient
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultClient
	}
	direct := transport.Clone()
	direct.Proxy = nil
	return &http.Client{Transport: direct}
}

func trustNativeWorkspace(configPath, workspace string) error {
	data, err := os.ReadFile(configPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	config := make(map[string]interface{})
	if len(data) > 0 {
		if err := json.Unmarshal(data, &config); err != nil {
			return err
		}
	}
	projects, _ := config["projects"].(map[string]interface{})
	if projects == nil {
		projects = make(map[string]interface{})
	}
	project, _ := projects[workspace].(map[string]interface{})
	if project == nil {
		project = make(map[string]interface{})
	}
	project["hasTrustDialogAccepted"] = true
	project["hasCompletedProjectOnboarding"] = true
	projects[workspace] = project
	config["projects"] = projects
	out, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		return err
	}
	return os.WriteFile(configPath, out, 0o600)
}

// runDockerLogins runs in the background after DinD is enabled: waits for the docker daemon
// to be ready, then runs docker login for each registry with inline credentials.
// Secret-based registries are already mounted as /root/.docker/config.json in the DinD
// container, so they need no docker login call here.
func (s *Server) runDockerLogins(ctx context.Context, docker *sessionsettings.DockerConfig) {
	if docker == nil || !docker.Enabled {
		return
	}

	// Check if there are any inline credentials to log in with.
	hasInlineCreds := false
	for _, reg := range docker.Registries {
		if reg.Username != "" && reg.Password != "" {
			hasInlineCreds = true
			break
		}
	}
	if !hasInlineCreds {
		return
	}

	// Wait for the DinD daemon to be ready (up to 120 seconds).
	log.Printf("[PROVISIONER] Waiting for Docker daemon to be ready")
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		cmd := exec.CommandContext(ctx, "docker", "info")
		if err := cmd.Run(); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			log.Printf("[PROVISIONER] Context cancelled while waiting for Docker daemon")
			return
		case <-time.After(2 * time.Second):
		}
	}
	log.Printf("[PROVISIONER] Docker daemon is ready")

	// Run docker login for each registry with inline credentials.
	for _, reg := range docker.Registries {
		if reg.Username == "" || reg.Password == "" {
			continue
		}
		log.Printf("[PROVISIONER] Logging into registry %s as %s", reg.Server, reg.Username)
		args := []string{"login", "-u", reg.Username, "--password-stdin"}
		if reg.Server != "" {
			args = append(args, reg.Server)
		}
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stdin = strings.NewReader(reg.Password)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			log.Printf("[PROVISIONER] Warning: docker login for %s failed: %v", reg.Server, err)
		} else {
			log.Printf("[PROVISIONER] Successfully logged into registry %s", reg.Server)
		}
	}
}

// runPreScript executes the pre-script shell snippet before the agent process starts.
// It inherits the session environment and streams stdout/stderr to the provisioner log.
func (s *Server) runPreScript(ctx context.Context, script string, envMap map[string]string) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Env = sessionProcessEnvironment(os.Environ(), nil, envMap)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// runAcpPosts starts the acp-posts binary as a subprocess, forwarding
// agent output (history.jsonl) to Slack. It waits for the ACP bridge history
// file to appear before launching.
//
// The subprocess is tied to ctx: when ctx is cancelled the goroutine exits.
func (s *Server) runAcpPosts(ctx context.Context, params *sessionsettings.SlackParams, agentType string) {
	const acpPostsBin = "/usr/local/bin/acp-posts"

	historyFile := acpHistoryPath

	log.Printf("[ACP_POSTS] Waiting for history file %s", historyFile)
	for {
		select {
		case <-ctx.Done():
			log.Printf("[ACP_POSTS] Context cancelled while waiting for history file")
			return
		case <-time.After(time.Second):
		}
		if _, err := os.Stat(historyFile); err == nil {
			break
		}
	}
	log.Printf("[ACP_POSTS] History file found, starting acp-posts")

	cmd := exec.CommandContext(ctx, acpPostsBin, "--file", historyFile)
	cmd.Env = sessionProcessEnvironment(os.Environ(), nil, map[string]string{
		"SLACK_BOT_TOKEN":  params.BotToken,
		"SLACK_CHANNEL_ID": params.Channel,
		"SLACK_THREAD_TS":  params.ThreadTS,
	})
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		// ctx cancellation causes an expected error; don't log it as fatal.
		if ctx.Err() != nil {
			log.Printf("[ACP_POSTS] Exited due to context cancellation")
		} else {
			log.Printf("[ACP_POSTS] Exited with error: %v", err)
		}
	} else {
		log.Printf("[ACP_POSTS] Exited normally")
	}
}

// managedFilePaths lists the absolute paths that runFilesSync watches and persists
// to the agentapi-agent-files-{userID} Secret.  Order determines the index used as
// the Secret key prefix (0, 1, …).
var managedFilePaths = []string{
	filepath.Join(runtimeHome, ".codex", "auth.json"),
	filepath.Join(runtimeHome, ".claude", ".credentials.json"),
	filepath.Join(runtimeHome, ".ccplant", "antigravity-auth.json"),
	filepath.Join(runtimeHome, ".config", "gcloud", "application_default_credentials.json"),
}

// writeFiles writes each ManagedFile to its path, creating parent directories
// as needed.  The file mode is taken from ManagedFile.Permissions (octal string,
// e.g. "0600"); if empty or unparseable, 0600 is used as a safe default.
// Called once at provision time to restore files delivered via SessionSettings.
func writeFiles(files []sessionsettings.ManagedFile) error {
	var firstErr error
	for _, f := range files {
		perm := os.FileMode(0600)
		if f.Permissions != "" {
			if p, err := strconv.ParseUint(f.Permissions, 8, 32); err == nil {
				perm = os.FileMode(p)
			} else {
				log.Printf("[PROVISIONER] Warning: invalid permissions %q for %s, using 0600", f.Permissions, f.Path)
			}
		}
		if err := os.MkdirAll(filepath.Dir(f.Path), 0755); err != nil {
			log.Printf("[PROVISIONER] Warning: failed to create dir for %s: %v", f.Path, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := os.WriteFile(f.Path, []byte(f.Content), perm); err != nil {
			log.Printf("[PROVISIONER] Warning: failed to write %s: %v", f.Path, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		log.Printf("[PROVISIONER] Restored managed file: %s (mode %s)", f.Path, perm)
	}
	return firstErr
}

type portableAntigravityAuthBundle struct {
	Version int `json:"version"`
	Files   []struct {
		Path    string `json:"path"`
		Content string `json:"content_base64"`
	} `json:"files"`
}

func managedFilePresent(files []sessionsettings.ManagedFile, fileType string) bool {
	want := sessionsettings.ManagedFileTypes[fileType]
	want = filepath.Join(runtimeHome, strings.TrimPrefix(want, "/home/agentapi/"))
	for _, file := range files {
		if file.Path == want && strings.TrimSpace(file.Content) != "" {
			return true
		}
	}
	return false
}

func restoreAntigravityAuthBundle(files []sessionsettings.ManagedFile) error {
	bundlePath := sessionsettings.ManagedFileTypes[sessionsettings.FileTypeAntigravityAuth]
	bundlePath = filepath.Join(runtimeHome, strings.TrimPrefix(bundlePath, "/home/agentapi/"))
	var raw string
	for _, file := range files {
		if file.Path == bundlePath {
			raw = file.Content
			break
		}
	}
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var bundle portableAntigravityAuthBundle
	if err := json.Unmarshal([]byte(raw), &bundle); err != nil || bundle.Version != 1 {
		return errors.New("invalid Antigravity auth bundle")
	}
	root := filepath.Join(runtimeHome, ".gemini", "antigravity-cli")
	for _, file := range bundle.Files {
		rel := filepath.Clean(filepath.FromSlash(file.Path))
		if rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errors.New("invalid Antigravity auth bundle path")
		}
		content, err := base64.StdEncoding.DecodeString(file.Content)
		if err != nil {
			return errors.New("invalid Antigravity auth bundle content")
		}
		dest := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(dest, content, 0o600); err != nil {
			return err
		}
	}
	log.Printf("[PROVISIONER] Restored %d Antigravity authentication file(s)", len(bundle.Files))
	return nil
}

func writeCodexRequirements(hooksJSON map[string]interface{}) error {
	if len(hooksJSON) == 0 {
		return nil
	}

	content, err := buildCodexRequirementsTOML(sessionsettings.MergeCodexManagedHooks(hooksJSON))
	if err != nil {
		return err
	}
	if strings.TrimSpace(content) == "" {
		return nil
	}
	return writeCodexRequirementsToPath(codexRequirementsPath, content)
}

func writeCodexRequirementsToPath(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("failed to create %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	log.Printf("[PROVISIONER] Wrote Codex managed requirements to %s", path)
	return nil
}

func buildCodexRequirementsTOML(hooksJSON map[string]interface{}) (string, error) {
	rawHooks, ok := hooksJSON["hooks"]
	if !ok {
		return "", nil
	}
	hooksMap, ok := rawHooks.(map[string]interface{})
	if !ok || len(hooksMap) == 0 {
		return "", nil
	}

	var events []string
	for event := range hooksMap {
		// Codex does not support Claude Code's Notification hook event.
		if event == "Notification" {
			continue
		}
		entries := asInterfaceSlice(hooksMap[event])
		if len(entries) == 0 {
			continue
		}
		events = append(events, event)
	}
	sort.Strings(events)
	if len(events) == 0 {
		return "", nil
	}

	var b strings.Builder
	b.WriteString("[hooks]\n")
	b.WriteString("managed_dir = \"/etc/codex\"\n")

	for _, event := range events {
		entries := asInterfaceSlice(hooksMap[event])
		for _, entry := range entries {
			entryMap := asStringMap(entry)
			if len(entryMap) == 0 {
				continue
			}
			hookEntries := asInterfaceSlice(entryMap["hooks"])
			if len(hookEntries) == 0 {
				continue
			}

			b.WriteString("\n")
			b.WriteString("[[hooks.")
			b.WriteString(event)
			b.WriteString("]]\n")

			for _, hook := range hookEntries {
				hookMap := asStringMap(hook)
				if len(hookMap) == 0 {
					continue
				}
				hookType, _ := hookMap["type"].(string)
				command, _ := hookMap["command"].(string)
				if hookType == "" || command == "" {
					continue
				}
				b.WriteString("\n")
				b.WriteString("[[hooks.")
				b.WriteString(event)
				b.WriteString(".hooks]]\n")
				b.WriteString("type = ")
				b.WriteString(tomlQuote(hookType))
				b.WriteString("\n")
				b.WriteString("command = ")
				b.WriteString(tomlQuote(command))
				b.WriteString("\n")
			}
		}
	}

	return b.String(), nil
}

func asInterfaceSlice(v interface{}) []interface{} {
	switch typed := v.(type) {
	case []interface{}:
		return typed
	case []map[string]interface{}:
		out := make([]interface{}, 0, len(typed))
		for _, item := range typed {
			out = append(out, item)
		}
		return out
	default:
		return nil
	}
}

func asStringMap(v interface{}) map[string]interface{} {
	if typed, ok := v.(map[string]interface{}); ok {
		return typed
	}
	return nil
}

func tomlQuote(s string) string {
	return strconv.Quote(s)
}

// mergeHooksIntoSettingsFile reads the Claude Code settings.json at path, merges
// any hooks from compiledSettings into it (compiled hooks win per event name),
// and writes the result back.  This ensures that proxy-injected hooks (oneshot
// delete-session, etc.) survive even when a managed settings.json file
// was restored on top of the compiled one.
func mergeHooksIntoSettingsFile(path string, compiledSettings map[string]interface{}) error {
	compiledHooksRaw, ok := compiledSettings["hooks"]
	if !ok {
		return nil // no hooks to inject
	}
	compiledHooks, ok := compiledHooksRaw.(map[string]interface{})
	if !ok || len(compiledHooks) == 0 {
		return nil
	}

	// Read the current file (may have been overwritten by writeFiles)
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}

	var current map[string]interface{}
	if err := json.Unmarshal(data, &current); err != nil {
		return fmt.Errorf("parse: %w", err)
	}

	// Merge: start with whatever hooks the managed file already has, then
	// overwrite per-event with the compiled hooks so proxy-injected entries win.
	merged := make(map[string]interface{})
	if existingRaw, ok := current["hooks"]; ok {
		if existing, ok := existingRaw.(map[string]interface{}); ok {
			for k, v := range existing {
				merged[k] = v
			}
		}
	}
	for k, v := range compiledHooks {
		merged[k] = v
	}
	current["hooks"] = merged

	out, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	if err := os.WriteFile(path, out, 0644); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	log.Printf("[PROVISIONER] Re-applied compiled hooks to %s", path)
	return nil
}

// writeCredentials writes the given JSON string to ~/.codex/auth.json (mode 0600).
// Deprecated: used only for backward compatibility with old SessionSettings that
// do not have the Files field.  New sessions use writeFiles instead.
func writeCredentials(credentialsJSON string) error {
	codexDir := filepath.Join(os.Getenv("HOME"), ".codex")
	if codexDir == "/.codex" {
		codexDir = "/home/agentapi/.codex"
	}
	if err := os.MkdirAll(codexDir, 0755); err != nil {
		return fmt.Errorf("failed to create .codex directory: %w", err)
	}
	destPath := filepath.Join(codexDir, "auth.json")
	if err := os.WriteFile(destPath, []byte(credentialsJSON), 0600); err != nil {
		return fmt.Errorf("failed to write auth.json: %w", err)
	}
	return nil
}

// runFilesSync watches managed files and sends snapshots through the
// session-scoped control API. Session Pods never receive Kubernetes write access.
// The goroutine is tied to ctx: when ctx is cancelled the loop exits.
func (s *Server) runFilesSync(ctx context.Context, settings *sessionsettings.SessionSettings) {
	userID, unsyncedFilePaths := settings.Session.UserID, settings.UnsyncedFilePaths

	const syncInterval = 10 * time.Second

	if userID == "" {
		log.Printf("[FILES_SYNC] No user ID set, skipping files sync")
		return
	}

	// Pool runners use PROVISIONER_PROXY_URL to claim work from the parent API.
	// Session-scoped controls are always served by the local Session Manager.
	proxyURL := sessionControlProxyURL()
	sessionID := sessionControlSessionID()
	token := os.Getenv("SESSION_CONTROL_TOKEN")
	if proxyURL == "" || sessionID == "" || token == "" {
		log.Printf("[FILES_SYNC] Session control URL, session ID, or token missing; skipping")
		return
	}

	watchedPaths := syncedManagedFilePaths(unsyncedFilePaths)
	if len(watchedPaths) == 0 {
		log.Printf("[FILES_SYNC] No managed file paths left after exclusions %v, skipping files sync", unsyncedFilePaths)
		return
	}

	log.Printf("[FILES_SYNC] Starting: watching %v -> session control API (interval: %s)", watchedPaths, syncInterval)
	// The local manager is cluster-internal control traffic and must not pass
	// through the session's sandbox HTTP proxy, which may reject or strip the
	// session-scoped Authorization header.
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil}}
	if s.nativeControl != nil {
		client.Transport = s.nativeControl.Transport
	}

	// Track last hash per file path to detect changes.
	lastHashes := make(map[string]string, len(watchedPaths))
	for _, file := range settings.Files {
		sum := sha256.Sum256([]byte(file.Content))
		lastHashes[file.Path] = fmt.Sprintf("%x", sum)
	}

	ticker := time.NewTicker(syncInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("[FILES_SYNC] Context cancelled, stopping")
			return
		case <-ticker.C:
			// Read each file exactly once to avoid TOCTOU races between the
			// hash-check pass and the content-collection pass.
			type fileSnapshot struct {
				data []byte
				hash string
			}
			snapshots := make(map[string]fileSnapshot, len(watchedPaths))
			for _, path := range watchedPaths {
				data, hash, err := readFileWithHash(path)
				if err != nil {
					// File may not exist yet; not an error.
					continue
				}
				snapshots[path] = fileSnapshot{data: data, hash: hash}
			}

			changed := false
			for _, path := range watchedPaths {
				snap, ok := snapshots[path]
				if !ok {
					continue
				}
				if snap.hash != lastHashes[path] {
					changed = true
				}
			}
			if !changed {
				continue
			}

			// Build the full snapshot of all managed files from the single read above.
			files := make([]sessionsettings.ManagedFile, 0, len(snapshots))
			for _, path := range watchedPaths {
				snap, ok := snapshots[path]
				if !ok {
					continue
				}
				files = append(files, sessionsettings.ManagedFile{
					Path:    path,
					Content: string(snap.data),
				})
			}

			log.Printf("[FILES_SYNC] Files changed, syncing %d file(s) through control API", len(files))
			if err := saveManagedFilesVersioned(ctx, client, proxyURL, sessionID, token, files, settings.CredentialSyncID, lastHashes, settings.ParentRuntime); err != nil {
				log.Printf("[FILES_SYNC] ERROR: control API sync failed: %v", err)
				// Do not update lastHashes so the next tick retries the sync.
			} else {
				log.Printf("[FILES_SYNC] Successfully synced through control API")
				// Update hashes only after a successful sync so failed upserts are retried.
				for _, path := range watchedPaths {
					if snap, ok := snapshots[path]; ok {
						lastHashes[path] = snap.hash
					}
				}
			}
		}
	}
}

func sessionControlProxyURL() string {
	proxyURL := strings.TrimRight(os.Getenv("PROVISIONER_LOCAL_PROXY_URL"), "/")
	if proxyURL == "" {
		proxyURL = strings.TrimRight(os.Getenv("PROVISIONER_PROXY_URL"), "/")
	}
	return proxyURL
}

func sessionControlSessionID() string {
	if allocatedID := os.Getenv("AGENTAPI_ALLOCATED_SESSION_ID"); allocatedID != "" {
		return allocatedID
	}
	return os.Getenv("AGENTAPI_SESSION_ID")
}

func syncedManagedFilePaths(unsyncedFilePaths []string) []string {
	excluded := make(map[string]struct{}, len(unsyncedFilePaths))
	for _, path := range unsyncedFilePaths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		excluded[path] = struct{}{}
	}

	paths := make([]string, 0, len(managedFilePaths))
	for _, path := range managedFilePaths {
		if _, ok := excluded[path]; ok {
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

// readFileWithHash reads a file and returns its content and hex-encoded SHA256 hash.
func readFileWithHash(path string) ([]byte, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return data, fmt.Sprintf("%x", sum), nil
}

func saveManagedFiles(ctx context.Context, client *http.Client, proxyURL, sessionID, token string, files []sessionsettings.ManagedFile, syncIDs ...string) error {
	syncID := ""
	if len(syncIDs) > 0 {
		syncID = syncIDs[0]
	}
	return saveManagedFilesVersioned(ctx, client, proxyURL, sessionID, token, files, syncID, nil)
}
func saveManagedFilesVersioned(ctx context.Context, client *http.Client, proxyURL, sessionID, token string, files []sessionsettings.ManagedFile, syncID string, expected map[string]string, runtime ...*sessionsettings.ParentRuntimeConfig) error {
	body, err := json.Marshal(map[string]any{"files": files, "expected": expected})
	if err != nil {
		return err
	}
	endpoint := proxyURL + "/internal/session-control/" + url.PathEscape(sessionID) + "/managed-files"
	direct := len(runtime) > 0 && runtime[0] != nil && runtime[0].Enabled
	if direct {
		endpoint, err = runtime[0].PersistenceURL("")
		if err != nil {
			return err
		}
		token = runtime[0].Token
		copyClient := *client
		copyClient.CheckRedirect = denyPersistenceRedirect
		client = &copyClient
		body, err = json.Marshal(map[string]any{"files": files, "expected": expected, "sync_id": syncID})
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if !direct {
		req.Header.Set("X-Session-Control-Token", token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Credential-Sync-ID", syncID)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("control API returned %d: %s", resp.StatusCode, strings.TrimSpace(string(payload)))
	}
	return nil
}

// runOtelcol starts the OpenTelemetry Collector binary as a subprocess.
// It is used when otelcol runs in in-process mode (OtelCollectorInProcess=true)
// instead of as a Kubernetes sidecar. This allows otelcol to be started
// after user context is established, so metrics labels (user_id, session_id,
// etc.) are correctly set even when using the stock inventory feature.
// The subprocess is tied to ctx: when ctx is cancelled the goroutine exits.
func (s *Server) runOtelcol(ctx context.Context, cfg *sessionsettings.OtelCollectorConfig) {
	const otelcolBin = "/usr/local/bin/otelcol"
	const configPath = "/tmp/otelcol-config.yaml"

	scrapeInterval := cfg.ScrapeInterval
	if scrapeInterval == "" {
		scrapeInterval = "15s"
	}
	claudeCodePort := cfg.ClaudeCodePort
	if claudeCodePort == 0 {
		claudeCodePort = 9464
	}
	exporterPort := cfg.ExporterPort
	if exporterPort == 0 {
		exporterPort = 9090
	}

	// Generate otelcol config with label values already substituted.
	// Using Go fmt.Sprintf rather than otelcol ${env:VAR} expansion so that
	// the correct values are used regardless of the container's own env vars
	// (which may be unset in stock sessions at startup time).
	otelConfig := fmt.Sprintf(`receivers:
  prometheus:
    config:
      scrape_configs:
        - job_name: 'claude-code'
          scrape_interval: %s
          static_configs:
            - targets: ['localhost:%d']

processors:
  resource:
    attributes:
      - key: user_id
        action: delete
      - key: session_id
        action: delete
  transform:
    error_mode: ignore
    metric_statements:
      - context: datapoint
        statements:
          # Rename claude-code's native labels
          - set(attributes["claude_user_id"], attributes["user_id"]) where attributes["user_id"] != nil
          - set(attributes["claude_session_id"], attributes["session_id"]) where attributes["session_id"] != nil
          - delete_key(attributes, "user_id")
          - delete_key(attributes, "session_id")
          # Remove user_email label to prevent it from being scraped by Prometheus
          - delete_key(attributes, "user_email")
          # Add agentapi labels
          - set(attributes["agentapi_session_id"], "%s")
          - set(attributes["agentapi_user_id"], "%s")
          - set(attributes["agentapi_team_id"], "%s")
          - set(attributes["agentapi_schedule_id"], "%s")
          - set(attributes["agentapi_webhook_id"], "%s")
          - set(attributes["agentapi_agent_type"], "%s")

exporters:
  prometheus:
    endpoint: "0.0.0.0:%d"
    resource_to_telemetry_conversion:
      enabled: false

service:
  pipelines:
    metrics:
      receivers: [prometheus]
      processors: [resource, transform]
      exporters: [prometheus]`,
		scrapeInterval, claudeCodePort,
		cfg.SessionID, cfg.UserID, cfg.TeamID,
		cfg.ScheduleID, cfg.WebhookID, cfg.AgentType,
		exporterPort)

	if err := os.WriteFile(configPath, []byte(otelConfig), 0o600); err != nil {
		log.Printf("[OTELCOL] Failed to write config to %s: %v", configPath, err)
		return
	}
	log.Printf("[OTELCOL] Config written to %s, starting otelcol subprocess", configPath)

	cmd := exec.CommandContext(ctx, otelcolBin, "--config="+configPath)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			log.Printf("[OTELCOL] Exited due to context cancellation")
		} else {
			log.Printf("[OTELCOL] Exited with error: %v", err)
		}
	} else {
		log.Printf("[OTELCOL] Exited normally")
	}
}

// buildAgentCommand returns the executable and arguments for the agent
// process, mirroring the logic in BuildRemoteProvisionSettings().
func (s *Server) buildAgentCommand(settings *sessionsettings.SessionSettings, envMap map[string]string) (string, []string) {
	agentType := settings.Session.AgentType
	agentapiProxyBinary := proxybinary.FromMap(envMap)

	agentapiPort := os.Getenv("AGENTAPI_PORT")
	if agentapiPort == "" {
		agentapiPort = "8080"
	}
	agentapiHost := strings.TrimSpace(envMap["AGENTAPI_BIND_HOST"])
	if agentapiHost == "" {
		agentapiHost = "0.0.0.0"
	}
	listenArgs := []string{"--host", agentapiHost, "--port", agentapiPort}
	if socket := strings.TrimSpace(envMap["AGENTAPI_LOCAL_SOCKET"]); socket != "" {
		listenArgs = []string{"--socket", socket}
	}

	acpArgs := append(append([]string{"acp-server"}, listenArgs...), settings.Startup.ACPCapabilityArgs()...)
	if s.nativeFence != nil && (agentType == "claude-acp" || agentType == "codex-acp") {
		// An omitted flag would probe the container-only /tmp/check mount.
		instructions := os.DevNull
		profile := isolatedRuntimePath("acp-profile-instructions", acp.ProfileInstructionsPath)
		for _, file := range settings.Files {
			if file.Path == profile {
				instructions = profile
				break
			}
		}
		acpArgs = append(acpArgs, "--instructions-file", instructions)
	}
	switch agentType {
	case "claude-acp":
		// Start the acp-server bridge that wraps claude-agent-acp (ACP agent) via stdio.
		// The bridge exposes an agentapi-compatible HTTP server on AGENTAPI_PORT.
		// --output-file writes conversation history in acp-posts JSONL format for Slack integration.
		// claude-agent-acp is the official ACP adapter for the Claude Agent SDK:
		// https://github.com/agentclientprotocol/claude-agent-acp
		args := acpArgs
		return agentapiProxyBinary, append(args, []string{
			"--history-file", filepath.Join(runtimeHome, ".session", "acp-history.jsonl"),
			"--output-file", acpHistoryPath,
			"--",
			"claude-agent-acp",
		}...)

	case "codex-acp":
		// Start the acp-server bridge that wraps codex-acp (ACP adapter for OpenAI Codex) via stdio.
		// https://github.com/agentclientprotocol/codex-acp
		// --auto-approve bypasses the UI permission modal at the ACP bridge layer.
		adapterCommand := []string{"codex-acp"}
		if strings.TrimSpace(os.Getenv("CCPLANT_EXECUTOR_REQUIRED")) == "1" || strings.TrimSpace(envMap["CCPLANT_EXECUTOR_REQUIRED"]) == "1" {
			// The executor replaces /bin/bash in the agent container. Run this
			// control-plane adapter through the image's JavaScript runtime
			// directly, so a wrapper shebang can never move codex-acp (and its
			// app-server child) into the executor sidecar. Shells spawned by the
			// agent still resolve to the executor client as intended.
			adapterCommand = []string{containerJavaScriptRuntime, containerCodexACPEntrypoint}
		}
		args := acpArgs
		args = append(args,
			"--history-file", filepath.Join(runtimeHome, ".session", "acp-history.jsonl"),
			"--auto-approve",
			"--",
		)
		return agentapiProxyBinary, append(args, adapterCommand...)

	case "pi":
		// Start the acp-server bridge that wraps pi-acp via stdio. pi-acp starts
		// `pi --mode rpc`; provider configuration is generated from the
		// selected compatible API connection.
		// https://github.com/svkozak/pi-acp
		ensurePiEnv(envMap)
		args := acpArgs
		return agentapiProxyBinary, append(args, []string{
			"--auto-approve",
			"--",
			"pi-acp",
		}...)

	case "cursor":
		// Start the acp-server bridge that wraps Cursor Agent CLI's native ACP server via stdio.
		// https://cursor.com/docs/cli/acp
		// --auto-approve bypasses the UI permission modal at the ACP bridge layer.
		args := acpArgs
		return agentapiProxyBinary, append(args, []string{
			"--auto-approve",
			"--raw-json-log",
			"--",
			"agent", "acp",
		}...)

	case "antigravity":
		// Start the bridge around Antigravity CLI's native ACP v1 server. The
		// session container is the permission boundary, so both bridge and CLI
		// approval prompts are disabled for unattended operation.
		args := acpArgs
		return agentapiProxyBinary, append(args, []string{
			"--auto-approve",
			"--",
			"agy", "--dangerously-skip-permissions", "acp",
		}...)

	default:
		// Default: agentapi server wrapping claude
		claudeCmd := "claude"
		if claudeArgs := os.Getenv("CLAUDE_ARGS"); claudeArgs != "" {
			claudeCmd = claudeCmd + " " + claudeArgs
		}
		return "agentapi", []string{
			"server",
			"--host", agentapiHost,
			"--allowed-hosts", "*",
			"--allowed-origins", "*",
			"--port", agentapiPort,
			"--",
			"sh", "-c", claudeCmd,
		}
	}
}

func ensurePiEnv(envMap map[string]string) {
	if envMap == nil {
		return
	}
	if strings.TrimSpace(envMap["PI_ACP_PI_COMMAND"]) == "" {
		envMap["PI_ACP_PI_COMMAND"] = "pi"
	}
}

func writePiAgentInstructions(sourcePath, destPath string) error {
	return copyAgentInstructions(sourcePath, destPath, "Pi")
}

func copyAgentInstructions(sourcePath, destPath, agentName string) error {
	if strings.TrimSpace(sourcePath) == "" || strings.TrimSpace(destPath) == "" {
		return fmt.Errorf("source and destination paths must be set")
	}
	content, err := os.ReadFile(sourcePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read source instructions: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return fmt.Errorf("create %s agent dir: %w", agentName, err)
	}
	if err := os.WriteFile(destPath, content, 0o644); err != nil {
		return fmt.Errorf("write %s instructions: %w", agentName, err)
	}
	log.Printf("[PROVISIONER] Wrote %s instructions to %s", agentName, destPath)
	return nil
}

func writeAntigravitySettings(settingsPath, workspace string) error {
	if strings.TrimSpace(settingsPath) == "" || strings.TrimSpace(workspace) == "" {
		return fmt.Errorf("settings path and workspace must be set")
	}
	settingsJSON := make(map[string]interface{})
	if data, err := os.ReadFile(settingsPath); err == nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &settingsJSON); err != nil {
			return fmt.Errorf("parse existing Antigravity settings: %w", err)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read existing Antigravity settings: %w", err)
	}
	settingsJSON["enableTerminalSandbox"] = false
	settingsJSON["toolPermission"] = "always-proceed"
	settingsJSON["trustedWorkspaces"] = []string{workspace}
	return writeJSONFile(settingsPath, settingsJSON, "Antigravity settings")
}

func writeAntigravityMCPConfig(configPath string, mcpServers map[string]interface{}) error {
	if strings.TrimSpace(configPath) == "" {
		return fmt.Errorf("MCP config path must be set")
	}
	servers := make(map[string]interface{}, len(mcpServers))
	for name, raw := range mcpServers {
		config, ok := raw.(map[string]interface{})
		if !ok {
			servers[name] = raw
			continue
		}
		normalized := make(map[string]interface{}, len(config))
		for key, value := range config {
			if key != "type" {
				normalized[key] = value
			}
		}
		if _, exists := normalized["serverUrl"]; !exists {
			if remoteURL, ok := normalized["url"]; ok {
				normalized["serverUrl"] = remoteURL
				delete(normalized, "url")
			}
		}
		servers[name] = normalized
	}
	return writeJSONFile(configPath, map[string]interface{}{"mcpServers": servers}, "Antigravity MCP config")
}

func writeJSONFile(path string, value interface{}, label string) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", label, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s dir: %w", label, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", label, err)
	}
	log.Printf("[PROVISIONER] Wrote %s to %s", label, path)
	return nil
}

func piMCPServers(settings *sessionsettings.SessionSettings) map[string]interface{} {
	if settings == nil {
		return nil
	}
	if len(settings.Codex.MCPServers) > 0 {
		return settings.Codex.MCPServers
	}
	if len(settings.Claude.MCPServers) > 0 {
		return settings.Claude.MCPServers
	}
	return nil
}

func writePiSettings(settingsPath string, mcpServers map[string]interface{}) error {
	if strings.TrimSpace(settingsPath) == "" {
		return fmt.Errorf("settings path must be set")
	}

	settingsJSON := make(map[string]interface{})
	if data, err := os.ReadFile(settingsPath); err == nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &settingsJSON); err != nil {
			return fmt.Errorf("parse existing Pi settings: %w", err)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read existing Pi settings: %w", err)
	}

	// Session containers are already isolated by agentapi-proxy. Trust project
	// resources automatically so pi-acp's non-interactive RPC process can load
	// repository-local settings, skills, and extensions without a prompt.
	settingsJSON["defaultProjectTrust"] = "always"
	if len(mcpServers) > 0 {
		settingsJSON["mcpServers"] = mcpServers
	}

	data, err := json.MarshalIndent(settingsJSON, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal Pi settings: %w", err)
	}
	data = append(data, '\n')

	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		return fmt.Errorf("create Pi settings dir: %w", err)
	}
	if err := os.WriteFile(settingsPath, data, 0o644); err != nil {
		return fmt.Errorf("write Pi settings: %w", err)
	}
	log.Printf("[PROVISIONER] Wrote Pi settings to %s", settingsPath)
	return nil
}

// waitForAgentAPI polls agentapiURL/status until it responds 200 or the
// context is cancelled.  maxRetries × 0.5 s = total wait time.
func waitForAgentAPI(ctx context.Context, agentapiURL string, maxRetries int) error {
	client := &http.Client{Timeout: 3 * time.Second}
	return waitForAgentAPIWithClient(ctx, client, agentapiURL, maxRetries)
}

func waitForAgentAPIWithClient(ctx context.Context, client *http.Client, agentapiURL string, maxRetries int) error {
	statusURL := agentapiURL + "/status"

	for i := 0; i < maxRetries; i++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("context cancelled")
		default:
		}

		resp, err := client.Get(statusURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}

		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("agentapi not ready after %d retries", maxRetries)
}

func waitForSciaProxy(ctx context.Context, proxyURL string, timeout time.Duration) {
	if proxyURL == "" {
		return
	}
	healthURL := strings.TrimRight(proxyURL, "/") + "/_scia/healthz"
	client := &http.Client{
		Timeout: 500 * time.Millisecond,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
		}
		resp, err := client.Get(healthURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
				log.Printf("[PROVISIONER] scia proxy is ready at %s", proxyURL)
				return
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	log.Printf("[PROVISIONER] Warning: scia proxy did not become ready before timeout: %s", proxyURL)
}

func prepareSciaCABundle(ctx context.Context, envMap map[string]string) {
	proxyURL := envMap["AGENTAPI_SCIA_PROXY_URL"]
	if proxyURL == "" {
		return
	}
	waitForSciaProxy(ctx, proxyURL, 15*time.Second)

	sciaCAPath := envMap["NODE_EXTRA_CA_CERTS"]
	if sciaCAPath == "" {
		sciaCAPath = "/etc/scia/mitm/ca.pem"
	}
	bundlePath := envMap["SSL_CERT_FILE"]
	if bundlePath == "" || bundlePath == sciaCAPath {
		return
	}

	sciaCA, err := os.ReadFile(sciaCAPath)
	if err != nil {
		log.Printf("[PROVISIONER] Warning: failed to read scia CA %s: %v", sciaCAPath, err)
		return
	}

	var bundle []byte
	for _, systemPath := range []string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/ssl/ca-bundle.pem",
	} {
		systemCA, err := os.ReadFile(systemPath)
		if err == nil && len(systemCA) > 0 {
			bundle = append(bundle, systemCA...)
			if !bytes.HasSuffix(bundle, []byte("\n")) {
				bundle = append(bundle, '\n')
			}
			break
		}
	}
	bundle = append(bundle, sciaCA...)
	if !bytes.HasSuffix(bundle, []byte("\n")) {
		bundle = append(bundle, '\n')
	}
	if err := os.WriteFile(bundlePath, bundle, 0o600); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write scia CA bundle %s: %v", bundlePath, err)
		return
	}
	log.Printf("[PROVISIONER] Wrote scia CA bundle to %s", bundlePath)
}

// agentStatusResponse is the minimal shape of agentapi's /status response.
type agentStatusResponse struct {
	Status string `json:"status"`
}

// agentMessagesResponse is the minimal shape of agentapi's /messages response.
type agentMessagesResponse struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

// acpSessionResponse is the shape of the ACP bridge's GET /session response.
type acpSessionResponse struct {
	SessionId string `json:"sessionId"`
	Status    string `json:"status"`
}

// acpMessagesResponse is the shape of the ACP bridge's GET /messages response.
// Each message is a raw JSON-RPC 2.0 envelope; we only need to inspect
// the method and the sessionUpdate discriminant inside params.update.
type acpMessagesResponse struct {
	Messages []json.RawMessage `json:"messages"`
}

// sendInitialMessage sends an initial message to agentapi after it has
// started, replicating the logic of initialMessageSenderScript.
func sendInitialMessage(ctx context.Context, agentapiURL, message, agentType string, waitSec int, restored bool, markerPath string) {
	// ACP sessions use a different transport (JSON-RPC 2.0 over POST /rpc).
	if agentType == "claude-acp" || agentType == "codex-acp" || agentType == "pi" || agentType == "cursor" || agentType == "antigravity" {
		sendACPInitialMessage(ctx, agentapiURL, message, waitSec, restored, markerPath)
		return
	}

	client := localAgentHTTPClient(agentapiURL)

	// Check for existing user messages (idempotency / Pod restart).
	if count := countUserMessages(client, agentapiURL); count > 0 {
		log.Printf("[PROVISIONER] User messages already exist (%d), skipping initial message", count)
		return
	}

	// Wait for Claude to be ready (strategy depends on agentType).
	if agentType == "" {
		// Default agentapi: wait for running→stable transition OR stable + non-empty message.
		waitForDefaultAgentReady(ctx, client, agentapiURL)
	} else {
		// Non-default agents: wait for stable.
		waitForStable(ctx, client, agentapiURL, 60)
	}

	// Configured delay before sending.
	log.Printf("[PROVISIONER] Waiting %d second(s) before sending initial message", waitSec)
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Duration(waitSec) * time.Second):
	}

	// Double-check race condition.
	if count := countUserMessages(client, agentapiURL); count > 0 {
		log.Printf("[PROVISIONER] User messages appeared during wait (%d), skipping", count)
		return
	}

	// Send.
	payload := map[string]string{"content": message, "type": "user"}
	body, _ := json.Marshal(payload)

	for attempt := 1; attempt <= 5; attempt++ {
		log.Printf("[PROVISIONER] Initial message send attempt %d/5", attempt)

		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, agentapiURL+"/message", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				log.Printf("[PROVISIONER] Initial message sent successfully")
				return
			}
			log.Printf("[PROVISIONER] Send failed (HTTP %d), attempt %d/5", resp.StatusCode, attempt)
		} else {
			log.Printf("[PROVISIONER] Send error: %v, attempt %d/5", err, attempt)
		}

		if attempt < 5 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}
	log.Printf("[PROVISIONER] ERROR: Failed to send initial message after 5 attempts")
}

// sendACPInitialMessage sends an initial message to an ACP bridge session
// via POST /rpc (JSON-RPC 2.0 session/prompt).
func sendACPInitialMessage(ctx context.Context, agentapiURL, message string, waitSec int, restored bool, markerPath string) {
	client := localAgentHTTPClient(agentapiURL)

	// Idempotency: check whether user messages already exist in ACP format.
	if acpInitialMessageDelivered(client, agentapiURL, message, restored, markerPath) {
		return
	}

	// Wait for the ACP bridge /status to report "stable".
	waitForStable(ctx, client, agentapiURL, 60)

	// Configured delay before sending.
	log.Printf("[PROVISIONER] Waiting %d second(s) before sending ACP initial message", waitSec)
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Duration(waitSec) * time.Second):
	}

	// Double-check idempotency after wait.
	if acpInitialMessageDelivered(client, agentapiURL, message, restored, markerPath) {
		return
	}

	// Fetch the ACP session ID from GET /session.
	acpSessionId, err := getACPSessionId(client, agentapiURL)
	if err != nil {
		log.Printf("[PROVISIONER] ERROR: failed to get ACP session ID: %v", err)
		return
	}
	log.Printf("[PROVISIONER] ACP session ID: %s", acpSessionId)

	// Build JSON-RPC 2.0 session/prompt payload.
	type contentBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type promptParams struct {
		SessionId string         `json:"sessionId"`
		Prompt    []contentBlock `json:"prompt"`
	}
	type rpcRequest struct {
		JSONRPC string       `json:"jsonrpc"`
		ID      int          `json:"id"`
		Method  string       `json:"method"`
		Params  promptParams `json:"params"`
	}
	payload := rpcRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "session/prompt",
		Params: promptParams{
			SessionId: acpSessionId,
			Prompt:    []contentBlock{{Type: "text", Text: message}},
		},
	}
	body, _ := json.Marshal(payload)

	for attempt := 1; attempt <= 5; attempt++ {
		log.Printf("[PROVISIONER] ACP initial message send attempt %d/5", attempt)

		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, agentapiURL+"/rpc", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			// Bridge returns 202 Accepted for session/prompt (async).
			if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK {
				log.Printf("[PROVISIONER] ACP initial message sent successfully (HTTP %d)", resp.StatusCode)
				writeInitialMessageMarker(markerPath)
				return
			}
			log.Printf("[PROVISIONER] ACP send failed (HTTP %d), attempt %d/5", resp.StatusCode, attempt)
		} else {
			log.Printf("[PROVISIONER] ACP send error: %v, attempt %d/5", err, attempt)
		}

		if attempt < 5 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}
	log.Printf("[PROVISIONER] ERROR: Failed to send ACP initial message after 5 attempts")
}

func localAgentHTTPClient(agentapiURL string) *http.Client {
	if agentapiURL == "http://unix" {
		return unixSocketHTTPClient(localAgentSocketPath())
	}
	return &http.Client{Timeout: 5 * time.Second}
}

const initialMessageMarkerPrefix = "initial-message-sent-"

func initialMessageMarkerPath(home, sessionID string) string {
	if sessionID == "" || sessionID == "." || sessionID == ".." || strings.ContainsAny(sessionID, `/\`) {
		return ""
	}
	return filepath.Join(home, ".session", initialMessageMarkerPrefix+sessionID)
}

func acpInitialMessageDelivered(client *http.Client, agentapiURL, message string, restored bool, markerPath string) bool {
	if initialMessageMarkerExists(markerPath) {
		log.Printf("[PROVISIONER] Initial message marker exists (%s), skipping initial message", markerPath)
		return true
	}
	if !restored {
		if count := countACPUserMessages(client, agentapiURL); count > 0 {
			log.Printf("[PROVISIONER] ACP user messages already exist (%d), skipping initial message", count)
			return true
		}
		return false
	}
	if anyInitialMessageMarkerExists(markerPath) {
		return false
	}
	if hasACPUserMessage(client, agentapiURL, message) {
		log.Printf("[PROVISIONER] Restored ACP history already contains the initial message, skipping")
		writeInitialMessageMarker(markerPath)
		return true
	}
	return false
}

func initialMessageMarkerExists(markerPath string) bool {
	if markerPath == "" {
		return false
	}
	_, err := os.Stat(markerPath)
	return err == nil
}

func anyInitialMessageMarkerExists(markerPath string) bool {
	if markerPath == "" {
		return false
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(markerPath), initialMessageMarkerPrefix+"*"))
	return err == nil && len(matches) > 0
}

func writeInitialMessageMarker(markerPath string) {
	if markerPath == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
		log.Printf("[PROVISIONER] WARNING: failed to create initial message marker directory: %v", err)
		return
	}
	if err := os.WriteFile(markerPath, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		log.Printf("[PROVISIONER] WARNING: failed to write initial message marker: %v", err)
	}
}

// getACPSessionId fetches the ACP session ID from GET /session.
func getACPSessionId(client *http.Client, agentapiURL string) (string, error) {
	resp, err := client.Get(agentapiURL + "/session")
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var sr acpSessionResponse
	if err := json.NewDecoder(resp.Body).Decode(&sr); err != nil {
		return "", err
	}
	if sr.SessionId == "" {
		return "", fmt.Errorf("empty sessionId in /session response")
	}
	return sr.SessionId, nil
}

// countACPUserMessages returns the number of user_message_chunk events in the
// ACP bridge's GET /messages history. Used for idempotency on Pod restarts.
func countACPUserMessages(client *http.Client, agentapiURL string) int {
	resp, err := client.Get(agentapiURL + "/messages")
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()

	var mr acpMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&mr); err != nil {
		return 0
	}

	// Each element is a raw JSON-RPC 2.0 message. We look for:
	//   { "method": "session/update", "params": { "update": { "sessionUpdate": "user_message_chunk" } } }
	type acpUpdateParams struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
		} `json:"update"`
	}
	type acpMsg struct {
		Method string          `json:"method"`
		Params acpUpdateParams `json:"params"`
	}
	count := 0
	for _, raw := range mr.Messages {
		var m acpMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		if m.Method == "session/update" && m.Params.Update.SessionUpdate == "user_message_chunk" {
			count++
		}
	}
	return count
}

// hasACPUserMessage checks exact restored prompt content. A restored session
// legitimately has older user messages, so message count alone cannot decide
// whether the new launch prompt has already been delivered.
func hasACPUserMessage(client *http.Client, agentapiURL, message string) bool {
	latest, ok := fetchACPTurn(client, agentapiURL+"/messages")
	if !ok {
		return false
	}
	if acpTurnContainsUserMessage(latest.Messages, message) {
		return true
	}
	for i := 0; i < latest.UserPromptCount; i++ {
		if latest.UserPromptIndex != nil && *latest.UserPromptIndex == i {
			continue
		}
		turn, ok := fetchACPTurn(client, fmt.Sprintf("%s/messages?userPromptIndex=%d", agentapiURL, i))
		if ok && acpTurnContainsUserMessage(turn.Messages, message) {
			return true
		}
	}
	return false
}

type acpTurnResponse struct {
	Messages        []json.RawMessage `json:"messages"`
	UserPromptCount int               `json:"userPromptCount"`
	UserPromptIndex *int              `json:"userPromptIndex"`
}

func fetchACPTurn(client *http.Client, url string) (acpTurnResponse, bool) {
	var tr acpTurnResponse
	resp, err := client.Get(url)
	if err != nil {
		return tr, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return tr, false
	}
	if json.NewDecoder(resp.Body).Decode(&tr) != nil {
		return tr, false
	}
	return tr, true
}

func acpTurnContainsUserMessage(messages []json.RawMessage, message string) bool {
	for _, raw := range messages {
		var event struct {
			Method string `json:"method"`
			Params struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					Content       struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &event) == nil && event.Method == "session/update" && event.Params.Update.SessionUpdate == "user_message_chunk" && event.Params.Update.Content.Text == message {
			return true
		}
	}
	return false
}

// waitForDefaultAgentReady uses the two-phase strategy from the original shell
// script: first tries to catch "running→stable" within 10 s, then falls back
// to "stable + non-empty message" for up to 60 s.
func waitForDefaultAgentReady(ctx context.Context, client *http.Client, agentapiURL string) {
	log.Printf("[PROVISIONER] Waiting for agent ready (phase 1: running→stable, 10s timeout)")

	sawRunning := false
	for i := 0; i < 10; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}

		st := getAgentStatus(client, agentapiURL)
		if st == "running" {
			sawRunning = true
		}
		if sawRunning && st == "stable" {
			if countNonEmptyMessages(client, agentapiURL) > 0 {
				log.Printf("[PROVISIONER] Phase 1: running→stable transition detected")
				return
			}
		}
	}

	// Phase 2 fallback.
	log.Printf("[PROVISIONER] Phase 1 timed out (sawRunning=%v), falling back to stable+non-empty check", sawRunning)
	for i := 0; i < 60; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}

		if getAgentStatus(client, agentapiURL) == "stable" && countNonEmptyMessages(client, agentapiURL) > 0 {
			log.Printf("[PROVISIONER] Phase 2: agent stable with non-empty messages")
			return
		}
	}
	log.Printf("[PROVISIONER] WARNING: agent not fully ready after 70s, sending anyway")
}

// waitForStable polls until agentapi reports "stable" or the context is done.
func waitForStable(ctx context.Context, client *http.Client, agentapiURL string, maxRetries int) {
	for i := 0; i < maxRetries; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		if getAgentStatus(client, agentapiURL) == "stable" {
			return
		}
	}
	log.Printf("[PROVISIONER] WARNING: agent not stable after %d retries", maxRetries)
}

// getAgentStatus fetches /status and returns the "status" field value.
func getAgentStatus(client *http.Client, agentapiURL string) string {
	resp, err := client.Get(agentapiURL + "/status")
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()

	var sr agentStatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&sr); err != nil {
		return ""
	}
	return sr.Status
}

// countUserMessages returns the number of messages with role "user".
func countUserMessages(client *http.Client, agentapiURL string) int {
	resp, err := client.Get(agentapiURL + "/messages")
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()

	var mr agentMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&mr); err != nil {
		return 0
	}
	count := 0
	for _, m := range mr.Messages {
		if m.Role == "user" {
			count++
		}
	}
	return count
}

// countNonEmptyMessages returns the number of messages with non-empty content.
func countNonEmptyMessages(client *http.Client, agentapiURL string) int {
	resp, err := client.Get(agentapiURL + "/messages")
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()

	var mr agentMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&mr); err != nil {
		return 0
	}
	count := 0
	for _, m := range mr.Messages {
		if m.Content != "" {
			count++
		}
	}
	return count
}

// writeWebhookPayloadFile writes the webhook payload JSON string to
// webhookPayloadPath.  It is a no-op when the file already exists, which is
// the case for non-stock sessions where a read-only Kubernetes Secret volume
// provides the file.  For stock sessions the volume is absent, so the
// provisioner writes the file itself to ensure the agent always finds the
// payload at the same well-known path.
func writeWebhookPayloadFile(payload string) {
	writeWebhookPayloadFileToPath(webhookPayloadPath, payload)
}

// writeWebhookPayloadFileToPath is the path-parameterised implementation
// shared by writeWebhookPayloadFile and unit tests.
func writeWebhookPayloadFileToPath(path, payload string) {
	if _, err := os.Stat(path); err == nil {
		// File already present (non-stock session: Secret volume mount).
		log.Printf("[PROVISIONER] Webhook payload file already exists at %s, skipping write", path)
		return
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to create webhook payload dir %s: %v", dir, err)
		return
	}

	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		log.Printf("[PROVISIONER] Warning: failed to write webhook payload file %s: %v", path, err)
		return
	}

	log.Printf("[PROVISIONER] Wrote webhook payload to %s (%d bytes)", path, len(payload))
}

// mergeEnv takes the current os.Environ() slice and overlays envMap entries.
// The envMap values take precedence (session-specific overrides).
func mergeEnv(base []string, overlay map[string]string) []string {
	// Build a map from base env (last occurrence wins if duplicated).
	merged := make(map[string]string, len(base)+len(overlay))
	for _, kv := range base {
		idx := strings.IndexByte(kv, '=')
		if idx < 0 {
			continue
		}
		merged[kv[:idx]] = kv[idx+1:]
	}
	for k, v := range overlay {
		merged[k] = v
	}

	result := make([]string, 0, len(merged))
	for k, v := range merged {
		result = append(result, k+"="+v)
	}
	sort.Strings(result)
	return result
}

func cloneEnvironment(source map[string]string) map[string]string {
	cloned := make(map[string]string, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

// sessionProcessEnvironment builds the environment for every process that can
// execute session-controlled code. The API key is a provisioner bootstrap
// credential and must remain available only to the in-process CLI broker.
func sessionProcessEnvironment(base []string, unset []string, overlay map[string]string) []string {
	sensitive := []string{"AGENTAPI_KEY", "PROVISIONER_TOKEN", "AGENTAPI_SESSION_RUNNER_TOKEN", "SESSION_CONTROL_TOKEN", "NETWORK_FILTER_CONTROL_TOKEN", "NETWORK_FILTER_CONTROL_SOCKET"}
	blocked := append([]string(nil), unset...)
	blocked = append(blocked, sensitive...)

	sanitizedOverlay := cloneEnvironment(overlay)
	for _, key := range sensitive {
		delete(sanitizedOverlay, key)
	}
	return mergeEnv(withoutEnvironment(base, blocked), sanitizedOverlay)
}

// configureNetworkFilterPolicy applies the concrete policy before untrusted
// setup or agent execution. A configured Kubernetes sandbox is a security
// boundary, so transport errors and non-2xx responses are fatal.
func configureNetworkFilterPolicy(ctx context.Context, sandbox *sessionsettings.SandboxConfig) error {
	if sandbox == nil || !sandbox.Enabled {
		return nil
	}
	payload := sessionsettings.NewSandboxPolicyPayload(sandbox.AllowedDomains, sandbox.DeniedDomains, sandbox.CountMode)
	client, controlURL := networkFilterControlClient()
	_, err := retryApplyAndVerifyNetworkFilterPolicy(
		ctx, client, controlURL, "http://127.0.0.1:3128",
		strings.TrimSpace(os.Getenv("PROVISIONER_TOKEN")), payload, 30, 200*time.Millisecond,
	)
	return err
}

// retryApplyAndVerifyNetworkFilterPolicy tolerates the short startup window in
// which the provisioner is already serving while the nfa sidecar has not bound
// its loopback listeners yet. Verification still completes before any
// session-controlled process starts, and contract mismatches fail immediately.
func retryApplyAndVerifyNetworkFilterPolicy(
	ctx context.Context,
	controlClient *http.Client,
	controlURL string,
	proxyURL string,
	token string,
	payload sessionsettings.SandboxPolicyPayload,
	attempts int,
	delay time.Duration,
) (sessionsettings.SandboxPolicyApplyResponse, error) {
	var last sessionsettings.SandboxPolicyApplyResponse
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		last, lastErr = applyAndVerifyNetworkFilterPolicy(ctx, controlClient, controlURL, proxyURL, token, payload)
		if lastErr == nil || !retryableNetworkFilterStartupError(lastErr) {
			return last, lastErr
		}
		if attempt == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(delay):
		}
	}
	return last, lastErr
}

func retryableNetworkFilterStartupError(err error) bool {
	message := err.Error()
	return strings.HasPrefix(message, "post policy: ") || strings.HasPrefix(message, "network-filter canary request: ")
}

func applyAndVerifyNetworkFilterPolicy(
	ctx context.Context,
	controlClient *http.Client,
	controlURL string,
	proxyURL string,
	token string,
	payload sessionsettings.SandboxPolicyPayload,
) (sessionsettings.SandboxPolicyApplyResponse, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return sessionsettings.SandboxPolicyApplyResponse{}, fmt.Errorf("marshal policy: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, controlURL+"/policy", bytes.NewReader(data))
	if err != nil {
		return sessionsettings.SandboxPolicyApplyResponse{}, fmt.Errorf("create policy request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := controlClient.Do(req)
	if err != nil {
		return sessionsettings.SandboxPolicyApplyResponse{}, fmt.Errorf("post policy: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return sessionsettings.SandboxPolicyApplyResponse{}, fmt.Errorf("post policy returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var applied sessionsettings.SandboxPolicyApplyResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&applied); err != nil {
		return applied, fmt.Errorf("decode applied policy confirmation: %w", err)
	}
	expectedFingerprint := payload.Fingerprint()
	if applied.Fingerprint != expectedFingerprint {
		return applied, fmt.Errorf(
			"applied policy confirmation mismatch: fingerprint=%q want=%q",
			applied.Fingerprint, expectedFingerprint,
		)
	}
	if err := probeNetworkFilterCanary(ctx, proxyURL, sessionsettings.SandboxCanaryDomain, payload.CanaryShouldBlock(sessionsettings.SandboxCanaryDomain)); err != nil {
		return applied, err
	}
	log.Printf("[PROVISIONER] network-filter policy verified (fingerprint=%s, count_mode=%t)", applied.Fingerprint, payload.CountMode)
	return applied, nil
}

func probeNetworkFilterCanary(ctx context.Context, proxyAddress, canaryDomain string, shouldBlock bool) error {
	proxy, err := url.Parse(proxyAddress)
	if err != nil {
		return fmt.Errorf("parse network-filter proxy URL: %w", err)
	}
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxy)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+canaryDomain+"/", nil)
	if err != nil {
		return fmt.Errorf("create network-filter canary request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("network-filter canary request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	want := http.StatusNoContent
	if shouldBlock {
		want = http.StatusForbidden
	}
	if resp.StatusCode != want {
		return fmt.Errorf("network-filter canary returned %s, want %d", resp.Status, want)
	}
	return nil
}

func networkFilterControlClient() (*http.Client, string) {
	if socketPath := strings.TrimSpace(os.Getenv("NETWORK_FILTER_CONTROL_SOCKET")); socketPath != "" {
		return unixSocketHTTPClient(socketPath), "http://unix"
	}
	return http.DefaultClient, "http://127.0.0.1:3129"
}

func denyPersistenceRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// The isolated agent has no access to the manager state or lock. Obtain
// permission over the lease channel. The kernel cgroup fences all descendants,
// including arbitrary subprocesses started by setup scripts.
func (s *Server) startIsolatedAgent(ctx context.Context, cmd *exec.Cmd) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:9080/_native/start", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("PROVISIONER_TOKEN"))
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if s.nativeControl != nil {
		client.Transport = s.nativeControl.Transport
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return errors.New("isolated agent start fenced")
	}
	if err = syscall.Flock(int(s.nativeFence.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(s.nativeFence.Fd()), syscall.LOCK_UN) }()
	var open [1]byte
	if _, err = s.nativeFence.ReadAt(open[:], 0); err != nil || open[0] != 1 {
		return errors.New("native launch revoked")
	}
	return cmd.Start()
}
func (s *Server) SetNativeLaunchFence(f *os.File) { s.nativeFence = f }
