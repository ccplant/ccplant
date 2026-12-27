//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type e2eLocalUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Status   string `json:"status"`
}

func TestUserStateMachine(t *testing.T) {
	admin := client(t)
	username := "u-" + apitest.UniqueName()
	var user e2eLocalUser
	request(t, admin, http.MethodPost, "/admin/users", map[string]string{"username": username, "display_name": "SM-18 E2E"}, &user, http.StatusCreated)
	if user.ID == "" || user.Username != username || user.Status != "active" {
		t.Fatalf("created user = %+v", user)
	}
	userPath := "/admin/users/" + url.PathEscape(user.ID)
	var tokenID string
	t.Cleanup(func() {
		if tokenID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_ = admin.Do(ctx, http.MethodDelete, userPath+"/api-tokens/"+url.PathEscape(tokenID), nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := admin.Do(ctx, http.MethodDelete, userPath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup user: %v", err)
		}
		cancel()
	})

	var issued struct {
		Token struct {
			ID string `json:"id"`
		} `json:"token"`
		PlaintextToken string `json:"plaintext_token"`
	}
	request(t, admin, http.MethodPost, userPath+"/api-tokens", map[string]string{"name": "sm18", "expires_in": "10m"}, &issued, http.StatusCreated)
	tokenID = issued.Token.ID
	if tokenID == "" || issued.PlaintextToken == "" {
		t.Fatal("token response omitted metadata")
	}
	requireUserTokenStatus(t, admin, issued.PlaintextToken, http.StatusOK)

	transitionUser(t, admin, userPath, "active", "suspended", http.StatusOK)
	requireUserTokenStatus(t, admin, issued.PlaintextToken, http.StatusUnauthorized)
	transitionUser(t, admin, userPath, "suspended", "active", http.StatusOK)
	requireUserTokenStatus(t, admin, issued.PlaintextToken, http.StatusOK)

	transitionUser(t, admin, userPath, "active", "suspended", http.StatusOK)
	transitionUser(t, admin, userPath, "suspended", "inactive", http.StatusOK)
	transitionUser(t, admin, userPath, "suspended", "active", http.StatusConflict)
	transitionUser(t, admin, userPath, "inactive", "active", http.StatusConflict)
	requireUserTokenStatus(t, admin, issued.PlaintextToken, http.StatusUnauthorized)
	var persisted e2eLocalUser
	request(t, admin, http.MethodGet, userPath, nil, &persisted, http.StatusOK)
	if persisted.Status != "inactive" {
		t.Fatalf("stale restore revived user: %+v", persisted)
	}
}

func transitionUser(t *testing.T, c *apitest.Client, path, from, to string, status int) {
	t.Helper()
	request(t, c, http.MethodPut, path+"/status", map[string]string{"from": from, "to": to}, nil, status)
}

func requireUserTokenStatus(t *testing.T, c *apitest.Client, token string, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/user/info", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", token)
	res, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	if res.StatusCode != want {
		t.Fatalf("user token status = %d, want %d", res.StatusCode, want)
	}
}
