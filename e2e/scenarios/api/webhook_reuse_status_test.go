//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestWebhookReuseStatus(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow the webhook session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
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
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(session.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
				cancel()
				if err != nil {
					t.Errorf("delete webhook session %s: %v", session.SessionID, err)
				}
			}
			if len(sessions) == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("webhook sessions remain: %+v", sessions)
				return
			}
			time.Sleep(2 * time.Second)
		}
	})

	var created webhookConfigState
	request(t, c, http.MethodPost, "/webhooks", map[string]any{
		"name": name, "scope": "user", "status": "active", "type": "custom",
		"secret": secret, "signature_type": "static", "signature_header": "X-E2E-Token",
		"max_sessions": 1,
		"triggers": []any{map[string]any{
			"name": "always", "enabled": true, "conditions": map[string]any{"go_template": "{{ true }}"},
		}},
		"session_config": map[string]any{
			"initial_message_template": "Acknowledge the initial webhook briefly.",
			"reuse_message_template":   "Handle the reused webhook and remain busy long enough for status observation.",
			"reuse_session":            true,
			"tags":                     map[string]string{"e2e_run": name},
			"params": map[string]any{
				"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "pi"),
				"session_ttl": "15m", "docker": map[string]any{"enabled": false},
			},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" || created.Status != "active" {
		t.Fatalf("unexpected created webhook state: %+v", created)
	}
	webhookPath = "/webhooks/" + url.PathEscape(created.ID)
	hookPath := "/hooks/custom/" + url.PathEscape(created.ID)

	first := deliverCustomWebhook(t, c, hookPath, secret, []byte(`{"event":"initial"}`), http.StatusOK)
	if first.SessionID == "" {
		t.Fatal("first webhook delivery did not create a session")
	}
	sessionID = first.SessionID
	waitForSessionStatus(t, c, name, sessionID, 4*time.Minute, "active")

	second := deliverCustomWebhook(t, c, hookPath, secret, []byte(`{"event":"reuse"}`), http.StatusOK)
	if second.SessionID != sessionID {
		t.Fatalf("reuse created another session: first=%q second=%q", sessionID, second.SessionID)
	}
	sessions := webhookSessions(t, c, searchPath)
	if len(sessions) != 1 || sessions[0].SessionID != sessionID {
		t.Fatalf("reuse did not preserve exactly one session: %+v", sessions)
	}
	if got := strings.ToLower(sessions[0].Status); got != "running" {
		t.Fatalf("reused webhook session status=%q, want running", got)
	}
}
