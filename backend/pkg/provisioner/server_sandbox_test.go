package provisioner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestHandleSandboxPolicyForwardsToNetworkFilter(t *testing.T) {
	t.Setenv("PROVISIONER_TOKEN", "network-control-secret")
	var gotMethod, gotContentType, gotAuthorization, gotBody string
	payload := sessionsettings.SandboxPolicyPayload{
		Allowed: []string{"slack.com"},
	}
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		gotAuthorization = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sessionsettings.SandboxPolicyApplyResponse{
			Fingerprint: payload.Fingerprint(),
		})
	}))
	defer filter.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != sessionsettings.SandboxCanaryDomain {
			t.Errorf("canary host = %q", r.Host)
		}
		http.Error(w, "blocked", http.StatusForbidden)
	}))
	defer proxy.Close()

	server := &Server{httpClient: filter.Client(), filterURL: filter.URL, filterProxyURL: proxy.URL}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/sandbox-policy", bytes.NewReader(body))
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
	if gotBody != string(body) {
		t.Fatalf("forwarded body = %q", gotBody)
	}
	var result sessionsettings.SandboxPolicyApplyResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Fingerprint != payload.Fingerprint() {
		t.Fatalf("fingerprint = %q", result.Fingerprint)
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

func TestApplyAndVerifyNetworkFilterPolicyRejectsFingerprintMismatchBeforeCanary(t *testing.T) {
	payload := sessionsettings.NewSandboxPolicyPayload([]string{"example.com"}, nil, false)
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(sessionsettings.SandboxPolicyApplyResponse{
			Fingerprint: "sha256:wrong",
		})
	}))
	defer filter.Close()
	var canaryCalls int
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		canaryCalls++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()

	_, err := applyAndVerifyNetworkFilterPolicy(t.Context(), filter.Client(), filter.URL, proxy.URL, "", payload)
	if err == nil || !strings.Contains(err.Error(), "confirmation mismatch") {
		t.Fatalf("error = %v, want fingerprint mismatch", err)
	}
	if canaryCalls != 0 {
		t.Fatalf("canary calls = %d, want 0", canaryCalls)
	}
}

func TestApplyAndVerifyNetworkFilterPolicyChecksCountModeCanaryOutcome(t *testing.T) {
	payload := sessionsettings.NewSandboxPolicyPayload(nil, nil, true)
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(sessionsettings.SandboxPolicyApplyResponse{
			Fingerprint: payload.Fingerprint(),
		})
	}))
	defer filter.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()

	_, err := applyAndVerifyNetworkFilterPolicy(t.Context(), filter.Client(), filter.URL, proxy.URL, "", payload)
	if err == nil || !strings.Contains(err.Error(), "want 204") {
		t.Fatalf("error = %v, want count-mode canary mismatch", err)
	}
}

func TestApplyAndVerifyNetworkFilterPolicyRejectsInvertedCanaryOutcome(t *testing.T) {
	for _, tc := range []struct {
		name        string
		payload     sessionsettings.SandboxPolicyPayload
		observed    int
		wantMessage string
	}{
		{
			name:        "unexpected policy permits allowlist canary",
			payload:     sessionsettings.SandboxPolicyPayload{Allowed: []string{"example.com"}},
			observed:    http.StatusNoContent,
			wantMessage: "want 403",
		},
		{
			name:        "unexpected policy blocks denylist canary",
			payload:     sessionsettings.SandboxPolicyPayload{Denied: []string{"bad.example"}},
			observed:    http.StatusForbidden,
			wantMessage: "want 204",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(sessionsettings.SandboxPolicyApplyResponse{Fingerprint: tc.payload.Fingerprint()})
			}))
			defer filter.Close()
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.observed)
			}))
			defer proxy.Close()

			_, err := applyAndVerifyNetworkFilterPolicy(t.Context(), filter.Client(), filter.URL, proxy.URL, "", tc.payload)
			if err == nil || !strings.Contains(err.Error(), tc.wantMessage) {
				t.Fatalf("error = %v, want %q", err, tc.wantMessage)
			}
		})
	}
}

func TestRetryApplyAndVerifyNetworkFilterPolicyWaitsForSidecarListener(t *testing.T) {
	payload := sessionsettings.NewSandboxPolicyPayload([]string{"example.com"}, nil, false)
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(sessionsettings.SandboxPolicyApplyResponse{
			Fingerprint: payload.Fingerprint(),
		})
	}))
	defer filter.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()

	base := filter.Client().Transport
	var attempts int
	client := &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == strings.TrimPrefix(filter.URL, "http://") {
			attempts++
			if attempts < 3 {
				return nil, fmt.Errorf("sidecar listener not ready")
			}
		}
		return base.RoundTrip(req)
	})}

	_, err := retryApplyAndVerifyNetworkFilterPolicy(
		t.Context(), client, filter.URL, proxy.URL, "", payload, 3, time.Millisecond,
	)
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestRetryApplyAndVerifyNetworkFilterPolicyDoesNotRetryContractMismatch(t *testing.T) {
	payload := sessionsettings.NewSandboxPolicyPayload([]string{"example.com"}, nil, false)
	var attempts int
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		_ = json.NewEncoder(w).Encode(sessionsettings.SandboxPolicyApplyResponse{
			Fingerprint: "sha256:wrong",
		})
	}))
	defer filter.Close()

	_, err := retryApplyAndVerifyNetworkFilterPolicy(
		t.Context(), filter.Client(), filter.URL, "http://127.0.0.1:1", "", payload, 3, time.Millisecond,
	)
	if err == nil || !strings.Contains(err.Error(), "confirmation mismatch") {
		t.Fatalf("error = %v, want confirmation mismatch", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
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

func TestSandboxDomainsRequiresSessionControlCredential(t *testing.T) {
	t.Setenv("PROVISIONER_TOKEN", "runtime-control")
	filter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/domains" || r.Header.Get("Authorization") != "Bearer runtime-control" {
			t.Error("unexpected request forwarded to the filter")
		}
		_, _ = io.WriteString(w, `{"allowed":[],"denied":["denied.example"]}`)
	}))
	defer filter.Close()

	server := &Server{httpClient: filter.Client(), filterURL: filter.URL}
	for _, handler := range []http.Handler{http.HandlerFunc(server.handleSandboxDomains), server.lifecycleHandler()} {
		for _, tc := range []struct {
			token string
			want  int
		}{
			{"", http.StatusUnauthorized},
			{"Bearer another-runtime", http.StatusUnauthorized},
			{"Bearer runtime-control", http.StatusOK},
		} {
			req := httptest.NewRequest(http.MethodGet, "/sandbox-domains", nil)
			req.Header.Set("Authorization", tc.token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != tc.want {
				t.Errorf("sandbox domain response = %d, want %d", response.Code, tc.want)
			}
		}
	}
}
