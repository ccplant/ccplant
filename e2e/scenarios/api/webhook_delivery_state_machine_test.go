//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestWebhookDeliveryStateMachine(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow the webhook session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}
	c := client(t)
	name := apitest.UniqueName()
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		t.Fatal("generate webhook secret")
	}
	secret := hex.EncodeToString(secretBytes)
	var created struct {
		ID         string `json:"id"`
		WebhookURL string `json:"webhook_url"`
	}
	request(t, c, http.MethodPost, "/webhooks", map[string]any{
		"name": name, "scope": "user", "status": "active", "type": "github", "secret": secret,
		"github":   map[string]any{"allowed_events": []string{"push"}},
		"triggers": []any{map[string]any{"name": "push", "enabled": true, "conditions": map[string]any{"github": map[string]any{"events": []string{"push"}}}}},
		"session_config": map[string]any{
			"initial_message_template": "SM-16 delivery verification", "tags": map[string]string{"e2e_run": name},
			"params": map[string]any{"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"), "credential_source": "none", "session_ttl": "15m", "docker": map[string]any{"enabled": false}},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" || created.WebhookURL == "" {
		t.Fatal("create webhook response lacks id or URL")
	}
	webhookPath := "/webhooks/" + url.PathEscape(created.ID)
	var sessionID string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if sessionID != "" {
			if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("cleanup webhook session: %v", err)
			}
		}
		if err := c.Do(ctx, http.MethodDelete, webhookPath, nil, nil, http.StatusOK, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup webhook: %v", err)
		}
	})

	body := []byte(`{"ref":"refs/heads/main","repository":{"full_name":"ccplant/ccplant","default_branch":"main"},"sender":{"login":"sm16-e2e","id":1}}`)
	deliveryID := apitest.UniqueName()
	first := postGitHubDelivery(t, created.WebhookURL, secret, deliveryID, body)
	sessionID = first.SessionID
	if sessionID == "" {
		t.Fatal("first delivery did not create a session")
	}
	second := postGitHubDelivery(t, created.WebhookURL, secret, deliveryID, body)
	if second.SessionID != sessionID {
		t.Fatalf("duplicate delivery session_id differs: got %q", second.SessionID)
	}
	var senderCredentialSessions struct {
		Sessions []searchSession `json:"sessions"`
	}
	request(t, c, http.MethodGet, "/search?scope=user&tag.e2e_run="+url.QueryEscape(name)+"&tag.credential_source=github_sender", nil, &senderCredentialSessions, http.StatusOK)
	if len(senderCredentialSessions.Sessions) != 0 {
		t.Fatalf("credential_source=none was overridden by GitHub sender metadata: %+v", senderCredentialSessions.Sessions)
	}

	var got struct {
		DeliveryCount int64 `json:"delivery_count"`
		LastDelivery  struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			SessionID string `json:"session_id"`
		} `json:"last_delivery"`
	}
	request(t, c, http.MethodGet, webhookPath, nil, &got, http.StatusOK)
	if got.DeliveryCount != 1 || got.LastDelivery.ID != deliveryID || got.LastDelivery.Status != "processed" || got.LastDelivery.SessionID != sessionID {
		t.Fatalf("terminal delivery mismatch: count=%d status=%q", got.DeliveryCount, got.LastDelivery.Status)
	}
}

type webhookDeliveryResponse struct {
	SessionID string `json:"session_id"`
}

func postGitHubDelivery(t *testing.T, target, secret, deliveryID string, body []byte) webhookDeliveryResponse {
	t.Helper()
	return postGitHubEvent(t, target, secret, deliveryID, "push", body)
}

func postGitHubEvent(t *testing.T, target, secret, deliveryID, event string, body []byte) webhookDeliveryResponse {
	t.Helper()
	h := hmac.New(sha256.New, []byte(secret))
	_, _ = h.Write(body)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal("create delivery request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", deliveryID)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(h.Sum(nil)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal("webhook delivery request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, res.Body)
		t.Fatalf("webhook delivery returned HTTP %d", res.StatusCode)
	}
	var out webhookDeliveryResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		t.Fatal("decode webhook delivery response")
	}
	return out
}
