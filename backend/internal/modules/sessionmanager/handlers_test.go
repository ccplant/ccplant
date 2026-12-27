package sessionmanager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type proxyTestSession struct{ addr string }

func (s *proxyTestSession) ID() string                    { return "remote-1" }
func (s *proxyTestSession) Addr() string                  { return s.addr }
func (s *proxyTestSession) UserID() string                { return "user" }
func (s *proxyTestSession) Scope() entities.ResourceScope { return entities.ScopeUser }
func (s *proxyTestSession) TeamID() string                { return "" }
func (s *proxyTestSession) Tags() map[string]string       { return nil }
func (s *proxyTestSession) Status() string                { return "running" }
func (s *proxyTestSession) StartedAt() time.Time          { return time.Time{} }
func (s *proxyTestSession) UpdatedAt() time.Time          { return time.Time{} }
func (s *proxyTestSession) LastMessageAt() time.Time      { return time.Time{} }
func (s *proxyTestSession) Description() string           { return "" }
func (s *proxyTestSession) Cancel()                       {}
func (s *proxyTestSession) Annotations() entities.SessionAnnotations {
	return entities.SessionAnnotations{}
}
func (s *proxyTestSession) Request() *entities.RunServerRequest { return nil }

type proxyTestManager struct {
	session     entities.Session
	deletedID   string
	suspendedID string
	resumedID   string
	preparedID  string
}

func (m *proxyTestManager) PrepareSessionResume(_ context.Context, id string, _ *sessionsettings.SessionSettings) error {
	m.preparedID = id
	return nil
}

func (m *proxyTestManager) CreateSession(context.Context, string, *entities.RunServerRequest, []byte) (entities.Session, error) {
	return nil, nil
}
func (m *proxyTestManager) GetSession(id string) entities.Session {
	if id == "remote-1" {
		return m.session
	}
	return nil
}
func (m *proxyTestManager) ListSessions(entities.SessionFilter) []entities.Session { return nil }
func (m *proxyTestManager) DeleteSession(id string) error {
	m.deletedID = id
	return nil
}
func (m *proxyTestManager) SendMessage(context.Context, string, string) error { return nil }
func (m *proxyTestManager) StopAgent(context.Context, string) error           { return nil }
func (m *proxyTestManager) GetMessages(context.Context, string) ([]repositories.Message, error) {
	return nil, nil
}
func (m *proxyTestManager) Shutdown(time.Duration) error { return nil }
func (m *proxyTestManager) OperationalStatus(context.Context, []string) (map[string]interface{}, error) {
	return map[string]interface{}{}, nil
}
func (m *proxyTestManager) OperationalLogs(context.Context, string, string, int) ([]string, string, error) {
	return nil, "", nil
}
func (m *proxyTestManager) SuspendSession(_ context.Context, id string) error {
	m.suspendedID = id
	return nil
}
func (m *proxyTestManager) EnsureSessionWorkload(_ context.Context, id string) (entities.Session, bool, error) {
	m.resumedID = id
	return m.session, true, nil
}

func TestSuspendSessionUsesManagerPolicy(t *testing.T) {
	const secret = "test-secret"
	manager := &proxyTestManager{session: &proxyTestSession{}}
	e := echo.New()
	if err := NewHandlers(manager, secret).RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/sessions/remote-1/suspend"
	body := []byte(`{"session":{"user_id":"user","scope":"user"}}`)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(http.MethodPost, path, ts, body)))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || manager.suspendedID != "remote-1" {
		t.Fatalf("status=%d suspended=%q body=%s", rec.Code, manager.suspendedID, rec.Body.String())
	}
}

func TestDeleteOperationalRunnerUsesCompleteSessionDeletion(t *testing.T) {
	const secret = "test-secret"
	manager := &proxyTestManager{session: &proxyTestSession{}}
	e := echo.New()
	if err := NewHandlers(manager, secret).RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	path := "/internal/esm-management/runners/runner-a"
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(http.MethodDelete, path, ts, nil)))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || manager.deletedID != "runner-a" {
		t.Fatalf("status=%d deleted=%q body=%s", rec.Code, manager.deletedID, rec.Body.String())
	}
}

func TestSuspendSessionRejectsMissingResumeSettingsWithoutStoppingWorkload(t *testing.T) {
	const secret = "test-secret"
	manager := &proxyTestManager{session: &proxyTestSession{}}
	e := echo.New()
	if err := NewHandlers(manager, secret).RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/sessions/remote-1/suspend"
	req := httptest.NewRequest(http.MethodPost, path, nil)
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(http.MethodPost, path, ts, nil)))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || manager.suspendedID != "" {
		t.Fatalf("status=%d suspended=%q body=%s", rec.Code, manager.suspendedID, rec.Body.String())
	}
}

func TestSuspendSessionPersistsParentSettings(t *testing.T) {
	const secret = "test-secret"
	manager := &proxyTestManager{session: &proxyTestSession{}}
	e := echo.New()
	if err := NewHandlers(manager, secret).RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/sessions/remote-1/suspend"
	body := []byte(`{"session":{"user_id":"user","scope":"user"}}`)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(http.MethodPost, path, ts, body)))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || manager.preparedID != "remote-1" || manager.suspendedID != "remote-1" {
		t.Fatalf("status=%d prepared=%q suspended=%q body=%s", rec.Code, manager.preparedID, manager.suspendedID, rec.Body.String())
	}
}

