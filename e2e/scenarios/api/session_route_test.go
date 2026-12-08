//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionRouteStateMachine(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the live route scenario")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must select the external Session Manager pool")
	}
	c := client(t)
	tag := apitest.UniqueName()
	startRequest := map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "pi"),
			"docker": map[string]any{"enabled": false},
		},
	}
	var preview struct {
		DryRun    bool `json:"dry_run"`
		Placement struct {
			Transport string `json:"transport"`
			Pool      string `json:"pool"`
		} `json:"placement"`
	}
	request(t, c, http.MethodPost, "/start?dry_run=true", startRequest, &preview, http.StatusOK)
	if !preview.DryRun || preview.Placement.Transport != "direct_session_runtime" || preview.Placement.Pool != pool {
		t.Fatalf("pool placement did not require direct runtime: %+v", preview)
	}
	var started searchSession
	request(t, c, http.MethodPost, "/start", startRequest, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("missing public session ID")
	}
	sessionPath := "/sessions/" + url.PathEscape(started.SessionID)
	proxyPath := "/" + url.PathEscape(started.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for {
			if err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil,
				http.StatusOK, http.StatusNoContent, http.StatusNotFound); err == nil {
				return
			}
			select {
			case <-ctx.Done():
				t.Errorf("delete route test session did not reach a terminal response")
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	})

	waitForSessionStatus(t, c, tag, started.SessionID, 4*time.Minute, "active")
	requireReadyRouteRuntime(t, c, proxyPath)
	suspendSession(t, c, started.SessionID, time.Minute)
	var status struct{ Status string }
	request(t, c, http.MethodGet, proxyPath+"/status", nil, &status, http.StatusOK)
	if status.Status != "suspended" {
		t.Fatalf("route served status %q after suspend", status.Status)
	}
	var resume struct {
		Error struct {
			Code      string `json:"code"`
			SessionID string `json:"session_id"`
		} `json:"error"`
	}
	request(t, c, http.MethodGet, proxyPath+"/messages", nil, &resume, http.StatusServiceUnavailable)
	if resume.Error.Code != "session_resuming" || resume.Error.SessionID != started.SessionID {
		t.Fatalf("ordinary request did not stop at the resume boundary: %+v", resume.Error)
	}
	waitForSessionStatus(t, c, tag, started.SessionID, 3*time.Minute, "active")
	requireReadyRouteRuntime(t, c, proxyPath)
	requirePublicRoute(t, c, tag, started.SessionID)

	request(t, c, http.MethodDelete, sessionPath, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent)
	deadline := time.Now().Add(time.Minute)
	for len(readRouteSessions(t, c, tag)) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("deleted route remained visible in search")
		}
		time.Sleep(2 * time.Second)
	}
	for range 4 {
		request(t, c, http.MethodGet, proxyPath+"/status", nil, nil, http.StatusNotFound)
		requirePublicRoute(t, c, tag, "")
		time.Sleep(2 * time.Second)
	}
}

func requireReadyRouteRuntime(t *testing.T, c *apitest.Client, proxyPath string) {
	t.Helper()
	var health struct {
		Status string `json:"status"`
	}
	// Check immediately after active appears in search. A manager heartbeat
	// must not publish readiness while the direct runtime still cannot answer.
	request(t, c, http.MethodGet, proxyPath+"/status", nil, &health, http.StatusOK)
	if health.Status != "stable" && health.Status != "active" {
		t.Fatalf("active public route did not reach a ready runtime: status=%q", health.Status)
	}
}

func readRouteSessions(t *testing.T, c *apitest.Client, tag string) []searchSession {
	t.Helper()
	var out struct {
		Sessions []searchSession `json:"sessions"`
	}
	request(t, c, http.MethodGet, "/search?scope=user&tag.e2e_run="+url.QueryEscape(tag), nil, &out, http.StatusOK)
	return out.Sessions
}

func requirePublicRoute(t *testing.T, c *apitest.Client, tag, wantID string) {
	t.Helper()
	sessions := readRouteSessions(t, c, tag)
	if wantID == "" && len(sessions) == 0 || len(sessions) == 1 && sessions[0].SessionID == wantID {
		return
	}
	encoded, _ := json.Marshal(sessions)
	t.Fatalf("search sessions = %s, expected only public route %q", encoded, wantID)
}
