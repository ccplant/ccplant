package controllers_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
	"golang.org/x/crypto/nacl/box"
)

// ----------------------------------------------------------------------------
// Fakes
// ----------------------------------------------------------------------------

type fakeSession struct {
	id            string
	addr          string
	userID        string
	scope         entities.ResourceScope
	teamID        string
	tags          map[string]string
	status        string
	statusMessage string
	startedAt     time.Time
	updatedAt     time.Time
	description   string
	request       *entities.RunServerRequest
}

func (s *fakeSession) ID() string                          { return s.id }
func (s *fakeSession) Addr() string                        { return s.addr }
func (s *fakeSession) UserID() string                      { return s.userID }
func (s *fakeSession) Scope() entities.ResourceScope       { return s.scope }
func (s *fakeSession) TeamID() string                      { return s.teamID }
func (s *fakeSession) Tags() map[string]string             { return s.tags }
func (s *fakeSession) Status() string                      { return s.status }
func (s *fakeSession) StatusMessage() string               { return s.statusMessage }
func (s *fakeSession) StartedAt() time.Time                { return s.startedAt }
func (s *fakeSession) UpdatedAt() time.Time                { return s.updatedAt }
func (s *fakeSession) LastMessageAt() time.Time            { return s.updatedAt }
func (s *fakeSession) Description() string                 { return s.description }
func (s *fakeSession) Cancel()                             {}
func (s *fakeSession) Request() *entities.RunServerRequest { return s.request }
func (s *fakeSession) SetStatusSilent(status string)       { s.status = status }

// fakeSessionManager implements repositories.SessionManager for tests.
type fakeSessionManager struct {
	sessions   map[string]*fakeSession
	deletedIDs []string
	calls      []string
}

func (m *fakeSessionManager) GetSession(id string) entities.Session {
	s, ok := m.sessions[id]
	if !ok {
		return nil
	}
	return s
}

func (m *fakeSessionManager) ListSessions(filter entities.SessionFilter) []entities.Session {
	out := make([]entities.Session, 0)
	for _, s := range m.sessions {
		if filter.UserID != "" && s.userID != filter.UserID {
			continue
		}
		out = append(out, s)
	}
	return out
}

// Stubs to satisfy repositories.SessionManager interface.
func (m *fakeSessionManager) CreateSession(_ context.Context, _ string, _ *entities.RunServerRequest, _ []byte) (entities.Session, error) {
	return nil, nil
}
func (m *fakeSessionManager) DeleteSession(id string) error {
	m.deletedIDs = append(m.deletedIDs, id)
	return nil
}
func (m *fakeSessionManager) SendMessage(_ context.Context, _ string, _ string) error {
	m.calls = append(m.calls, "send")
	return nil
}
func (m *fakeSessionManager) StopAgent(_ context.Context, _ string) error {
	m.calls = append(m.calls, "stop")
	return nil
}
func (m *fakeSessionManager) GetMessages(_ context.Context, _ string) ([]repositories.Message, error) {
	return nil, nil
}
func (m *fakeSessionManager) Shutdown(_ time.Duration) error { return nil }

// testSessionManagerProvider adapts fakeSessionManager to controllers.SessionManagerProvider.
type testSessionManagerProvider struct {
	mgr *fakeSessionManager
}

func (p *testSessionManagerProvider) GetSessionManager() repositories.SessionManager {
	return p.mgr
}

// fakeSessionCreator tracks CreateSession and DeleteSessionByID calls.
type fakeSessionCreator struct {
	created            []string
	deleted            []string
	deletedAllocations []string
}

type fakeACPRouteRepo struct {
	route *repositories.SessionRoute
}

func (r *fakeACPRouteRepo) Save(_ context.Context, route *repositories.SessionRoute) error {
	r.route = route
	return nil
}
func (r *fakeACPRouteRepo) Get(_ context.Context, sessionID string) (*repositories.SessionRoute, error) {
	if r.route != nil && r.route.SessionID == sessionID {
		return r.route, nil
	}
	return nil, nil
}
func (r *fakeACPRouteRepo) List(_ context.Context, owner string) ([]*repositories.SessionRoute, error) {
	if r.route != nil && (owner == "" || owner == r.route.UserID) {
		return []*repositories.SessionRoute{r.route}, nil
	}
	return nil, nil
}
func (r *fakeACPRouteRepo) Delete(context.Context, string) error { return nil }

