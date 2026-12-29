package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/nativeisolation"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestNativeIsolationScopedRelay(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer parent-runtime" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Session-Manager-Token") != "" {
			t.Error("unexpected upstream credentials")
		}
		w.WriteHeader(202)
	}))
	defer upstream.Close()
	iso := &isolatedSession{token: "local", parent: &sessionsettings.ParentRuntimeConfig{Endpoint: upstream.URL, Token: "parent-runtime", SessionID: "public", Generation: 4}}
	s := &NativeSession{id: "runner", status: "creating", isolation: iso}
	m := &NativeSessionManager{isolation: &NativeIsolation{Callbacks: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}, sessions: map[string]*NativeSession{"runner": s}, provisionRequests: map[string]*ProvisionRequest{"runner": {}}}
	h := m.isolatedHandler(s, "revision")
	call := func(method, path, token string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Cookie", "secret")
		r.Header.Set("X-Session-Manager-Token", "secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s %s: got %d, want %d", method, path, w.Code, want)
		}
	}
	const base = "/internal/session-runtime/public/"
	const query = "?generation=4&instance_id=runner"
	call("POST", base+"status?generation=4", "local", 202)
	call("GET", base+"requests"+query+"&after=0&wait=30s&count=100", "local", 202)
	call("POST", base+"frames"+query, "local", 202)
	call("GET", base+"requests"+query, "wrong", 403)
	for _, path := range []string{base + "requests?generation=3&instance_id=runner", base + "requests?generation=4&instance_id=other", base + "requests" + query + "&generation=4", base + "requests" + query + "&extra=1", "/internal/session-runtime/other/requests" + query, "/internal/esm-management/status", "/internal/session-control/other/commands", "/internal/session-provisioners/runner/provision-requests?pod_name=other"} {
		call("GET", path, "local", 403)
	}
	call("GET", "/internal/session-control/runner/commands", "local", 204)
	call("POST", "/internal/session-provisioners/runner/provision-requests/revision/status", "local", 204)
	call("POST", "/internal/session-provisioners/runner/provision-requests/stale/status", "local", 403)
	call("POST", "/_native/start", "local", 204)
	delete(m.provisionRequests, "runner")
	call("POST", "/_native/start", "local", 403)
	call("GET", base+"requests"+query, "local", 403)
	if m.ValidateSessionControlToken("runner", "local") {
		t.Fatal("revoked token accepted")
	}
}

func TestNativeIsolationNoDowngrade(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "isolated"), []byte("/missing"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, policy := range []*NativeIsolation{nil, {Helper: filepath.Join(dir, "missing"), Callbacks: http.NotFoundHandler()}} {
		if _, err := NewNativeSessionManager(dir, "http://localhost", "example", "", "", false, policy); err == nil {
			t.Fatal("accepted missing isolation")
		}
	}
	m := &NativeSessionManager{isolation: &NativeIsolation{}}
	req := &entities.RunServerRequest{ProvisionSettings: &sessionsettings.SessionSettings{ParentRuntime: &sessionsettings.ParentRuntimeConfig{Enabled: true, Endpoint: "http://other"}}}
	if _, err := m.CreateSession(context.Background(), "runner", req, nil); err == nil {
		t.Fatal("accepted supplied runtime")
	}
	if _, err := m.CreateSessionDirect(context.Background(), "runner", req, nil); err == nil {
		t.Fatal("accepted invalid allocation")
	}
}

type nativeRelayFunc func(*http.Request) (*http.Response, error)

