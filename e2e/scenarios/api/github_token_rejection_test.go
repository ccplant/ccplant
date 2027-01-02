//go:build e2e

package api_test

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestGitHubTokenRejection(t *testing.T) {
	if os.Getenv("E2E_AUTH_TYPE") != "bearer" || strings.TrimSpace(os.Getenv("E2E_AUTH_VALUE")) == "" {
		t.Fatal("a valid GitHub bearer token is required")
	}
	c := client(t)
	for _, path := range []string{"/user/info", "/auth/status"} {
		request(t, c, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
	}
	for _, invalid := range []string{"ccp-gh-v1.invalid", "ccp-session-v1.invalid"} {
		request(t, c.WithBearer(invalid), http.MethodGet, "/user/info", nil, nil, http.StatusUnauthorized)
	}
}
