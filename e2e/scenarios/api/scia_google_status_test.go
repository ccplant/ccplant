//go:build e2e

package api_test

import (
	"net/http"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSciaGoogleStatus(t *testing.T) {
	owner := client(t)
	reader, _ := userFileToken(t, owner, "", "session:read")
	creator, _ := userFileToken(t, owner, "", "session:create")
	const legacy = "/integrations/google-oauth/status"
	for _, path := range []string{legacy, "/integrations"} {
		request(t, creator, http.MethodGet, path, nil, nil, http.StatusForbidden)
	}
	missing := "/integrations/" + apitest.UniqueName()
	request(t, creator, http.MethodPost, missing+"/authorization-url", map[string]string{}, nil, http.StatusForbidden)
	request(t, reader, http.MethodPost, missing+"/revoke", nil, nil, http.StatusForbidden)

	var status map[string]any
	request(t, reader, http.MethodGet, legacy, nil, &status, http.StatusOK)
	for _, key := range []string{"enabled", "health_ok", "client_configured", "proxy_configured", "connected"} {
		if _, ok := status[key].(bool); !ok {
			t.Fatalf("missing or invalid legacy boolean %s", key)
		}
	}
	if status["enabled"] == false {
		request(t, reader, http.MethodPost, missing+"/authorization-url", map[string]string{}, nil, http.StatusNotFound)
		request(t, creator, http.MethodPost, missing+"/revoke", nil, nil, http.StatusNotFound)
	}
	var list map[string]any
	request(t, reader, http.MethodGet, "/integrations", nil, &list, http.StatusOK)
	if _, ok := list["integrations"]; !ok || list["enabled"] != status["enabled"] {
		t.Fatal("unexpected integration list or inconsistent enabled flag")
	}
}
