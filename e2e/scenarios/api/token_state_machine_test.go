//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type tokenStateCreateResponse struct {
	Token struct {
		ID string `json:"id"`
	} `json:"token"`
	PlaintextToken string `json:"plaintext_token"`
}

func TestTokenStateMachine(t *testing.T) {
	checkTokenStateMachine(t, client(t))
}

func checkTokenStateMachine(t *testing.T, c *apitest.Client) {
	t.Helper()
	create := func(expiresAt time.Time) tokenStateCreateResponse {
		var out tokenStateCreateResponse
		request(t, c, http.MethodPost, "/api-tokens", map[string]any{
			"name": apitest.UniqueName(), "scope": "personal",
			"permissions": []string{"session:read"},
			"expires_at":  expiresAt.UTC().Format(time.RFC3339),
		}, &out, http.StatusCreated)
		if out.Token.ID == "" || out.PlaintextToken == "" {
			t.Fatal("token creation did not return id and one-time credential")
		}
		return out
	}
	remove := func(id string) {
		request(t, c, http.MethodDelete, "/api-tokens/"+url.PathEscape(id), nil, nil, http.StatusNoContent)
	}

	expiring := create(time.Now().Add(3 * time.Second))
	t.Cleanup(func() { remove(expiring.Token.ID) })
	if status := authenticateWithNamedToken(t, c, expiring.PlaintextToken); status != http.StatusOK {
		t.Fatalf("valid token status=%d want=200", status)
	}
	time.Sleep(4 * time.Second)
	if status := authenticateWithNamedToken(t, c, expiring.PlaintextToken); status != http.StatusUnauthorized {
		t.Fatalf("expired token status=%d want=401", status)
	}
	remove(expiring.Token.ID)

	revoked := create(time.Now().Add(time.Minute))
	if status := authenticateWithNamedToken(t, c, revoked.PlaintextToken); status != http.StatusOK {
		t.Fatalf("pre-revoke token status=%d want=200", status)
	}
	remove(revoked.Token.ID)
	for i := 0; i < 3; i++ {
		if status := authenticateWithNamedToken(t, c, revoked.PlaintextToken); status != http.StatusUnauthorized {
			t.Fatalf("deleted token was reaccepted on attempt %d: status=%d", i+1, status)
		}
	}
}

func authenticateWithNamedToken(t *testing.T, c *apitest.Client, token string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/user/info", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal("token authentication request failed")
	}
	defer resp.Body.Close()
	return resp.StatusCode
}
