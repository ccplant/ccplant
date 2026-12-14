//go:build e2e

package api_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestProfileModelEndpointAPIKeyProvisioning(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}

	keyBytes := make([]byte, 24)
	if _, err := rand.Read(keyBytes); err != nil {
		t.Fatal(err)
	}
	apiKey := "ccplant-e2e-" + hex.EncodeToString(keyBytes)
	c := client(t)
	name := apitest.UniqueName()
	var profile struct {
		ID     string `json:"id"`
		Config struct {
			ClaudeConnection map[string]interface{} `json:"claude_connection"`
		} `json:"config"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "description": "E2E endpoint-path API-key provisioning; automatically deleted",
		"scope": "user", "is_default": false,
		"config": map[string]any{
			"pool":   pool,
			"params": map[string]any{"agent_type": "claude-acp", "claude_auth_mode": "anthropic_compatible"},
			"claude_connection": map[string]any{
				"mode": "anthropic_compatible", "authentication": "api_key", "api_key": apiKey,
				"base_url":      envOrDefault("E2E_PARAM_MODEL_BASE_URL", "https://ai-gateway.lolipop.jp/anthropic"),
				"endpoint_path": envOrDefault("E2E_PARAM_MODEL_ENDPOINT_PATH", "/v1/messages"),
				"model":         envOrDefault("E2E_PARAM_MODEL", "anthropic/claude-sonnet-5-5"),
			},
		},
	}, &profile, http.StatusCreated)
	apiKey = ""
	if profile.ID == "" {
		t.Fatal("profile creation returned no ID")
	}
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup profile: %v", err)
		}
	})
	if profile.Config.ClaudeConnection["has_api_key"] != true {
		t.Fatal("profile response did not confirm the stored API key")
	}
	if _, exposed := profile.Config.ClaudeConnection["api_key"]; exposed {
		t.Fatal("profile response exposed the write-only API key")
	}

	tag := name + "-session"
	var started struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profile.ID, "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": "claude-acp", "session_ttl": "10m"},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("start response returned no session ID")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(started.SessionID), nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("cleanup session: %v", err)
		}
	})

	waitForSessionStatus(t, c, tag, started.SessionID, 4*time.Minute, "active", "running", "stable")
	t.Log("profile API key survived provision serialization and the endpoint relay reached an active runtime")
}
