package provisioner

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/heartbeat"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type PullClientConfig struct {
	ProxyURL            string
	LocalProxyURL       string
	Token               string
	SessionControlToken string
	UpstreamAuthToken   string
	SessionID           string
	PodName             string
	Namespace           string
	CAFile              string
	RunnerPool          string
	RunnerID            string
	RunnerToken         string
}

type pullProvisionRequest struct {
	RequestID string                           `json:"request_id"`
	Type      string                           `json:"type"`
	Settings  *sessionsettings.SessionSettings `json:"settings"`
}

// RunPullClient connects this session Pod to the proxy and claims provision requests.
func RunPullClient(ctx context.Context, srv *Server, cfg PullClientConfig) error {
	cfg.ProxyURL = strings.TrimRight(cfg.ProxyURL, "/")
	if cfg.PodName == "" {
		cfg.PodName, _ = os.Hostname()
	}
	if cfg.ProxyURL == "" || cfg.Token == "" || cfg.SessionID == "" {
		return fmt.Errorf("pull provisioner requires proxy URL, token, and session ID")
	}
	client, err := srv.pullClient(ctx, cfg.CAFile)
	if err != nil {
		return err
	}
	if address, ok, err := localPullProxyAddress(client, cfg.ProxyURL); err != nil {
		return fmt.Errorf("resolve pull provisioner proxy: %w", err)
	} else if ok {
		waitForLocalTCP(ctx, address, 30*time.Second)
	}
	srv.SetRestartSettingsHandler(func(settings *sessionsettings.SessionSettings) {
		if settings.ParentRuntime != nil && settings.ParentRuntime.Enabled {
			go runDirectRuntimeClient(ctx, client.Transport, settings.ParentRuntime, cfg.PodName, srv.port, srv)
		}
	})
	if cfg.RunnerPool != "" {
		return runRunnerClaimClient(ctx, srv, client, cfg)
	}
	connectProvisioner(ctx, srv, client, cfg)
	if cfg.SessionControlToken != "" {
		go runSessionControlClient(ctx, client, cfg, srv.currentAgentType)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		provisionReq, ok, err := pollProvisionRequest(ctx, client, cfg)
		if err != nil {
			log.Printf("[PROVISIONER] Failed to poll provision request: %v", err)
			sleepOrDone(ctx, 5*time.Second)
			continue
		}
		if !ok {
			continue
		}
		if provisionReq.Settings == nil {
			_ = reportProvisionRequestStatus(ctx, client, cfg, provisionReq.RequestID, StatusError, "provision request has no settings")
			continue
		}
		if runtime := provisionReq.Settings.ParentRuntime; runtime != nil && runtime.Enabled {
			go runDirectRuntimeClient(ctx, client.Transport, runtime, cfg.PodName, srv.port, srv)
		}

		srv.SetStatusReporter(func(st Status, msg, errorCode string) {
			go func() {
				if err := reportProvisionRequestStatusWithRetry(ctx, client, cfg, provisionReq.RequestID, st, msg, errorCode); err != nil {
					log.Printf("[PROVISIONER] Failed to report status %s for provision request %s: %v", st, provisionReq.RequestID, err)
				}
			}()
		})
		if !srv.claimProvisioning() {
			log.Printf("[PROVISIONER] Provision request %s ignored because provisioning is already %s", provisionReq.RequestID, srv.GetStatus())
			<-ctx.Done()
			return ctx.Err()
		}
		srv.runProvision(ctx, provisionReq.Settings)
		<-ctx.Done()
		return ctx.Err()
	}
}

func connectProvisioner(ctx context.Context, srv *Server, client *http.Client, cfg PullClientConfig) {
	err := postJSON(ctx, client, cfg, "/internal/session-provisioners/connect", map[string]interface{}{
		"session_id": cfg.SessionID,
		"pod_name":   cfg.PodName,
		"namespace":  cfg.Namespace,
	})
	if err == nil {
		return
	}
	log.Printf("[PROVISIONER] Initial connect failed: %v", err)
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) && statusErr.status == http.StatusNotFound {
		log.Printf("[PROVISIONER] No provision request exists for session %s; starting restart auto-provisioning without delay", cfg.SessionID)
		srv.StartRestartAutoProvisionNow()
	}
}