func (c *fakeSessionCreator) CreateSession(_ context.Context, sessionID string, req entities.StartRequest, userID, userRole string, teams []string) (entities.Session, error) {
	c.created = append(c.created, sessionID)
	return &fakeSession{id: sessionID, userID: userID, scope: req.Scope, status: "running"}, nil
}

func (c *fakeSessionCreator) DeleteSessionByID(sessionID string) error {
	c.deleted = append(c.deleted, sessionID)
	return nil
}

func (c *fakeSessionCreator) DeleteSessionPoolAllocation(_ context.Context, sessionID string) error {
	c.deletedAllocations = append(c.deletedAllocations, sessionID)
	return nil
}

// ----------------------------------------------------------------------------
// Test helpers
// ----------------------------------------------------------------------------

func newEchoWithACP(sessions map[string]*fakeSession) (*echo.Echo, *controllers.ACPController, *fakeSessionCreator) {
	e := echo.New()
	if sessions == nil {
		sessions = map[string]*fakeSession{}
	}
	mgr := &fakeSessionManager{sessions: sessions}
	creator := &fakeSessionCreator{}
	provider := &testSessionManagerProvider{mgr: mgr}
	ctrl := controllers.NewACPController(provider, creator)
	return e, ctrl, creator
}

func rpcBody(method string, params interface{}) string {
	p, _ := json.Marshal(params)
	return `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + string(p) + `}`
}

func setupEchoContext(e *echo.Echo, method, path, body string, userID string) (echo.Context, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	authzCtx := &auth.AuthorizationContext{
		PersonalScope: auth.PersonalScopeAuth{
			UserID:    userID,
			CanCreate: true,
			CanRead:   true,
		},
	}
	c.Set("authz_context", authzCtx)
	authenticateSessionFixture(c)
	return c, rec
}

func parseRPCResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response: %v\nbody: %s", err, rec.Body.String())
	}
	return resp
}

// ----------------------------------------------------------------------------
// Tests: initialize
// ----------------------------------------------------------------------------

func TestACPController_Initialize(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody("initialize", map[string]string{}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("HandleRPC error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	resp := parseRPCResponse(t, rec)
	if resp["jsonrpc"] != "2.0" {
		t.Errorf("expected jsonrpc=2.0, got %v", resp["jsonrpc"])
	}

	result, ok := resp["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("result is not an object: %v", resp["result"])
	}
	if result["protocolVersion"] != "2025-01-15" {
		t.Errorf("unexpected protocolVersion: %v", result["protocolVersion"])
	}

	caps := result["capabilities"].(map[string]interface{})
	sessionCaps := caps["sessionCapabilities"].(map[string]interface{})
	for _, key := range []string{"list", "close", "resume", "loadSession"} {
		if sessionCaps[key] != true {
			t.Errorf("expected sessionCapabilities.%s=true, got %v", key, sessionCaps[key])
		}
	}
}

// ----------------------------------------------------------------------------
// Tests: session/list
// ----------------------------------------------------------------------------

func TestACPController_SessionList_Empty(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody("session/list", map[string]string{}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	result := resp["result"].(map[string]interface{})
	sessions := result["sessions"].([]interface{})
	if len(sessions) != 0 {
		t.Errorf("expected 0 sessions, got %d", len(sessions))
	}
	if _, hasNext := result["nextCursor"]; hasNext {
		t.Error("should not have nextCursor on empty result")
	}
}

func TestACPController_SessionList_ReturnsACPFields(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	s := &fakeSession{
		id:          "sess-1",
		userID:      "user1",
		scope:       entities.ScopeUser,
		tags:        map[string]string{"cwd": "/project"},
		status:      "running",
		description: "test session",
		updatedAt:   now,
	}
	e, ctrl, _ := newEchoWithACP(map[string]*fakeSession{"sess-1": s})
	c, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody("session/list", map[string]string{}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	result := resp["result"].(map[string]interface{})
	sessions := result["sessions"].([]interface{})
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}

	sess := sessions[0].(map[string]interface{})
	if sess["sessionId"] != "sess-1" {
		t.Errorf("unexpected sessionId: %v", sess["sessionId"])
	}
	if sess["cwd"] != "/project" {
		t.Errorf("unexpected cwd: %v", sess["cwd"])
	}
	if sess["title"] != "test session" {
		t.Errorf("unexpected title: %v", sess["title"])
	}

	meta := sess["_meta"].(map[string]interface{})
	if meta["status"] != "running" {
		t.Errorf("unexpected status in _meta: %v", meta["status"])
	}
	if meta["scope"] != "user" {
		t.Errorf("unexpected scope in _meta: %v", meta["scope"])
	}
}

func TestACPController_SessionList_NoNextCursorWhenFewResults(t *testing.T) {
	sessions := map[string]*fakeSession{}
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("sess-%d", i)
		sessions[id] = &fakeSession{id: id, userID: "user1", scope: entities.ScopeUser, status: "running", updatedAt: time.Now()}
	}
	e, ctrl, _ := newEchoWithACP(sessions)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody("session/list", map[string]string{}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	result := resp["result"].(map[string]interface{})
	if _, hasNext := result["nextCursor"]; hasNext {
		t.Error("should not have nextCursor when fewer than limit sessions")
	}
}

// ----------------------------------------------------------------------------
// Tests: session/close
// ----------------------------------------------------------------------------

func TestACPController_SessionClose_OK(t *testing.T) {
	s := &fakeSession{
		id:     "sess-del",
		userID: "user1",
		scope:  entities.ScopeUser,
		status: "running",
	}
	e, ctrl, creator := newEchoWithACP(map[string]*fakeSession{"sess-del": s})
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/close", map[string]string{"sessionId": "sess-del"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	resp := parseRPCResponse(t, rec)
	if resp["error"] != nil {
		t.Errorf("unexpected error in response: %v", resp["error"])
	}
	if len(creator.deleted) != 1 || creator.deleted[0] != "sess-del" {
		t.Errorf("expected session deleted, got: %v", creator.deleted)
	}
}

func TestACPController_SessionClose_NotFound(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/close", map[string]string{"sessionId": "nonexistent"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	rpcErr := resp["error"].(map[string]interface{})
	if rpcErr["code"].(float64) != -32602 {
		t.Errorf("expected -32602, got %v", rpcErr["code"])
	}
}

func TestACPController_SessionClose_MissingSessionId(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/close", map[string]string{}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	rpcErr := resp["error"].(map[string]interface{})
	if rpcErr["code"].(float64) != -32602 {
		t.Errorf("expected -32602, got %v", rpcErr["code"])
	}
}

// ----------------------------------------------------------------------------
// Tests: session/resume
// ----------------------------------------------------------------------------

func TestACPController_SessionResume_Running(t *testing.T) {
	s := &fakeSession{id: "sess-run", userID: "user1", scope: entities.ScopeUser, status: "running"}
	e, ctrl, _ := newEchoWithACP(map[string]*fakeSession{"sess-run": s})
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/resume", map[string]string{"sessionId": "sess-run"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	if resp["error"] != nil {
		t.Errorf("unexpected error: %v", resp["error"])
	}
}

func TestACPController_SessionResume_Stable(t *testing.T) {
	s := &fakeSession{id: "sess-stable", userID: "user1", scope: entities.ScopeUser, status: "stable"}
	e, ctrl, _ := newEchoWithACP(map[string]*fakeSession{"sess-stable": s})
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/resume", map[string]string{"sessionId": "sess-stable"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	if resp["error"] != nil {
		t.Errorf("unexpected error: %v", resp["error"])
	}
}

func TestACPController_SessionResume_Stopped(t *testing.T) {
	s := &fakeSession{id: "sess-stopped", userID: "user1", scope: entities.ScopeUser, status: "stopped"}
	e, ctrl, _ := newEchoWithACP(map[string]*fakeSession{"sess-stopped": s})
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/resume", map[string]string{"sessionId": "sess-stopped"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	if resp["error"] == nil {
		t.Error("expected error for stopped session")
	}
}

func TestACPController_SessionResume_NotFound(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/resume", map[string]string{"sessionId": "ghost"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	rpcErr := resp["error"].(map[string]interface{})
	if rpcErr["code"].(float64) != -32602 {
		t.Errorf("expected -32602, got %v", rpcErr["code"])
	}
}

// ----------------------------------------------------------------------------
// Tests: session/load
// ----------------------------------------------------------------------------

func TestACPController_SessionLoad_OK(t *testing.T) {
	s := &fakeSession{id: "sess-load", userID: "user1", scope: entities.ScopeUser, status: "running"}
	e, ctrl, _ := newEchoWithACP(map[string]*fakeSession{"sess-load": s})
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/load", map[string]string{"sessionId": "sess-load"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	if resp["error"] != nil {
		t.Errorf("unexpected error: %v", resp["error"])
	}
}

func TestACPController_SessionLoad_NotFound(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("session/load", map[string]string{"sessionId": "ghost"}), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	if resp["error"] == nil {
		t.Error("expected error for nonexistent session")
	}
}

// ----------------------------------------------------------------------------
// Tests: error cases
// ----------------------------------------------------------------------------

func TestACPController_UnknownMethod(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	c, rec := setupEchoContext(e, http.MethodPost, "/acp",
		rpcBody("unknown/method", nil), "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	rpcErr := resp["error"].(map[string]interface{})
	if rpcErr["code"].(float64) != -32601 {
		t.Errorf("expected -32601, got %v", rpcErr["code"])
	}
}

func TestACPController_InvalidJsonrpcVersion(t *testing.T) {
	e, ctrl, _ := newEchoWithACP(nil)
	body := `{"jsonrpc":"1.0","id":1,"method":"initialize","params":{}}`
	c, rec := setupEchoContext(e, http.MethodPost, "/acp", body, "user1")

	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp := parseRPCResponse(t, rec)
	rpcErr := resp["error"].(map[string]interface{})
	if rpcErr["code"].(float64) != -32600 {
		t.Errorf("expected -32600, got %v", rpcErr["code"])
	}
}

type outboundACPTestTunnel struct{ target *url.URL }

func (t outboundACPTestTunnel) IsConnected(context.Context, string) bool { return true }
func (t outboundACPTestTunnel) Do(_ context.Context, _, _, _ string, req *http.Request) (*http.Response, error) {
	req.URL.Scheme = t.target.Scheme
	req.URL.Host = t.target.Host
	return http.DefaultClient.Do(req)
}

func TestACPController_BuiltInRPCUsesScopedOutboundRuntime(t *testing.T) {
	forwarded := make(chan string, 4)
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /session":
			_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": "bridge-session"})
		case http.MethodPost + " /rpc":
			var request struct {
				Method string `json:"method"`
				Params struct {
					SessionID string `json:"sessionId"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			forwarded <- request.Params.SessionID
			if request.Method == "_session/async_task/stop" {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"background work cannot be stopped"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]bool{"rewound": true}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer runtime.Close()
	runtimeURL, err := url.Parse(runtime.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := controllers.NewACPController(
		&testSessionManagerProvider{mgr: &fakeSessionManager{sessions: map[string]*fakeSession{}}},
		&fakeSessionCreator{},
		&fakeACPRouteRepo{route: &repositories.SessionRoute{
			SessionID: "built-in", RemoteSessionID: "built-in", Transport: repositories.SessionRouteTransportDirectRuntime,
			UserID: "user1", Scope: string(entities.ScopeUser),
		}},
	)
	ctrl.SetESMControlTunnel(outboundACPTestTunnel{target: runtimeURL})
	e := echo.New()
	for _, tc := range []struct {
		method string
		userID string
		params string
		want   string
	}{
		{"session/prompt", "user1", `"prompt":[]`, `"result"`},
		{"_session/rewind", "user2", `"cursorId":"before:1","confirmed":true`, `"permission denied"`},
		{"_session/rewind", "user1", `"cursorId":"before:1","confirmed":true`, `"rewound":true`},
		{"_session/async_task/stop", "user1", `"workType":"tool_call","asyncTaskId":"job"`, `"code":-32602`},
	} {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{"sessionId":"built-in",%s}}`, tc.method, tc.params)
		c, rec := setupEchoContext(e, http.MethodPost, "/acp", body, tc.userID)
		if err := ctrl.HandleRPC(c); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s for %s: status=%d body=%s", tc.method, tc.userID, rec.Code, rec.Body.String())
		}
		if tc.userID == "user2" {
			select {
			case id := <-forwarded:
				t.Fatalf("unauthorized rewind forwarded to %q", id)
			default:
			}
			continue
		}
		select {
		case id := <-forwarded:
			if id != "bridge-session" {
				t.Fatalf("%s forwarded with session ID %q", tc.method, id)
			}
		default:
			t.Fatalf("%s did not reach the bridge", tc.method)
		}
	}
}

func TestACPController_DirectRuntimeSSEUsesOutboundTunnel(t *testing.T) {
	const secret = "remote-sse-secret"
	requestSeen := make(chan struct{}, 1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/sse?view=browser" {
			t.Errorf("remote path = %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		ts := r.Header.Get(hmacutil.TimestampHeader)
		msg := hmacutil.BuildMessage(http.MethodGet, r.URL.RequestURI(), ts, nil)
		if err := hmacutil.ValidateTimestamp(ts); err != nil || !hmacutil.Verify([]byte(secret), msg, r.Header.Get("X-Hub-Signature-256")) {
			t.Error("remote SSE request did not contain a valid HMAC signature")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Last-Event-ID") != "4" {
			t.Errorf("Last-Event-ID = %q", r.Header.Get("Last-Event-ID"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "id: 5\nevent: message\ndata: {\"stream\":true}\n\n")
		w.(http.Flusher).Flush()
		requestSeen <- struct{}{}
		<-r.Context().Done()
	}))
	defer remote.Close()

	mgr := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	creator := &fakeSessionCreator{}
	ctrl := controllers.NewACPController(&testSessionManagerProvider{mgr: mgr}, creator, &fakeACPRouteRepo{route: &repositories.SessionRoute{
		SessionID: "proxy-session", RemoteSessionID: "remote-session", ManagerID: "manager-a",
		Transport: repositories.SessionRouteTransportDirectRuntime, HMACSecret: secret, UserID: "user1", Scope: string(entities.ScopeUser),
	}})
	remoteURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.SetESMControlTunnel(outboundACPTestTunnel{target: remoteURL})
	e := echo.New()
	e.GET("/acp", func(c echo.Context) error {
		c.Set("authz_context", &auth.AuthorizationContext{PersonalScope: auth.PersonalScopeAuth{UserID: "user1", CanRead: true}})
		authenticateSessionFixture(c)
		return ctrl.HandleSessionSSE(c)
	})
	proxy := httptest.NewServer(e)
	defer proxy.Close()

	req, err := http.NewRequest(http.MethodGet, proxy.URL+"/acp?view=browser", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Acp-Session-Id", "proxy-session")
	req.Header.Set("Last-Event-ID", "4")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("SSE response = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	scanner := bufio.NewScanner(resp.Body)
	lines := make([]string, 0, 3)
	for scanner.Scan() {
		if scanner.Text() != "" {
			lines = append(lines, scanner.Text())
		}
		if len(lines) == 3 {
			break
		}
	}
	if got := strings.Join(lines, "|"); got != `id: 5|event: message|data: {"stream":true}` {
		t.Fatalf("streamed event = %q", got)
	}
	select {
	case <-requestSeen:
	case <-time.After(time.Second):
		t.Fatal("remote SSE request was not observed")
	}
}

func TestACPController_GatewayAuthRequiresOwnerWithUpdatePermission(t *testing.T) {
	const method = "_ccplant/gateway_auth/start"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/session":
			_, _ = fmt.Fprint(w, `{"sessionId":"native"}`)
		case "/_ccplant/gateway-auth":
			var request struct {
				Params struct{ SessionID string }
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.Params.SessionID != "native" {
				t.Error("bridge did not receive its own session ID")
			}
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"status":"pending"}}`)
		default:
			t.Errorf("unexpected bridge path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer backend.Close()
	session := &fakeSession{
		id: "session", addr: strings.TrimPrefix(backend.URL, "http://"), userID: "owner",
		scope: entities.ScopeTeam, teamID: "org/team",
	}
	e, ctrl, _ := newEchoWithACP(map[string]*fakeSession{"session": session})
	for _, test := range []struct {
		name, user string
		update     bool
		allowed    bool
	}{
		{name: "owner can start", user: "owner", update: true, allowed: true},
		{name: "owner with read permission", user: "owner"},
		{name: "team member with update permission", user: "member", update: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, rec := setupEchoContext(e, http.MethodPost, "/acp", rpcBody(method, map[string]string{"sessionId": session.id}), test.user)
			authz := auth.GetAuthorizationContext(c)
			authz.TeamScope.Teams = []string{session.teamID}
			authenticateSessionFixture(c)
			auth.GetAuthorizationContext(c).PersonalScope.CanUpdate = test.update
			if err := ctrl.HandleRPC(c); err != nil {
				t.Fatal(err)
			}
			resp := parseRPCResponse(t, rec)
			if (resp["error"] == nil) != test.allowed {
				t.Fatalf("unexpected gateway authentication authorization outcome: %v", resp)
			}
		})
	}
}

