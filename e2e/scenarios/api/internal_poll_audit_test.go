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

func TestInternalPollAudit(t *testing.T) {
	c := client(t)
	admin := c
	if token := os.Getenv("E2E_AUDIT_ADMIN_BEARER"); token != "" {
		admin = c.WithBearer(token)
	}

	name := apitest.UniqueName()
	var pending struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		RegistrationToken string `json:"registration_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]string{
		"name": name, "scope": "user",
	}, &pending, http.StatusCreated)
	if pending.Manager.ID == "" {
		t.Fatal("manager ID is missing")
	}
	managerID := url.PathEscape(pending.Manager.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/session-managers/"+managerID, nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete temporary manager: %v", err)
		}
	})

	var enrolled struct {
		ConnectionToken string `json:"connection_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/enroll", map[string]string{
		"instance_id": name, "registration_token": pending.RegistrationToken,
	}, &enrolled, http.StatusOK)
	if enrolled.ConnectionToken == "" {
		t.Fatal("manager connection token is missing")
	}

	const current = "/internal/external-session-manager/control/commands"
	const legacy = "/internal/external-session-managers/:managerId/control/commands"
	for _, tc := range []struct {
		name, route, token string
		status             int
	}{
		{"current/empty poll", current, enrolled.ConnectionToken, http.StatusNoContent},
		{"current/missing credential", current, "", http.StatusUnauthorized},
		{"legacy/empty poll", legacy, enrolled.ConnectionToken, http.StatusNoContent},
		{"legacy/missing credential", legacy, "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := strings.Replace(tc.route, ":managerId", managerID, 1) + "?wait=100ms"
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.BaseURL+path, nil)
			if err != nil {
				t.Fatal("build poll request")
			}
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			resp, err := c.HTTP.Do(req)
			if err != nil {
				t.Fatal("poll request failed")
			}
			resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("poll HTTP %d, want %d", resp.StatusCode, tc.status)
			}
			id := resp.Header.Get("X-Audit-Event-ID")
			if tc.status == http.StatusNoContent {
				if id != "" {
					t.Fatal("empty poll returned an audit event ID")
				}
				return
			}
			if id == "" {
				t.Fatal("unauthorized poll did not return an audit event ID")
			}

			var event struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
				API  struct {
					Method string `json:"method"`
					Route  string `json:"route"`
					Status int    `json:"status"`
				} `json:"api"`
			}
			request(t, admin, http.MethodGet, "/admin/audit-events/"+url.PathEscape(id), nil, &event, http.StatusOK)
			if event.ID != id || event.Kind != "api" || event.API.Method != http.MethodGet ||
				event.API.Route != tc.route || event.API.Status != tc.status {
				t.Fatal("unauthorized poll audit event does not match the response")
			}
		})
	}
}
