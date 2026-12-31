//go:build e2e

package api_test

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestAuthStatusCompatibility(t *testing.T) {
	c := client(t)
	anonymous := &apitest.Client{BaseURL: c.BaseURL, HTTP: c.HTTP}
	request(t, anonymous, "GET", "/auth/status", nil, nil, 401, 403)
	var legacy struct {
		Authenticated bool
		UserID        string `json:"user_id"`
		AuthType      string `json:"auth_type"`
		Role          string
		Permissions   []string
	}
	request(t, c, "GET", "/auth/status", nil, &legacy, 200)
	if !legacy.Authenticated || legacy.UserID == "" || legacy.AuthType == "" || legacy.Role == "" || len(legacy.Permissions) == 0 {
		t.Fatal("missing legacy identity or permissions")
	}

	var current struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, "GET", "/user/info", nil, &current, 200)
	if current.PrincipalID != legacy.UserID {
		t.Fatal("legacy user_id differs from current principal_id")
	}

	base := strings.TrimRight(os.Getenv("E2E_TARGET_FRONTEND_URL"), "/")
	origin, err := url.Parse(base)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil || origin.RequestURI() != "/" {
		t.Fatal("E2E_TARGET_FRONTEND_URL must be a trusted HTTPS frontend origin")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := *c.HTTP
	httpClient.Jar = jar
	web := &apitest.Client{BaseURL: base, HTTP: &httpClient}
	check := func(authenticated, kind string) {
		t.Helper()
		out := object(t, web, "/api/auth/status")
		if string(out["authenticated"]) != authenticated || string(out["auth_type"]) != kind {
			t.Fatal("unexpected Web cookie status")
		}
		for _, key := range []string{"user_id", "role", "permissions", "github_user", "access_token"} {
			if _, ok := out[key]; ok {
				t.Fatalf("unexpected Web field %s", key)
			}
		}
	}
	check("false", "")
	request(t, web, "POST", "/api/auth/login", map[string]string{"apiKey": os.Getenv("E2E_AUTH_VALUE")}, nil, 200)
	check("true", `"api_key"`)
	jar.SetCookies(origin, []*http.Cookie{{Name: "agentapi_token", Path: "/", MaxAge: -1, Secure: true}})
	check("false", "")
}