// localPullProxyAddress returns the address of a loopback HTTP proxy selected
// by the client's transport for the upstream pull request. Session Pods start
// their network-filter sidecar concurrently with the provisioner, so the first
// allocation claim must wait until that local proxy is accepting connections.
func localPullProxyAddress(client *http.Client, target string) (string, bool, error) {
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy == nil {
		return "", false, nil
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return "", false, err
	}
	proxyURL, err := transport.Proxy(req)
	if err != nil || proxyURL == nil {
		return "", false, err
	}
	hostname := proxyURL.Hostname()
	if hostname != "127.0.0.1" && hostname != "localhost" && hostname != "::1" {
		return "", false, nil
	}
	address := proxyURL.Host
	if proxyURL.Port() == "" {
		switch proxyURL.Scheme {
		case "http":
			address = net.JoinHostPort(hostname, "80")
		case "https":
			address = net.JoinHostPort(hostname, "443")
		default:
			return "", false, fmt.Errorf("local proxy URL %q has no port", proxyURL.Redacted())
		}
	}
	return address, true, nil
}

type runnerClaimResponse struct {
	Allocation struct {
		AllocationID     string          `json:"allocation_id"`
		SessionID        string          `json:"session_id"`
		ManagerID        string          `json:"manager_id"`
		Generation       int64           `json:"generation"`
		WorkloadIdentity json.RawMessage `json:"workload_identity"`
	} `json:"allocation"`
	LeaseID      string                           `json:"lease_id"`
	RuntimeToken string                           `json:"runtime_token"`
	Settings     *sessionsettings.SessionSettings `json:"settings"`
}

func applyRunnerClaimParent(claim *runnerClaimResponse, parentURL string) {
	claim.Settings.ParentRuntime = &sessionsettings.ParentRuntimeConfig{
		Enabled: true, Endpoint: parentURL, SessionID: claim.Allocation.SessionID,
		ManagerID: claim.Allocation.ManagerID, Token: claim.RuntimeToken, Generation: claim.Allocation.Generation,
	}
	if claim.Settings.Env == nil {
		claim.Settings.Env = make(map[string]string)
	}
	sessionsettings.RouteEnvToParent(claim.Settings.Env, parentURL)
}

