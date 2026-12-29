package provisioner

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Only generated configuration is removed. Conversations, workspace and arbitrary
// user files stay intact. New complete settings are compiled immediately after this.
func cleanRestartFiles(settings *sessionsettings.SessionSettings, home string) error {
	for _, rel := range []string{".codex/hooks.json", ".codex/config.toml", ".claude/settings.json"} {
		if err := os.Remove(filepath.Join(home, rel)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	claudePath := filepath.Join(home, ".claude.json")
	if raw, err := os.ReadFile(claudePath); err == nil {
		var config map[string]interface{}
		if err := json.Unmarshal(raw, &config); err != nil {
			return err
		}
		delete(config, "mcpServers")
		raw, err = json.Marshal(config)
		if err != nil {
			return err
		}
		if err := os.WriteFile(claudePath, raw, 0600); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	active := map[string]bool{}
	for _, f := range settings.Files {
		active[f.Path] = true
	}
	profile := isolatedRuntimePath("acp-profile-instructions", acp.ProfileInstructionsPath)
	if !active[profile] {
		if err := os.Remove(profile); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, path := range sessionsettings.ManagedFileTypes {
		if os.Getenv("CCPLANT_ISOLATED") == "1" {
			path = filepath.Join(home, strings.TrimPrefix(path, "/home/agentapi/"))
		}
		if !active[path] {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	// A persisted cycle marker would automatically issue a new prompt after restart.
	cycle, _ := CyclePaths()
	if err := os.Remove(cycle); err != nil && !os.IsNotExist(err) {
		return err
	}
	files := settings.Files[:0]
	for _, f := range settings.Files {
		if f.Path != cycle {
			files = append(files, f)
		}
	}
	settings.Files = files
	return nil
}

// The provisioner stays alive while its agent and companion processes stop.
// Lifecycle commands are authenticated with the manager's startup credential.
func authorizeLifecycleCredential(w http.ResponseWriter, r *http.Request) bool {
	expected := os.Getenv("PROVISIONER_TOKEN")
	actual := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if expected == "" || subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		http.Error(w, "unauthorized", 401)
		return false
	}
	return true
}

func (s *Server) authorizeLifecycle(w http.ResponseWriter, r *http.Request) bool {
	s.mu.RLock()
	direct := s.activeSettings != nil && s.activeSettings.ParentRuntime != nil && s.activeSettings.ParentRuntime.Enabled
	s.mu.RUnlock()
	if direct {
		http.Error(w, "direct runner lifecycle required", http.StatusForbidden)
		return false
	}
	if !authorizeLifecycleCredential(w, r) {
		return false
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return false
	}
	return true
}
func (s *Server) pauseAgent(ctx context.Context) error {
	s.mu.Lock()
	cancel, exited, provisionDone := s.agentCancel, s.agentExited, s.provisionDone
	if cancel == nil {
		s.mu.Unlock()
		return fmt.Errorf("no agent lifecycle exists")
	}
	s.status, s.message, s.errorCode = statusStopping, "", ""
	cancel()
	s.mu.Unlock()
	if provisionDone != nil {
		select {
		case <-provisionDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if exited != nil {
		select {
		case <-exited:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	workersDone := make(chan struct{})
	go func() { s.agentWorkers.Wait(); close(workersDone) }()
	select {
	case <-workersDone:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.setStatus(Status("paused"), "")
	return nil
}

// PrepareForTermination stops the agent and waits for its companion workers to
// flush before the provisioner snapshots PVC-backed state on SIGTERM.
func (s *Server) PrepareForTermination(ctx context.Context) error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.pauseAgent(ctx)
}
func (s *Server) handlePauseAgent(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeLifecycle(w, r) {
		return
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if err := s.pauseAgent(r.Context()); err != nil {
		http.Error(w, "agent could not be stopped", 503)
		return
	}
	w.WriteHeader(204)
}
func (s *Server) handleRestartAgent(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeLifecycle(w, r) {
		return
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	var settings sessionsettings.SessionSettings
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&settings); err != nil || settings.RestartID == "" {
		http.Error(w, "invalid settings", 400)
		return
	}
	s.mu.RLock()
	old, id, status, done := s.activeSettings, s.restartID, s.status, s.provisionDone
	s.mu.RUnlock()
	if id == settings.RestartID && (status == StatusReady || status == StatusProvisioning) {
		w.WriteHeader(202)
		return
	}
	if status == StatusProvisioning {
		http.Error(w, "agent is provisioning", http.StatusServiceUnavailable)
		return
	}
	// A timed-out pause can leave setup unwinding. Wait for it to stop
	// mutating the active settings before validating the next request.
	if status == statusStopping && done != nil {
		select {
		case <-done:
		case <-r.Context().Done():
			http.Error(w, "agent could not be stopped", http.StatusServiceUnavailable)
			return
		}
	}
	if err := sessionsettings.ValidateRestart(old, &settings); err != nil {
		http.Error(w, err.Error(), 422)
		return
	}
	if old.Session.ID != settings.Session.ID {
		http.Error(w, "session identity changed", 422)
		return
	}
	if err := s.pauseAgent(r.Context()); err != nil {
		http.Error(w, "agent could not be stopped", 503)
		return
	}
	settings.Restart = true
	settings.RestartInPlace = !old.Paused
	settings.Paused = false
	parent := s.serverCtx
	if parent == nil {
		parent = context.Background()
	}
	s.runProvision(parent, &settings)
	if s.GetStatus() != StatusReady {
		http.Error(w, "agent restart failed", 503)
		return
	}
	w.WriteHeader(202)
}
