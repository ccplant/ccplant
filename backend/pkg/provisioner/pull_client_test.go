package provisioner

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestNewPullHTTPClientLoadsSCIACA(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	caFile := filepath.Join(t.TempDir(), "scia-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	require.NoError(t, os.WriteFile(caFile, caPEM, 0o600))

	client, err := newPullHTTPClient(context.Background(), caFile)
	require.NoError(t, err)

	resp, err := client.Get(server.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func TestAuthorizePullRequestWithParentAuthentication(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	authorizePullRequest(req, PullClientConfig{Token: "manager-token", UpstreamAuthToken: "parent-token"})
	require.Equal(t, "Bearer parent-token", req.Header.Get("Authorization"))
	require.Equal(t, "manager-token", req.Header.Get("X-Session-Manager-Token"))
}

func TestMarkPoolStockClaimedUsesLocalManagerAndProvisionerToken(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		require.Equal(t, "/internal/session-provisioners/runner-1/claim-pool-stock", r.URL.Path)
		require.Equal(t, "Bearer runner-token", r.Header.Get("Authorization"))
		require.Empty(t, r.Header.Get("X-Session-Manager-Token"))
		var body struct {
			Settings *sessionsettings.SessionSettings `json:"settings"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, "public-session", body.Settings.ParentRuntime.SessionID)
		require.Empty(t, body.Settings.ParentRuntime.Token)
		require.NotEmpty(t, body.Settings.ParentRuntime.CheckpointToken)
		require.Empty(t, body.Settings.InitialMessage)
		require.Empty(t, body.Settings.Env)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	err := markPoolStockClaimedWithRetry(context.Background(), server.Client(), PullClientConfig{
		ProxyURL:          "https://parent.example.com",
		LocalProxyURL:     server.URL,
		Token:             "provisioner-token",
		RunnerToken:       "runner-token",
		UpstreamAuthToken: "parent-token",
		RunnerID:          "runner-1",
	}, &sessionsettings.SessionSettings{InitialMessage: "private", Env: map[string]string{"fixture": "private"}, ParentRuntime: &sessionsettings.ParentRuntimeConfig{Enabled: true, SessionID: "public-session", ManagerID: "m", Generation: 1, Token: "fixture"}})
	require.NoError(t, err)
	require.True(t, called)
}

func TestLocalPullProxyAddress(t *testing.T) {
	tests := []struct {
		name      string
		proxyURL  string
		want      string
		wantLocal bool
	}{
		{name: "network filter sidecar", proxyURL: "http://127.0.0.1:3128", want: "127.0.0.1:3128", wantLocal: true},
		{name: "localhost default port", proxyURL: "http://localhost", want: "localhost:80", wantLocal: true},
		{name: "IPv6 loopback", proxyURL: "http://[::1]:3128", want: "[::1]:3128", wantLocal: true},
		{name: "remote proxy", proxyURL: "http://proxy.example:3128"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxyURL := tt.proxyURL
			client := &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) {
				return url.Parse(proxyURL)
			}}}
			got, local, err := localPullProxyAddress(client, "https://control.example")
			require.NoError(t, err)
			require.Equal(t, tt.wantLocal, local)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestApplyRunnerClaimParentRoutesSessionEnvToParent(t *testing.T) {
	const parent = "https://cc-api.example.com/api/v1"
	claim := &runnerClaimResponse{RuntimeToken: "runtime", Settings: &sessionsettings.SessionSettings{Env: map[string]string{
		sessionsettings.GitHubBrokerURLEnv: "http://agentapi-proxy.ccplant.svc.cluster.local:8080/internal/sessions/public/github-credentials",
	}}}
	claim.Allocation.SessionID = "public"
	claim.Allocation.ManagerID = "manager"
	claim.Allocation.Generation = 3

	applyRunnerClaimParent(claim, parent)

	require.Equal(t, parent, claim.Settings.ParentRuntime.Endpoint)
	require.Equal(t, "public", claim.Settings.ParentRuntime.SessionID)
	require.Equal(t, int64(3), claim.Settings.ParentRuntime.Generation)
	require.Equal(t, parent, claim.Settings.Env[sessionsettings.ProxyEndpointEnv])
	require.Equal(t, parent+"/internal/sessions/public/github-credentials", claim.Settings.Env[sessionsettings.GitHubBrokerURLEnv])
}

func TestApplyRunnerClaimParentCreatesEnv(t *testing.T) {
	claim := &runnerClaimResponse{Settings: &sessionsettings.SessionSettings{}}

	applyRunnerClaimParent(claim, "https://cc-api.example.com/api/v1")

	require.Equal(t, "https://cc-api.example.com/api/v1", claim.Settings.Env[sessionsettings.ProxyEndpointEnv])
}

func TestRunnerClaimRetriesUnavailableAndStopsOnRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch polls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case 2:
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	err := runRunnerClaimClient(ctx, nil, server.Client(), PullClientConfig{ProxyURL: server.URL, RunnerPool: "pool", RunnerID: "runner", RunnerToken: "revoked"})
	require.ErrorContains(t, err, "401")
	require.Equal(t, int32(3), polls.Load())
}