func runRunnerClaimClient(ctx context.Context, srv *Server, client *http.Client, cfg PullClientConfig) error {
	if cfg.RunnerID == "" || cfg.RunnerToken == "" {
		return fmt.Errorf("runner claim requires runner ID and token")
	}
	if srv != nil && srv.settingsFile != "" {
		mounted, err := sessionsettings.LoadSettings(srv.settingsFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot read mounted runner settings")
		}
		if stockMetadataOnly(mounted) && protectedConversationVolume(mounted) {
			return recoverStockRunner(ctx, srv, client, cfg, mounted)
		}
	}
	var observer heartbeat.Observer
	for ctx.Err() == nil {
		claim, status, err := pollRunnerClaim(ctx, client, cfg, &observer)
		// Stock pods have a fixed runner token. Exit so the manager can
		// replenish the pool instead of polling with a revoked registration.
		if status == http.StatusUnauthorized {
			return fmt.Errorf("runner registration rejected (HTTP 401)")
		}
		if err != nil {
			sleepOrDone(ctx, 5*time.Second)
			continue
		}
		if status != http.StatusOK {
			continue
		}
		if claim.Settings == nil || claim.RuntimeToken == "" || claim.Allocation.SessionID == "" {
			_ = failRunnerClaim(ctx, client, cfg, claim.Allocation.SessionID, claim.LeaseID, claim.Allocation.AllocationID, claim.Allocation.Generation)
			continue
		}
		applyRunnerClaimParent(claim, cfg.ProxyURL)
		boundIdentity := len(claim.Allocation.WorkloadIdentity) > 0
		if boundIdentity {
			adoptCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := markPoolStockClaimedWithRetry(adoptCtx, client, cfg, claim.Settings)
			cancel()
			if err != nil {
				_ = failRunnerClaim(ctx, client, cfg, claim.Allocation.SessionID, claim.LeaseID, claim.Allocation.AllocationID, claim.Allocation.Generation)
				return fmt.Errorf("adopt workload identity runner: %w", err)
			}
		}
		go runDirectRuntimeClient(ctx, client.Transport, claim.Settings.ParentRuntime, cfg.RunnerID, srv.port, srv)
		if err := ackRunnerClaim(ctx, client, cfg, claim.Allocation.SessionID, claim.LeaseID, claim.Allocation.AllocationID, claim.Allocation.Generation); err != nil {
			return fmt.Errorf("ack runner claim: %w", err)
		}
		if !boundIdentity {
			if err := markPoolStockClaimedWithRetry(ctx, client, cfg, claim.Settings); err != nil {
				return fmt.Errorf("mark pool stock claimed: %w", err)
			}
		}
		if protectedConversationVolume(claim.Settings) {
			path, release, err := lockRunnerVolume()
			if err != nil {
				return fmt.Errorf("lock runner volume: %w", err)
			}
			defer release()
			if err := saveRunnerRecovery(path, cfg.RunnerID, claim); err != nil {
				return fmt.Errorf("save runner recovery: %w", err)
			}
			claim.Settings.Session.PersistenceEnabled = true
		}
		if !srv.claimProvisioning() {
			return fmt.Errorf("runner provisioning is already %s", srv.GetStatus())
		}
		srv.runProvision(ctx, claim.Settings)
		<-ctx.Done()
		return ctx.Err()
	}
	return ctx.Err()
}

