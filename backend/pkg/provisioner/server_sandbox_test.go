package provisioner

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestHandleSandboxPolicyForwardsToNetworkFilter(t *testing.T) {
	t.Setenv("PROVISIONER_TOKEN", "network-control-secret")
	var gotMethod, gotContentType, gotAuthorization, gotBody string
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		gotAuthorization = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("policy configured"))
	}))
	defer filter.Close()

	server := &Server{httpClient: filter.Client(), filterURL: filter.URL}
	req := httptest.NewRequest(http.MethodPost, "/sandbox-policy", strings.NewReader(`{"allowed":["slack.com"],"count_mode":false}`))
	resp := httptest.NewRecorder()

	server.handleSandboxPolicy(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.Code, http.StatusOK)
	}
	if gotMethod != http.MethodPost || gotContentType != "application/json" {
		t.Fatalf("forwarded request = %s %q", gotMethod, gotContentType)
	}
	if gotAuthorization != "Bearer network-control-secret" {
		t.Fatalf("Authorization = %q, want authenticated control request", gotAuthorization)
	}
	if gotBody != `{"allowed":["slack.com"],"count_mode":false}` {
		t.Fatalf("forwarded body = %q", gotBody)
	}
}

func TestConfigureNetworkFilterPolicyFailsClosed(t *testing.T) {
	t.Setenv("NETWORK_FILTER_CONTROL_SOCKET", "")
	t.Setenv("PROVISIONER_TOKEN", "network-control-secret")
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer network-control-secret" {
			t.Fatalf("Authorization = %q", got)
		}
		http.Error(w, "policy rejected", http.StatusUnauthorized)
	}))
	defer filter.Close()

	previousTransport := http.DefaultClient.Transport
	baseTransport := http.DefaultTransport
	if previousTransport != nil {
		baseTransport = previousTransport
	}
	http.DefaultClient.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Scheme = "http"
		req.URL.Host = strings.TrimPrefix(filter.URL, "http://")
		return baseTransport.RoundTrip(req)
	})
	defer func() { http.DefaultClient.Transport = previousTransport }()

	err := configureNetworkFilterPolicy(t.Context(), &sessionsettings.SandboxConfig{Enabled: true, AllowedDomains: []string{"example.com"}})
	if err == nil || !strings.Contains(err.Error(), "401 Unauthorized") {
		t.Fatalf("configureNetworkFilterPolicy() error = %v, want 401 failure", err)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHandleSandboxPolicyReturnsServiceUnavailable(t *testing.T) {
	server := &Server{filterURL: "http://127.0.0.1:1", httpClient: &http.Client{}}
	req := httptest.NewRequest(http.MethodPost, "/sandbox-policy", strings.NewReader(`{}`))
	resp := httptest.NewRecorder()

	server.handleSandboxPolicy(resp, req)

	if resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", resp.Code, http.StatusServiceUnavailable)
	}
}
