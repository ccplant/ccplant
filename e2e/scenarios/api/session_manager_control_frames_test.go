//go:build e2e

package api_test

import (
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionManagerControlFrames(t *testing.T) {
	owner := client(t)
	var registration struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		Token string `json:"registration_token"`
	}
	request(t, owner, "POST", "/session-managers/registration-tokens", map[string]string{
		"name": apitest.UniqueName(), "scope": "user",
	}, &registration, 201)
	id := url.PathEscape(registration.Manager.ID)
	if id == "" {
		t.Fatal("missing manager ID")
	}
	path := "/session-managers/" + id
	cleanupAuthorizationResource(t, owner, path)
	var connection struct {
		Token string `json:"connection_token"`
	}
	request(t, owner, "POST", "/session-managers/enroll", map[string]string{
		"instance_id": apitest.UniqueName(), "registration_token": registration.Token,
	}, &connection, 200)
	if connection.Token == "" {
		t.Fatal("missing manager credential")
	}
	manager := owner.WithBearer(connection.Token)
	const current = "/internal/external-session-manager/control/frames"
	const legacyBase = "/internal/external-session-managers/"
	legacy := legacyBase + id + "/control/frames"
	// An unowned request reaches the ownership check but cannot write or ACK.
	body := map[string]any{"frames": []map[string]string{{"id": apitest.UniqueName(), "request_id": apitest.UniqueName()}}}
	request(t, manager, "POST", legacyBase+id+"-other/control/frames", body, nil, 401)
	for _, endpoint := range []string{current, legacy} {
		request(t, manager, "POST", endpoint, map[string]any{"frames": []any{}}, nil, 400)
		request(t, manager, "POST", endpoint, body, nil, 403)
	}
	request(t, owner, "POST", path+"/registration-token", nil, nil, 200)
	for _, endpoint := range []string{current, legacy} {
		request(t, manager, "POST", endpoint, body, nil, 401)
	}
}