func TestResumeSessionEnsuresWorkload(t *testing.T) {
	const secret = "test-secret"
	manager := &proxyTestManager{session: &proxyTestSession{}}
	e := echo.New()
	if err := NewHandlers(manager, secret).RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/sessions/remote-1/resume"
	req := httptest.NewRequest(http.MethodPost, path, nil)
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(http.MethodPost, path, ts, nil)))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || manager.resumedID != "remote-1" {
		t.Fatalf("status=%d resumed=%q body=%s", rec.Code, manager.resumedID, rec.Body.String())
	}
}

func TestProxySessionUsesParentCompatiblePathAndPreservesQuery(t *testing.T) {
	var gotPath, gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("data: ready\n\n"))
	}))
	defer upstream.Close()

	const secret = "test-secret"
	e := echo.New()
	h := NewHandlers(&proxyTestManager{session: &proxyTestSession{addr: upstream.URL}}, secret)
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}

	path := "/remote-1/events?since=7"
	req := httptest.NewRequest(http.MethodGet, path, nil)
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(http.MethodGet, path, ts, nil)))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/events" || gotQuery != "since=7" {
		t.Fatalf("upstream request = %s?%s", gotPath, gotQuery)
	}
	if rec.Body.String() != "data: ready\n\n" {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

type sandboxDomainTestManager struct {
	repositories.SessionManager
	called string
}

func (m *sandboxDomainTestManager) GetSession(string) entities.Session { return &proxyTestSession{} }

func (m *sandboxDomainTestManager) GetSessionSandboxDomains(_ context.Context, id string) (*repositories.SandboxDomains, error) {
	m.called = id
	return &repositories.SandboxDomains{Allowed: []string{"ok.example"}, Denied: []string{"audit.example"}}, nil
}

func TestSandboxDomainsRouteRequiresHMACAndReadsRuntime(t *testing.T) {
	const secret = "test-secret"
	manager := &sandboxDomainTestManager{}
	e := echo.New()
	if err := NewHandlers(manager, secret).RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/sessions/remote-1/sandbox-domains"
	unsignedRecorder := httptest.NewRecorder()
	e.ServeHTTP(unsignedRecorder, httptest.NewRequest(http.MethodGet, path, nil))
	if unsignedRecorder.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned status = %d, want %d", unsignedRecorder.Code, http.StatusUnauthorized)
	}

	req := httptest.NewRequest(http.MethodGet, path, nil)
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(req.Method, path, ts, nil)))
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if manager.called != "remote-1" {
		t.Fatalf("runtime ID = %q, want remote-1", manager.called)
	}
	var response repositories.SandboxDomains
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Denied) != 1 || response.Denied[0] != "audit.example" {
		t.Fatalf("response = %#v", response)
	}
}

func TestProxySessionRequiresHMAC(t *testing.T) {
	e := echo.New()
	h := NewHandlers(&proxyTestManager{}, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/remote-1/status", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestSessionProxyTargetRoutesHerdrRPCToProvisioner(t *testing.T) {
	target, err := url.Parse("http://[2001:db8::1]:8080")
	if err != nil {
		t.Fatal(err)
	}

	herdrTarget := sessionProxyTarget(target, "herdr/rpc")
	if got, want := herdrTarget.String(), "http://[2001:db8::1]:9001"; got != want {
		t.Fatalf("herdr target = %q, want %q", got, want)
	}
	if got, want := target.String(), "http://[2001:db8::1]:8080"; got != want {
		t.Fatalf("original target mutated: got %q, want %q", got, want)
	}
	if got := sessionProxyTarget(target, "rpc"); got != target {
		t.Fatal("ordinary runtime endpoint should keep its original target")
	}
}

func TestRuntimeCatchAllDoesNotShadowPreviouslyRegisteredInternalRoute(t *testing.T) {
	e := echo.New()
	e.GET("/internal/session-state/:sessionId/download-url", func(c echo.Context) error {
		return c.NoContent(http.StatusNoContent)
	})
	h := NewHandlers(&proxyTestManager{}, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/internal/session-state/session-1/download-url", nil)
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusNoContent, rec.Body.String())
	}
}

func TestRuntimeHMACMiddlewareDoesNotWrapUnmatchedInternalRoute(t *testing.T) {
	e := echo.New()
	h := NewHandlers(&proxyTestManager{}, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/internal/session-state/session-1/download-url", nil)
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

type authTestManager struct {
	proxyTestManager
	started   []codexauth.WorkloadRequest
	cancelled []string
	startErr  error
}

func (m *authTestManager) StartCodexDeviceAuth(_ context.Context, request codexauth.WorkloadRequest) error {
	if m.startErr != nil {
		return m.startErr
	}
	m.started = append(m.started, request)
	return nil
}

func (m *authTestManager) CancelCodexDeviceAuth(_ context.Context, attemptID string) error {
	m.cancelled = append(m.cancelled, attemptID)
	return nil
}

func signedCodexAuthRequest(method, path string, body []byte) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	ts := hmacutil.NowTimestamp()
	req.Header.Set(hmacutil.TimestampHeader, ts)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte("test-secret"), hmacutil.BuildMessage(method, path, ts, body)))
	return req
}