func TestACPController_GatewayCredentialsAreSealedBeforeOutboundQueue(t *testing.T) {
	const marker = "gateway-outbound-test-secret"
	publicKey, privateKey, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /session":
			_, _ = fmt.Fprint(w, `{"sessionId":"bridge-session"}`)
		case "GET /_ccplant/gateway-auth":
			_ = json.NewEncoder(w).Encode(publicKey[:])
		case "POST /_ccplant/gateway-auth":
			payload, readErr := io.ReadAll(r.Body)
			if readErr != nil || bytes.Contains(payload, []byte(marker)) ||
				r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("outbound gateway request was not sealed")
			}
			plain, ok := box.OpenAnonymous(nil, payload, publicKey, privateKey)
			if !ok || !bytes.Contains(plain, []byte(marker)) ||
				!bytes.Contains(plain, []byte(`"sessionId":"bridge-session"`)) {
				t.Error("bridge could not recover its session-specific gateway request")
			}
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"status":"submitting"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer runtime.Close()
	runtimeURL, err := url.Parse(runtime.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := controllers.NewACPController(
		&testSessionManagerProvider{mgr: &fakeSessionManager{}}, &fakeSessionCreator{},
		&fakeACPRouteRepo{route: &repositories.SessionRoute{
			SessionID: "built-in", RemoteSessionID: "built-in", Transport: repositories.SessionRouteTransportDirectRuntime,
			UserID: "user1", Scope: string(entities.ScopeUser),
		}},
	)
	ctrl.SetESMControlTunnel(outboundACPTestTunnel{target: runtimeURL})
	e := echo.New()
	body := `{"jsonrpc":"2.0","id":1,"method":"_ccplant/gateway_auth/complete","params":{"sessionId":"built-in","gateway":{"headers":{"Authorization":"` + marker + `"}}}}`
	c, rec := setupEchoContext(e, http.MethodPost, "/acp", body, "user1")
	auth.GetAuthorizationContext(c).PersonalScope.CanUpdate = true
	if err := ctrl.HandleRPC(c); err != nil {
		t.Fatal(err)
	}
	resp := parseRPCResponse(t, rec)
	if resp["error"] != nil || !strings.Contains(rec.Body.String(), "submitting") || strings.Contains(rec.Body.String(), marker) {
		t.Fatal("unexpected gateway authentication response")
	}
}
