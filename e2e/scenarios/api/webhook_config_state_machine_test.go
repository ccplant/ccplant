//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type webhookConfigState struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type webhookConfigDeliveryResponse struct {
	Message   string `json:"message"`
	SessionID string `json:"session_id"`
}

func TestWebhookConfigStateMachine(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow the webhook session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated session pool")
	}
	c := client(t)
	name := apitest.UniqueName()
	secret := apitest.UniqueName()
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var webhookPath, sessionID string

	t.Cleanup(func() {
		if webhookPath != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.Do(ctx, http.MethodDelete, webhookPath, nil, nil, http.StatusOK, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete webhook: %v", err)
			}
		}
		deadline := time.Now().Add(90 * time.Second)
		for {
			sessions := webhookSessions(t, c, searchPath)
			for _, session := range sessions {
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(session.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound)
				cancel()
				if err != nil {
					t.Errorf("delete webhook-owned session %s: %v", session.SessionID, err)
				}
			}
			if len(sessions) == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("webhook-owned sessions remain: %+v", sessions)
				return
			}
			time.Sleep(2 * time.Second)
		}
	})

	var created webhookConfigState
	request(t, c, http.MethodPost, "/webhooks", map[string]any{
		"name": name, "scope": "user", "status": "paused", "type": "custom",
		"secret": secret, "signature_type": "static", "signature_header": "X-E2E-Token",
		"max_sessions": 1,
		"triggers": []any{map[string]any{
			"name": "always", "enabled": true, "conditions": map[string]any{"go_template": "{{ true }}"},
		}},
		"session_config": map[string]any{
			"tags":   map[string]string{"e2e_run": name},
			"params": map[string]string{"pool": pool, "agent_type": "pi"},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" || created.Status != "paused" {
		t.Fatalf("unexpected created webhook state: %+v", created)
	}
	webhookPath = "/webhooks/" + url.PathEscape(created.ID)
	hookPath := "/hooks/custom/" + url.PathEscape(created.ID)

	paused := deliverCustomWebhook(t, c, hookPath, secret, []byte(`{"event":"paused"}`), http.StatusOK)
	if paused.Message != "Webhook is paused" || paused.SessionID != "" {
		t.Fatalf("paused webhook processed delivery: %+v", paused)
	}
	if sessions := webhookSessions(t, c, searchPath); len(sessions) != 0 {
		t.Fatalf("paused webhook created sessions: %+v", sessions)
	}

	var active webhookConfigState
	request(t, c, http.MethodPut, webhookPath, map[string]string{"status": "active"}, &active, http.StatusOK)
	if active.Status != "active" {
		t.Fatalf("webhook did not resume: %+v", active)
	}
	launched := deliverCustomWebhook(t, c, hookPath, secret, []byte(`{"event":"active"}`), http.StatusOK)
	if launched.Message != "Session created" || launched.SessionID == "" {
		t.Fatalf("active webhook did not create a session: %+v", launched)
	}
	sessionID = launched.SessionID
	if sessions := webhookSessions(t, c, searchPath); len(sessions) != 1 || sessions[0].SessionID != sessionID {
		t.Fatalf("active webhook session was not persisted: %+v", sessions)
	}

	var pausedAgain webhookConfigState
	request(t, c, http.MethodPut, webhookPath, map[string]string{"status": "paused"}, &pausedAgain, http.StatusOK)
	if pausedAgain.Status != "paused" {
		t.Fatalf("webhook did not pause: %+v", pausedAgain)
	}
	ignored := deliverCustomWebhook(t, c, hookPath, secret, []byte(`{"event":"paused-again"}`), http.StatusOK)
	if ignored.Message != "Webhook is paused" || ignored.SessionID != "" {
		t.Fatalf("re-paused webhook processed delivery: %+v", ignored)
	}
	if sessions := webhookSessions(t, c, searchPath); len(sessions) != 1 || sessions[0].SessionID != sessionID {
		t.Fatalf("session set changed after completed pause: %+v", sessions)
	}
}

func deliverCustomWebhook(t *testing.T, c *apitest.Client, path, secret string, payload []byte, expected int) webhookConfigDeliveryResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-E2E-Token", secret)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != expected {
		t.Fatalf("webhook delivery status=%d want=%d body=%s", resp.StatusCode, expected, body)
	}
	var result webhookConfigDeliveryResponse
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(fmt.Errorf("decode webhook response: %w", err))
	}
	return result
}

func webhookSessions(t *testing.T, c *apitest.Client, path string) []searchSession {
	t.Helper()
	var response struct {
		Sessions []searchSession `json:"sessions"`
	}
	request(t, c, http.MethodGet, path, nil, &response, http.StatusOK)
	return response.Sessions
}
