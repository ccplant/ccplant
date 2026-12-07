package provisioner

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestPauseAgentWaitsForProcessAndCredentialWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan struct{})
	provisionDone := make(chan struct{})
	close(provisionDone)
	s := New(0, "")
	s.agentCancel = cancel
	s.agentExited = exited
	s.provisionDone = provisionDone
	var completed atomic.Bool
	s.agentWorkers.Add(1)
	go func() {
		<-ctx.Done()
		close(exited)
		time.Sleep(10 * time.Millisecond)
		completed.Store(true)
		s.agentWorkers.Done()
	}()
	if err := s.pauseAgent(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !completed.Load() || s.GetStatus() != Status("paused") {
		t.Fatal("pause returned before runtime stopped")
	}
}
func TestPausedSettingsDoNotStartAgentAfterPodReplacement(t *testing.T) {
	s := New(0, "")
	s.runProvision(context.Background(), &sessionsettings.SessionSettings{Paused: true, Session: sessionsettings.SessionMeta{AgentType: "codex-acp"}})
	if s.GetStatus() != Status("paused") {
		t.Fatalf("status=%s", s.GetStatus())
	}
	if err := s.pauseAgent(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func TestLifecycleEndpointRequiresManagerCredential(t *testing.T) {
	derived := testSessionControlToken("manager-secret", "session-a")
	t.Setenv("PROVISIONER_TOKEN", derived)
	for _, path := range []string{"/pause", "/restart"} {
		s := New(0, "")
		for name, token := range map[string]string{
			"empty":         "",
			"master":        "manager-secret",
			"other-session": testSessionControlToken("manager-secret", "session-b"),
			"tampered":      derived + "x",
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, path, nil)
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				res := httptest.NewRecorder()
				if path == "/pause" {
					s.handlePauseAgent(res, req)
				} else {
					s.handleRestartAgent(res, req)
				}
				if res.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d", res.Code)
				}
				for _, secret := range []string{"manager-secret", derived, token} {
					if secret != "" && strings.Contains(res.Body.String(), secret) {
						t.Fatal("lifecycle response exposed a credential")
					}
				}
			})
		}
		if path == "/pause" {
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Authorization", "Bearer "+derived)
			res := httptest.NewRecorder()
			s.handlePauseAgent(res, req)
			if res.Code == http.StatusUnauthorized {
				t.Fatal("correct session-derived credential was rejected")
			}
		}
	}
}