func TestStartCodexDeviceAuthCreatesWorkload(t *testing.T) {
	manager := &authTestManager{}
	e := echo.New()
	h := NewHandlers(manager, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	expiresAt := time.Now().Add(10 * time.Minute)
	body, _ := json.Marshal(codexauth.WorkloadRequest{
		AttemptID: "cda-0123456789abcdef", CallbackURL: "https://api.example.internal/internal/codex-device-auth",
		Token: "bootstrap-token", ExpiresAt: expiresAt,
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, signedCodexAuthRequest(http.MethodPost, "/api/v1/codex-device-auth", body))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(manager.started) != 1 || manager.started[0].AttemptID != "cda-0123456789abcdef" {
		t.Fatalf("started = %#v", manager.started)
	}
}

func TestCancelCodexDeviceAuthRemovesWorkload(t *testing.T) {
	manager := &authTestManager{}
	e := echo.New()
	h := NewHandlers(manager, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, signedCodexAuthRequest(http.MethodDelete, "/api/v1/codex-device-auth/cda-0123456789abcdef", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(manager.cancelled) != 1 || manager.cancelled[0] != "cda-0123456789abcdef" {
		t.Fatalf("cancelled = %#v", manager.cancelled)
	}
}

func TestCodexDeviceAuthRequiresHMAC(t *testing.T) {
	e := echo.New()
	h := NewHandlers(&authTestManager{}, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/codex-device-auth", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestCodexDeviceAuthRejectsIncompleteRequest(t *testing.T) {
	e := echo.New()
	h := NewHandlers(&authTestManager{}, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(codexauth.WorkloadRequest{AttemptID: "cda-only"})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, signedCodexAuthRequest(http.MethodPost, "/api/v1/codex-device-auth", body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestCodexDeviceAuthWithoutLauncherIsNotImplemented(t *testing.T) {
	e := echo.New()
	h := NewHandlers(&proxyTestManager{}, "test-secret")
	if err := h.RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(codexauth.WorkloadRequest{
		AttemptID: "cda-0123456789abcdef", CallbackURL: "https://api.example.internal/internal/codex-device-auth",
		Token: "bootstrap-token", ExpiresAt: time.Now().Add(10 * time.Minute),
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, signedCodexAuthRequest(http.MethodPost, "/api/v1/codex-device-auth", body))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

type pooledRestartTestManager struct {
	proxyTestManager
	currentID string
	nextID    string
	paused    bool
}

func (m *pooledRestartTestManager) CurrentSessionSettings(context.Context, string) (*sessionsettings.SessionSettings, error) {
	return nil, nil
}
func (m *pooledRestartTestManager) ValidateSessionRestart(context.Context, string, *sessionsettings.SessionSettings) error {
	return fmt.Errorf("missing manager settings")
}
func (m *pooledRestartTestManager) ValidateSessionRestartWithCurrent(_ context.Context, id string, current, next *sessionsettings.SessionSettings) error {
	if id != "remote-1" {
		return fmt.Errorf("wrong runtime ID")
	}
	m.currentID, m.nextID = current.Session.ID, next.Session.ID
	return sessionsettings.ValidateRestart(current, next)
}
func (m *pooledRestartTestManager) RestartSession(context.Context, string, string, *sessionsettings.SessionSettings) error {
	return nil
}
func (m *pooledRestartTestManager) PauseSession(context.Context, string) error {
	if m.preparedID != "remote-1" {
		return fmt.Errorf("settings not preserved before pause")
	}
	m.paused = true
	return nil
}
func TestPooledRestartRoutesUseParentCurrentSettings(t *testing.T) {
	const secret = "test-secret"
	m := &pooledRestartTestManager{}
	e := echo.New()
	if err := NewHandlers(m, secret).RegisterRoutes(e); err != nil {
		t.Fatal(err)
	}
	current := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ID: "public-1", AgentType: "codex-acp"}}
	next := *current
	for _, tc := range []struct {
		action  string
		payload interface{}
	}{
		{"restart/validate", sessionsettings.RestartValidationRequest{SessionSettings: &next, CurrentSettings: current}},
		{"pause", current},
	} {
		body, _ := json.Marshal(tc.payload)
		path := "/api/v1/sessions/remote-1/" + tc.action
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		ts := hmacutil.NowTimestamp()
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hmacutil.TimestampHeader, ts)
		req.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(secret), hmacutil.BuildMessage(req.Method, path, ts, body)))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != 204 {
			t.Fatalf("%s: status=%d body=%s", tc.action, rec.Code, rec.Body.String())
		}
	}
	if m.currentID != "public-1" || m.nextID != "public-1" || !m.paused {
		t.Fatal("lost current settings or pause")
	}
}
