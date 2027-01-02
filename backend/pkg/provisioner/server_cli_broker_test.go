package provisioner

import (
	"context"
	"encoding/json"

	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/agentpolicy"
	sessionclient "github.com/takutakahashi/agentapi-proxy/pkg/client"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestConfigureAgentGitHubBrokerEnvUsesSocketForKubernetes(t *testing.T) {
	env := map[string]string{
		"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN": "lease",
		"GITHUB_TOKEN":                 "token",
	}

	New(9001, "").configureAgentGitHubBrokerEnv(env, true, "")

	if got := env["AGENTAPI_GITHUB_BROKER_SOCKET"]; got != "/tmp/ccplant/provisioner.sock" {
		t.Fatalf("broker socket = %q", got)
	}
	for _, key := range []string{"AGENTAPI_GITHUB_BROKER_URL", "AGENTAPI_GITHUB_BROKER_TOKEN", "GITHUB_TOKEN"} {
		if _, ok := env[key]; ok {
			t.Errorf("%s unexpectedly remains in agent environment", key)
		}
	}
}

func TestConfigureAgentGitHubBrokerEnvLeavesNativeRouteUnchanged(t *testing.T) {
	env := map[string]string{
		"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN": "lease",
		"GITHUB_TOKEN":                 "token",
	}

	New(9001, "").configureAgentGitHubBrokerEnv(env, true, "/var/lib/ccplant/sessions")

	if _, ok := env["AGENTAPI_GITHUB_BROKER_SOCKET"]; ok {
		t.Fatal("native agent environment unexpectedly uses provisioner socket")
	}
	if env["AGENTAPI_GITHUB_BROKER_URL"] == "" || env["AGENTAPI_GITHUB_BROKER_TOKEN"] == "" || env["GITHUB_TOKEN"] == "" {
		t.Fatal("native GitHub credential route was modified")
	}
}

func TestCLIBrokerUnixSocketAcceptsUnauthenticatedCallerAndAuthenticatesUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer session-key" {
			t.Errorf("upstream Authorization = %q", got)
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer upstream.Close()

	socketPath := filepath.Join(t.TempDir(), "provisioner.sock")
	server := NewWithSocket(socketPath, "")
	server.ConfigureCLIBroker(upstream.URL, "session-1")
	server.configureCLIBrokerForSession(&sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ID: "session-1"}, BrokerIdentity: "session-key", AuthorizedTeamCapabilityToken: "session-control"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("server shutdown: %v", err)
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(socketPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("provisioner socket was not created")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Setenv("AGENTAPI_KEY", "")
	t.Setenv("AGENTAPI_SESSION_ID", "session-1")
	t.Setenv("AGENTAPI_PROXY_ENDPOINT", "unix://"+socketPath)
	cfg, err := sessionclient.ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey != "" {
		t.Fatal("local client unexpectedly has credentials")
	}
	cli := sessionclient.NewClient(cfg.Endpoint, sessionclient.WithAPIKeyAuth(cfg.APIKey))
	if _, err := cli.SendNotification(ctx, &sessionclient.SendNotificationRequest{Title: "done", Body: "ok"}); err != nil {
		t.Fatal(err)
	}
}

func TestCLIBrokerAuthenticatesAndScopesNotification(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer personal-key" {
			t.Errorf("Authorization = %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["session_id"] != "session-1" {
			t.Errorf("session_id = %#v", body["session_id"])
		}
		if _, ok := body["user_id"]; ok {
			t.Error("user_id must not be forwarded")
		}
		if body["SESSION_ID"] != nil || body["USER_ID"] != nil {
			t.Error("case-insensitive target forwarded")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer upstream.Close()

	server := NewWithSocket("", "")
	server.ConfigureCLIBroker(upstream.URL, "session-1")
	server.brokerKey = "personal-key"
	req := httptest.NewRequest(http.MethodPost, "/notifications/send", strings.NewReader(`{"title":"done","body":"ok","user_id":"other","USER_ID":"other","SESSION_ID":"other"}`))
	rec := httptest.NewRecorder()
	server.handleCLIBroker(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestGitHubCredentialsReturnsProvisionedTokenWithoutUpstreamRequest(t *testing.T) {
	server := NewWithSocket("", "")
	server.githubToken = "direct-token"
	req := httptest.NewRequest(http.MethodGet, "/github-credentials?repository=acme/widgets", nil)
	rec := httptest.NewRecorder()

	server.handleGitHubCredentials(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got, want := rec.Body.String(), "{\"token\":\"direct-token\",\"username\":\"x-access-token\"}\n"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestGitHubCredentialsProxiesBrokerThroughProvisioner(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer lease-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.URL.Query().Get("repository"); got != "acme/widgets" {
			t.Errorf("repository = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"username":"x-access-token","token":"upstream-token"}`))
	}))
	defer upstream.Close()

	server := NewWithSocket("", "")
	server.githubBrokerURL = upstream.URL
	server.githubBrokerToken = "lease-token"
	req := httptest.NewRequest(http.MethodGet, "/github-credentials?repository=acme%2Fwidgets", nil)
	rec := httptest.NewRecorder()

	server.handleGitHubCredentials(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, "upstream-token") {
		t.Fatalf("body = %q", got)
	}
}

func TestCLIBrokerRejectsAnotherSession(t *testing.T) {
	server := NewWithSocket("", "")
	server.ConfigureCLIBroker("https://example.invalid", "session-1")
	server.brokerKey = "personal-key"
	req := httptest.NewRequest(http.MethodDelete, "/sessions/session-2", nil)
	rec := httptest.NewRecorder()
	server.handleCLIBroker(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestConfigureCLIBrokerForClaimedStockSessionUsesPublicSessionID(t *testing.T) {
	server := NewWithSocket("", "")
	server.ConfigureCLIBroker("https://manager.example", "allocation-id")
	settings := &sessionsettings.SessionSettings{
		Session:                       sessionsettings.SessionMeta{ID: "public-session-id"},
		AuthorizedTeamIDs:             []string{"acme/platform"},
		AuthorizedTeamCapabilityToken: "parent-signed-token",
		Env: map[string]string{
			"AGENTAPI_KEY":            "personal-key",
			"AGENTAPI_PROXY_ENDPOINT": "https://parent.example/api/v1",
		},
	}

	server.configureCLIBrokerForSession(settings)

	if server.brokerSessionID != "public-session-id" {
		t.Fatalf("broker session ID = %q, want public-session-id", server.brokerSessionID)
	}
	if server.brokerURL != "https://parent.example/api/v1" {
		t.Fatalf("broker URL = %q", server.brokerURL)
	}
	if server.brokerKey != "personal-key" {
		t.Fatal("broker key was not captured")
	}
	if len(server.brokerAuthorizedTeamIDs) != 1 || server.brokerAuthorizedTeamIDs[0] != "acme/platform" {
		t.Fatalf("broker authorized teams = %v", server.brokerAuthorizedTeamIDs)
	}
	if server.brokerControlToken != "parent-signed-token" {
		t.Fatalf("broker capability token = %q", server.brokerControlToken)
	}
}

func TestCLIBrokerFailsClosedWithoutSignedTeamCapability(t *testing.T) {
	server := NewWithSocket("", "")
	server.ConfigureCLIBroker("https://example.invalid", "session-1")
	server.brokerKey = "personal-key"
	server.brokerAuthorizedTeamIDs = []string{"acme/platform"}

	rec := httptest.NewRecorder()
	server.handleCLIBroker(rec, httptest.NewRequest(http.MethodGet, "/schedules?scope=team&team_id=acme/platform", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestConfigureCLIBrokerForSessionCapturesGitHubCredentials(t *testing.T) {
	server := NewWithSocket("", "")
	settings := &sessionsettings.SessionSettings{
		Session: sessionsettings.SessionMeta{ID: "session-1"},
		Env: map[string]string{
			"GITHUB_TOKEN":                 "direct-token",
			"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
			"AGENTAPI_GITHUB_BROKER_TOKEN": "lease-token",
		},
	}

	if !server.configureCLIBrokerForSession(settings) {
		t.Fatal("GitHub credentials were not detected")
	}
	if server.githubToken != "direct-token" || server.githubBrokerURL == "" || server.githubBrokerToken != "lease-token" {
		t.Fatal("GitHub credentials were not captured")
	}
}

func TestCLIBrokerPolicyControlsResourceActions(t *testing.T) {
	server := NewWithSocket("", "")
	server.ConfigureCLIBroker("https://example.invalid", "session-1")
	server.brokerKey = "personal-key"
	var err error
	server.brokerPolicy, err = agentpolicy.Parse("version: v1\nresources:\n  schedules:\n    read: true\n  sessions:\n    update: true\n")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		method, path string
		allowed      bool
	}{
		{http.MethodGet, "/schedules", true},
		{http.MethodPost, "/schedules", false},
		{http.MethodPost, "/session-1/message", true},
		{http.MethodPost, "/session-2/message", false},
		{http.MethodPost, "/internal/usage-events", true},
	} {
		if got := allowedCLIBrokerRequest(httptest.NewRequest(tt.method, tt.path, nil), "session-1", server.brokerPolicy); got != tt.allowed {
			t.Errorf("%s %s allowed = %v, want %v", tt.method, tt.path, got, tt.allowed)
		}
	}
}

func TestSlackPostingBrokerForwardsSessionCredential(t *testing.T) {
	const payload = `{"channel":"C0123","attachments":[{"text":"sample"}]}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/session-runtime/public-session/slack/api/chat.postMessage" ||
			r.URL.Query().Get("dry_run") != "true" || r.URL.Query().Get("generation") != "2" {
			t.Errorf("upstream path: %s", r.URL.RequestURI())
		}
		if r.Header.Get("Authorization") != "Bearer runtime-token" {
			t.Error("upstream did not receive the runtime credential")
		}
		var body json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || string(body) != payload {
			t.Errorf("upstream payload = %s, err = %v", body, err)
		}
		w.Header().Set("X-CCPlant-Slack-Delivery-ID", "record-id")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	server := NewWithSocket(filepath.Join(t.TempDir(), "provisioner.sock"), "")
	server.activeSettings = &sessionsettings.SessionSettings{
		ParentRuntime: &sessionsettings.ParentRuntimeConfig{
			Enabled: true, Endpoint: upstream.URL, SessionID: "public-session", Generation: 2, Token: "runtime-token",
		},
	}
	req := httptest.NewRequest(http.MethodPost, "/slack/api/chat.postMessage?dry_run=true&generation=99", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer caller-token")
	resp := httptest.NewRecorder()
	server.handleSlackPosting(resp, req)
	if resp.Code != http.StatusOK || resp.Header().Get("X-CCPlant-Slack-Delivery-ID") != "record-id" {
		t.Fatalf("broker response: %d %s", resp.Code, resp.Body.String())
	}
}

func TestCLIBrokerNotificationNoReplay(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/notifications/send" {
			t.Error("replayed notification")
			return
		}
		http.Redirect(w, r, "/replayed", http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	s := NewWithSocket("", "")
	s.ConfigureCLIBroker(upstream.URL, "fixture")
	s.brokerKey = "fixture"
	for body, want := range map[string]int{"null": 400, `{"title":"done","body":"test"}`: 307} {
		rec := httptest.NewRecorder()
		s.handleCLIBroker(rec, httptest.NewRequest(http.MethodPost, "/notifications/send", strings.NewReader(body)))
		if rec.Code != want {
			t.Errorf("status %d, want %d", rec.Code, want)
		}
	}
}