func testSessionControlToken(masterKey, sessionID string) string {
	mac := hmac.New(sha256.New, []byte(masterKey))
	_, _ = mac.Write([]byte("session-control-auth:v1\x00"))
	_, _ = mac.Write([]byte(sessionID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
func TestProvisionFailureBeforeRestoreRecordsAbortedMarker(t *testing.T) {
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
	}))
	defer parent.Close()
	for _, restartInPlace := range []bool{false, true} {
		t.Setenv("TMPDIR", t.TempDir())
		s := New(0, "")
		s.runProvision(context.Background(), &sessionsettings.SessionSettings{
			RestartInPlace: restartInPlace,
			Session:        sessionsettings.SessionMeta{ID: "session-1", AgentType: "codex-acp"},
			ParentRuntime:  &sessionsettings.ParentRuntimeConfig{Enabled: true, Endpoint: parent.URL, SessionID: "session-1", Generation: 1},
		})
		if s.GetStatus() != StatusError {
			t.Fatalf("restart_in_place=%v status=%s", restartInPlace, s.GetStatus())
		}
		_, err := os.Stat(sessionProvisionAbortedMarkerPath("session-1"))
		if restartInPlace != os.IsNotExist(err) {
			t.Fatalf("restart_in_place=%v aborted marker stat err=%v", restartInPlace, err)
		}
		want := errSessionSetupFailed
		if restartInPlace {
			want = errSessionSetupInProgress
		}
		if err := sessionSetupCheckpointError("session-1"); !errors.Is(err, want) {
			t.Fatalf("restart_in_place=%v checkpoint err=%v, want %v", restartInPlace, err, want)
		}
	}
}
func TestProvisionClearsStaleAbortedMarker(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	if err := os.WriteFile(sessionProvisionAbortedMarkerPath("session-1"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(0, "")
	s.runProvision(context.Background(), &sessionsettings.SessionSettings{
		Paused:  true,
		Session: sessionsettings.SessionMeta{ID: "session-1", AgentType: "codex-acp"},
	})
	if _, err := os.Stat(sessionProvisionAbortedMarkerPath("session-1")); !os.IsNotExist(err) {
		t.Fatalf("stale aborted marker survived: %v", err)
	}
}
func TestScheduleSessionSuspendFromReadyUsesSessionControlToken(t *testing.T) {
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "")
	var gotPath, gotAuth string
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer manager.Close()
	t.Setenv("PROVISIONER_LOCAL_PROXY_URL", manager.URL)
	t.Setenv("PROVISIONER_PROXY_URL", "http://parent.invalid")
	t.Setenv("PROVISIONER_TOKEN", "provisioner-token")
	t.Setenv("SESSION_CONTROL_TOKEN", "control-token")
	t.Setenv("AGENTAPI_SESSION_ID", "runner-1")
	if err := scheduleSessionSuspendFromReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/internal/session-state/runner-1/suspend" || gotAuth != "Bearer control-token" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
}

func TestRetryScheduleSessionSuspendFromReadyStopsWhenUnsupported(t *testing.T) {
	var attempts atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer manager.Close()
	t.Setenv("PROVISIONER_LOCAL_PROXY_URL", manager.URL)
	t.Setenv("SESSION_CONTROL_TOKEN", "control-token")
	t.Setenv("AGENTAPI_SESSION_ID", "session-1")
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "")

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	retryScheduleSessionSuspendFromReady(ctx, "session-1", time.Millisecond, time.Millisecond)
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}

func TestRetryScheduleSessionSuspendFromReadyRecoversAfterTransientFailure(t *testing.T) {
	var attempts atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer manager.Close()
	t.Setenv("PROVISIONER_LOCAL_PROXY_URL", manager.URL)
	t.Setenv("SESSION_CONTROL_TOKEN", "control-token")
	t.Setenv("AGENTAPI_SESSION_ID", "session-1")
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "")

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	retryScheduleSessionSuspendFromReady(ctx, "session-1", time.Millisecond, time.Millisecond)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
}

func TestRetryScheduleSessionSuspendFromReadyStopsWhenProvisioningStops(t *testing.T) {
	var attempts atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer manager.Close()
	t.Setenv("PROVISIONER_LOCAL_PROXY_URL", manager.URL)
	t.Setenv("SESSION_CONTROL_TOKEN", "control-token")
	t.Setenv("AGENTAPI_SESSION_ID", "session-1")
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		retryScheduleSessionSuspendFromReady(ctx, "session-1", time.Hour, time.Hour)
	}()

	deadline := time.After(time.Second)
	for attempts.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("initial suspend request was not attempted")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("retry loop did not stop after context cancellation")
	}
}

func TestExitedAgentCannotPublishReady(t *testing.T) {
	s := New(0, "")
	if !s.claimProvisioning() {
		t.Fatal("initial claim failed")
	}
	s.recordAgentExit(nil)
	if s.publishAgentReady(context.Background()) || s.GetStatus() == StatusReady {
		t.Fatal("an exited process published ready after its successful probe")
	}
}

func TestPauseRevokesReadyBeforeCancellationCompletes(t *testing.T) {
	s := New(0, "")
	s.status = StatusReady
	s.agentExited = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.agentCancel = cancel
	done := make(chan error, 1)
	go func() { done <- s.pauseAgent(context.Background()) }()
	<-ctx.Done()
	got := s.GetStatus()
	close(s.agentExited)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got != statusStopping {
		t.Fatalf("status during cancellation = %s", got)
	}
}