func markPoolStockClaimedWithRetry(ctx context.Context, client *http.Client, cfg PullClientConfig, settings *sessionsettings.SessionSettings) error {
	local := cfg
	local.ProxyURL = strings.TrimRight(cfg.LocalProxyURL, "/")
	local.UpstreamAuthToken = ""
	local.Token = cfg.RunnerToken
	if local.ProxyURL == "" {
		return fmt.Errorf("local provisioner proxy URL is required")
	}
	for {
		if err := postJSON(ctx, client, local, "/internal/session-provisioners/"+url.PathEscape(cfg.RunnerID)+"/claim-pool-stock", map[string]any{"settings": settings.StockMetadata()}); err == nil {
			return nil
		} else {
			log.Printf("[SESSION_RUNNER] Failed to clear stock marker for runner %s: %v", cfg.RunnerID, err)
		}
		sleepOrDone(ctx, 2*time.Second)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

func pollRunnerClaim(ctx context.Context, client *http.Client, cfg PullClientConfig, observer *heartbeat.Observer) (*runnerClaimResponse, int, error) {
	started := time.Now()
	u := cfg.ProxyURL + "/internal/session-runners/allocations/next?wait=30s&pool=" + url.QueryEscape(cfg.RunnerPool)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err == nil {
		authorizeRunnerRequest(req, cfg)
	}
	var result runnerClaimResponse
	status, err := observer.Send(ctx, client, req, err, heartbeat.RunnerPoll, cfg.RunnerID, started, &result)
	return &result, status, err
}

func ackRunnerClaim(ctx context.Context, client *http.Client, cfg PullClientConfig, sessionID, leaseID, allocationID string, generation int64) error {
	return postRunnerJSON(ctx, client, cfg, "/internal/session-runners/allocations/"+url.PathEscape(sessionID)+"/ack", map[string]any{"allocation_id": allocationID, "generation": generation, "lease_id": leaseID})
}

func failRunnerClaim(ctx context.Context, client *http.Client, cfg PullClientConfig, sessionID, leaseID, allocationID string, generation int64) error {
	return postRunnerJSON(ctx, client, cfg, "/internal/session-runners/allocations/"+url.PathEscape(sessionID)+"/fail", map[string]any{"allocation_id": allocationID, "generation": generation, "lease_id": leaseID})
}

func postRunnerJSON(ctx context.Context, client *http.Client, cfg PullClientConfig, path string, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.ProxyURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	authorizeRunnerRequest(req, cfg)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("POST %s returned HTTP %d", path, resp.StatusCode)
	}
	return nil
}

func authorizeRunnerRequest(req *http.Request, cfg PullClientConfig) {
	req.Header.Set(echoHeaderAuthorization, "Bearer "+cfg.RunnerToken)
	req.Header.Set("X-Session-Runner-ID", cfg.RunnerID)
}

const echoHeaderAuthorization = "Authorization"

func reportProvisionRequestStatusWithRetry(ctx context.Context, client *http.Client, cfg PullClientConfig, requestID string, st Status, msg, errorCode string) error {
	var lastErr error
	for attempt := 1; attempt <= 10; attempt++ {
		if err := reportProvisionRequestStatusWithCode(ctx, client, cfg, requestID, st, msg, errorCode); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
	return lastErr
}

func newPullHTTPClient(ctx context.Context, caFile string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if caFile == "" {
		return &http.Client{Timeout: 35 * time.Second, Transport: transport}, nil
	}

	for {
		caPEM, err := os.ReadFile(caFile)
		if err == nil {
			roots, rootsErr := x509.SystemCertPool()
			if rootsErr != nil || roots == nil {
				roots = x509.NewCertPool()
			}
			if !roots.AppendCertsFromPEM(caPEM) {
				return nil, fmt.Errorf("pull provisioner CA file %s contains no certificates", caFile)
			}
			transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			return &http.Client{Timeout: 35 * time.Second, Transport: transport}, nil
		}

		log.Printf("[PROVISIONER] Waiting for SCIA CA %s: %v", caFile, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func pollProvisionRequest(ctx context.Context, client *http.Client, cfg PullClientConfig) (*pullProvisionRequest, bool, error) {
	u, err := url.Parse(cfg.ProxyURL + "/internal/session-provisioners/" + url.PathEscape(cfg.SessionID) + "/provision-requests")
	if err != nil {
		return nil, false, err
	}
	q := u.Query()
	q.Set("wait", "30s")
	q.Set("pod_name", cfg.PodName)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, false, err
	}
	authorizePullRequest(req, cfg)
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode == http.StatusNoContent {
		return nil, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("poll provision request returned HTTP %d", resp.StatusCode)
	}
	var provisionReq pullProvisionRequest
	if err := json.NewDecoder(resp.Body).Decode(&provisionReq); err != nil {
		return nil, false, err
	}
	return &provisionReq, true, nil
}

func reportProvisionRequestStatus(ctx context.Context, client *http.Client, cfg PullClientConfig, requestID string, st Status, msg string) error {
	return reportProvisionRequestStatusWithCode(ctx, client, cfg, requestID, st, msg, "")
}

func reportProvisionRequestStatusWithCode(ctx context.Context, client *http.Client, cfg PullClientConfig, requestID string, st Status, msg, errorCode string) error {
	path := "/internal/session-provisioners/" + url.PathEscape(cfg.SessionID) + "/provision-requests/" + url.PathEscape(requestID) + "/status"
	return postJSON(ctx, client, cfg, path, map[string]interface{}{
		"status":     string(st),
		"message":    msg,
		"error_code": errorCode,
		"pod_name":   cfg.PodName,
	})
}

func postJSON(ctx context.Context, client *http.Client, cfg PullClientConfig, path string, body interface{}) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.ProxyURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	authorizePullRequest(req, cfg)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &httpStatusError{method: http.MethodPost, path: path, status: resp.StatusCode}
	}
	return nil
}

type httpStatusError struct {
	method string
	path   string
	status int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("%s %s returned HTTP %d", e.method, e.path, e.status)
}

func authorizePullRequest(req *http.Request, cfg PullClientConfig) {
	if cfg.UpstreamAuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.UpstreamAuthToken)
		req.Header.Set("X-Session-Manager-Token", cfg.Token)
		return
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
}

func sleepOrDone(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
