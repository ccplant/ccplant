//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionManagerAdminLogsScope(t *testing.T) {
	admin := client(t)
	for _, tc := range []struct {
		scope string
		want  int
	}{
		{"user", http.StatusNotFound},
		// Only a system manager reaches the control channel check.
		{"system", http.StatusServiceUnavailable},
	} {
		t.Run(tc.scope, func(t *testing.T) {
			var pending struct {
				Manager struct {
					ID string `json:"id"`
				} `json:"manager"`
				RegistrationToken string `json:"registration_token"`
			}
			request(t, admin, http.MethodPost, "/session-managers/registration-tokens",
				map[string]string{"name": apitest.UniqueName(), "scope": tc.scope}, &pending, http.StatusCreated)
			if pending.Manager.ID == "" {
				t.Fatal("missing manager ID")
			}
			path := "/session-managers/" + url.PathEscape(pending.Manager.ID)
			cleanupAuthorizationResource(t, admin, path)
			request(t, admin, http.MethodGet, "/admin"+path+"/logs", nil, nil, tc.want)
			if tc.scope != "system" {
				return
			}

			var enrolled struct {
				Token string `json:"connection_token"`
			}
			request(t, admin, http.MethodPost, "/session-managers/enroll", map[string]string{
				"instance_id": apitest.UniqueName(), "registration_token": pending.RegistrationToken,
			}, &enrolled, http.StatusOK)
			if enrolled.Token == "" {
				t.Fatal("missing connection token")
			}
			commands := "/internal/external-session-managers/" + url.PathEscape(pending.Manager.ID) + "/control/commands?wait=100ms"
			request(t, admin.WithBearer(enrolled.Token), http.MethodGet, commands, nil, nil, http.StatusNoContent)
		})
	}
}