func (f nativeRelayFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestNativeIsolationRuntimeHeaders(t *testing.T) {
	r := httptest.NewRequest("GET", "http://manager/status", nil)
	r.Header.Set("Authorization", "Bearer manager")
	r.Header.Set("X-Signature", "signature")
	r.Header.Set("Accept", "text/event-stream")
	transport := isolatedTransport{nativeRelayFunc(func(out *http.Request) (*http.Response, error) {
		if len(out.Header) != 1 || out.Header.Get("Accept") != "text/event-stream" || out.Host != "native-agent" {
			t.Fatal("leaked parent request headers")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})}
	resp, err := transport.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func TestIsolatedNativeCurrentProvisionClaim(t *testing.T) {
	for _, name := range []string{
		"valid", "missing session", "missing isolation", "missing parent", "missing settings",
		"missing request", "missing claim", "rejected", "cancelled",
		"missing runtime", "blank public ID", "runner as public ID", "wrong runtime ID",
		"generation", "manager", "upstream", "token", "endpoint", "disabled",
		"wrong runner", "wrong pod", "blank revision", "replaced revision", "replayed claim",
		"completed", "terminating", "missing lease", "nil lease signal", "ended lease", "deleted",
	} {
		t.Run(name, func(t *testing.T) {
			parent := &sessionsettings.ParentRuntimeConfig{
				Enabled: true, SessionID: "public", Generation: 4, ManagerID: "manager",
				Endpoint: "https://parent.invalid", Token: "upstream",
			}
			local := *parent
			local.Token, local.Endpoint = "local", "http://127.0.0.1:9080"
			settings := &sessionsettings.SessionSettings{ParentRuntime: &local}
			settings.Session.ID = parent.SessionID
			p := &ProvisionRequest{SessionID: "runner", RequestID: "revision", Status: "pending", Settings: settings}
			done := make(chan struct{})
			lease := &nativeisolation.Lease{Done: done}
			iso := &isolatedSession{parent: parent, token: local.Token, lease: lease, claim: p, revision: p.RequestID}
			s := &NativeSession{id: "runner", isolation: iso, status: "creating", request: &entities.RunServerRequest{ProvisionSettings: settings}}
			m := &NativeSessionManager{
				isolation:         &NativeIsolation{ManagerID: parent.ManagerID, Upstream: parent.Endpoint},
				sessions:          map[string]*NativeSession{"runner": s},
				provisionRequests: map[string]*ProvisionRequest{"runner": p},
			}
			ctx := context.Background()
			if _, ok, err := m.ClaimProvisionRequest(ctx, "runner", "runner"); !ok || err != nil {
				t.Fatalf("claim failed: %v", err)
			}
			switch name {
			case "missing request":
				s.request = nil
			case "missing claim":
				iso.claim = nil
			case "rejected":
				p.Status = "rejected"
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "missing session":
				delete(m.sessions, "runner")
			case "missing isolation":
				s.isolation = nil
			case "missing parent":
				iso.parent = nil
			case "missing settings":
				p.Settings = nil
			case "missing runtime":
				settings.ParentRuntime = nil
			case "blank public ID":
				settings.Session.ID = ""
			case "runner as public ID":
				settings.Session.ID = "runner"
			case "wrong runtime ID":
				local.SessionID = "other"
			case "generation":
				local.Generation++
			case "manager":
				local.ManagerID = "other"
			case "upstream":
				parent.Endpoint = "https://other.invalid"
			case "token":
				local.Token = parent.Token
			case "endpoint":
				local.Endpoint = parent.Endpoint
			case "disabled":
				local.Enabled = false
			case "wrong runner":
				p.SessionID = "other"
			case "wrong pod":
				p.ClaimedBy = "other"
			case "blank revision":
				p.RequestID = ""
			case "replaced revision":
				p.RequestID = "replacement"
			case "replayed claim":
				copy := *p
				m.provisionRequests["runner"] = &copy
			case "completed":
				p.Status = "ready"
			case "terminating":
				s.status = "terminating"
			case "missing lease":
				iso.lease = nil
			case "nil lease signal":
				lease.Done = nil
			case "ended lease":
				close(done)
			case "deleted":
				delete(m.provisionRequests, "runner")
			}
			got, ok := m.CurrentProvisionClaim(ctx, "runner", p.RequestID, p.ClaimedBy)
			want := name == "valid"
			if ok != want || (got != nil) != want {
				t.Fatalf("authorized = %v, want %v", ok, want)
			}
		})
	}
}
