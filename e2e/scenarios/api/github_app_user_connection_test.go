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

type githubConnectionE2E struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	AuthType         string `json:"auth_type"`
	OAuthScope       string `json:"oauth_scope"`
	SecretConfigured bool   `json:"secret_configured"`
}

func TestGitHubAppUserConnection(t *testing.T) {
	c := client(t)
	name := "github-app-user-" + apitest.UniqueName()
	secretValue := "e2e-client-secret-" + apitest.UniqueName()
	var created githubConnectionE2E
	request(t, c, http.MethodPost, "/admin/github-connections", map[string]any{
		"name": name, "auth_type": "github_app_user",
		"base_url": "https://github.com", "api_url": "https://api.github.com",
		"oauth_client_id": "e2e-client-id", "oauth_scope": "repo read:org",
		"enabled": true, "show_on_login": true, "allow_user_creation": false,
		"oauth_client_secret": map[string]any{"source": "encrypted", "value": secretValue},
	}, &created, http.StatusCreated)
	if created.ID == "" || created.Name != name || created.AuthType != "github_app_user" || created.OAuthScope != "offline_access" || !created.SecretConfigured {
		t.Fatalf("unexpected GitHub App user connection: %+v", created)
	}
	path := "/admin/github-connections/" + url.PathEscape(created.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete GitHub App user connection: %v", err)
		}
	})

	var listed struct {
		Connections []githubConnectionE2E `json:"connections"`
	}
	request(t, c, http.MethodGet, "/admin/github-connections", nil, &listed, http.StatusOK)
	found := false
	for _, connection := range listed.Connections {
		found = found || connection.ID == created.ID && connection.AuthType == "github_app_user" && connection.OAuthScope == "offline_access"
	}
	if !found {
		t.Fatal("created GitHub App user connection is missing from the admin list")
	}

	frontendURL := strings.TrimSuffix(strings.TrimSpace(os.Getenv("E2E_TARGET_FRONTEND_URL")), "/")
	if frontendURL == "" {
		t.Fatal("E2E_TARGET_FRONTEND_URL is required")
	}
	var login struct {
		AuthURL string `json:"auth_url"`
	}
	request(t, c, http.MethodPost, "/github-connections/login", map[string]string{
		"connection_id": created.ID,
		"callback_url":  frontendURL + "/api/v1/auth/github-connections/callback",
	}, &login, http.StatusOK)
	authorizationURL, err := url.Parse(login.AuthURL)
	if err != nil {
		t.Fatalf("parse authorization URL: %v", err)
	}
	if authorizationURL.Query().Get("scope") != "offline_access" {
		t.Fatalf("authorization scope = %q, want offline_access", authorizationURL.Query().Get("scope"))
	}
	if strings.Contains(login.AuthURL, secretValue) {
		t.Fatal("authorization response exposed the client secret")
	}
}
