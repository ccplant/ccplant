//go:build e2e

package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestSlackWorkerAuthorizationBoundary verifies the public side of the Slack
// worker boundary without requiring a real Slack delivery. User credentials
// cannot call either internal worker role, malformed identity registration is
// rejected atomically, and challenge secrets are never projected by settings.
func TestSlackWorkerAuthorizationBoundary(t *testing.T) {
	c := client(t)
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}

	request(t, c, http.MethodGet, "/internal/worker/sessions", nil, nil, http.StatusUnauthorized)
	request(t, c, http.MethodGet, "/internal/slack-worker/sessions", nil, nil, http.StatusUnauthorized)

	settingsPath := "/settings/" + url.PathEscape(user.PrincipalID)
	var before map[string]any
	request(t, c, http.MethodGet, settingsPath, nil, &before, http.StatusOK)
	request(t, c, http.MethodPut, settingsPath, map[string]any{"slack_identity": map[string]string{
		"connection_id": "managed", "workspace_id": "T-E2E", "member_id": "U-E2E",
	}}, nil, http.StatusBadRequest)
	challengeStatus := http.StatusBadRequest
	if required, _ := before["slack_identity_challenge_required"].(bool); !required {
		challengeStatus = http.StatusConflict
	}
	request(t, c, http.MethodPost, settingsPath+"/slack-identity/challenge", map[string]string{"member_id": "not a slack id"}, nil, challengeStatus)

	var after map[string]any
	request(t, c, http.MethodGet, settingsPath, nil, &after, http.StatusOK)
	if string(mustJSON(t, before["slack_identity"])) != string(mustJSON(t, after["slack_identity"])) {
		t.Fatal("rejected identity mutations must leave the stored identity unchanged")
	}
	encoded := strings.ToLower(string(mustJSON(t, after)))
	for _, forbidden := range []string{"attempts_remaining", "\"hash\"", "\"salt\""} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("settings response exposed challenge field %q", forbidden)
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal response fragment: %v", err)
	}
	return encoded
}
