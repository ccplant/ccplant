//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// Notification permission fixtures use ephemeral local users without real devices.
func notificationFixture(t *testing.T, admin *apitest.Client, permissions ...string) (*apitest.Client, string, string) {
	t.Helper()
	return notificationRoleFixture(t, admin, "user", permissions...)
}
func notificationRoleFixture(t *testing.T, admin *apitest.Client, role string, permissions ...string) (*apitest.Client, string, string) {
	t.Helper()
	var u e2eLocalUser
	request(t, admin, http.MethodPost, "/admin/users", map[string]string{"username": "n-" + apitest.UniqueName(), "role": role}, &u, http.StatusCreated)
	if u.ID == "" {
		t.Fatal("missing fixture id")
	}
	path := "/admin/users/" + url.PathEscape(u.ID)
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	var tok tokenStateCreateResponse
	request(t, admin, http.MethodPost, path+"/api-tokens", map[string]any{"name": apitest.UniqueName(), "expires_in": "10m", "permissions": permissions}, &tok, http.StatusCreated)
	if tok.Token.ID == "" || tok.PlaintextToken == "" {
		t.Fatal("missing fixture token")
	}
	tokenPath := path + "/api-tokens/" + url.PathEscape(tok.Token.ID)
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, tokenPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	return admin.WithBearer(tok.PlaintextToken), u.ID, tokenPath
}

func TestNotificationPermissions(t *testing.T) {
	admin := client(t)
	admin.HTTP.Timeout = time.Minute
	ops := []string{"notification:history", "notification:send", "notification:subscribe", "notification:list_subscriptions", "notification:unsubscribe", "notification:mark_read", "notification:webhook", "notification:configure"}
	owner, id, revoke := notificationFixture(t, admin, ops...)
	other, foreign, _ := notificationFixture(t, admin, ops...)
	generic, _, _ := notificationFixture(t, admin)
	settings := map[string]any{"notification_channels": []string{"web"}}
	request(t, owner, http.MethodPut, "/settings/"+url.PathEscape(id), settings, nil, http.StatusForbidden)
	writer, writerID, _ := notificationFixture(t, admin, "notification:configure", "settings:write")
	request(t, writer, http.MethodPut, "/settings/"+url.PathEscape(foreign), settings, nil, http.StatusForbidden)
	request(t, writer, http.MethodPut, "/settings/"+url.PathEscape(writerID), settings, nil, http.StatusOK)
	const sub = "/notification/subscribe"
	const history = "/notifications/history"
	const send = "/notifications/send"
	request(t, generic, http.MethodGet, history, nil, nil, http.StatusForbidden)
	request(t, generic, http.MethodGet, sub, nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodGet, history+"?user_id="+url.QueryEscape(foreign), nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodPut, "/settings/"+url.PathEscape(foreign), map[string]any{"notification_channels": []string{"web"}}, nil, http.StatusForbidden)
	msg := map[string]string{"user_id": foreign, "title": apitest.UniqueName(), "body": "fixture"}
	request(t, owner, http.MethodPost, send, msg, nil, http.StatusForbidden)
	request(t, admin, http.MethodPost, send, msg, nil, http.StatusOK)
	msg["user_id"] = id
	request(t, owner, http.MethodPost, send, msg, nil, http.StatusOK)
	request(t, owner, http.MethodPost, "/notifications/webhook", map[string]string{"session_id": apitest.UniqueName(), "event_type": "error"}, nil, http.StatusNotFound)
	endpoint := "https://fcm.googleapis.com/fcm/send/" + apitest.UniqueName()
	body := map[string]any{"endpoint": endpoint, "keys": map[string]string{"p256dh": "invalid", "auth": "invalid"}}
	request(t, owner, http.MethodPost, sub, body, nil, http.StatusOK)
	var rows []struct {
		ID   string            `json:"id"`
		Keys map[string]string `json:"keys"`
	}
	request(t, owner, http.MethodGet, sub, nil, &rows, http.StatusOK)
	if len(rows) != 1 || rows[0].ID == "" || len(rows[0].Keys) != 0 {
		t.Fatal("invalid subscription metadata")
	}
	first := rows[0].ID
	request(t, other, http.MethodDelete, sub, body, nil, http.StatusNotFound)
	request(t, owner, http.MethodDelete, sub, body, nil, http.StatusOK)
	request(t, owner, http.MethodPost, sub, body, nil, http.StatusOK)
	request(t, owner, http.MethodGet, sub, nil, &rows, http.StatusOK)
	if len(rows) != 1 || rows[0].ID == first {
		t.Fatal("subscription id reused")
	}
	request(t, owner, http.MethodDelete, sub, map[string]string{"endpoint": endpoint, "subscription_id": first}, nil, http.StatusNotFound)
	request(t, owner, http.MethodPost, send, msg, nil, http.StatusInternalServerError)
	var page struct {
		Notifications []notificationHistory `json:"notifications"`
	}
	request(t, owner, http.MethodGet, history, nil, &page, http.StatusOK)
	if len(page.Notifications) != 1 || page.Notifications[0].Delivered {
		t.Fatal("missing deterministic failure")
	}
	mark := history + "/" + url.PathEscape(page.Notifications[0].ID) + "/read"
	request(t, other, http.MethodPost, mark, nil, nil, http.StatusNotFound)
	request(t, owner, http.MethodPost, mark, nil, nil, http.StatusNotFound)
	request(t, other, http.MethodGet, history, nil, &page, http.StatusOK)
	if len(page.Notifications) != 0 {
		t.Fatal("history crossed owners")
	}
	request(t, owner, http.MethodDelete, sub, body, nil, http.StatusOK)
	request(t, admin, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	request(t, owner, http.MethodGet, history, nil, nil, http.StatusUnauthorized)
}

func TestNotificationSessionAdmin(t *testing.T) {
	pool := os.Getenv("E2E_PARAM_POOL")
	if pool == "" || os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Fatal("dedicated pool required")
	}
	admin := client(t)
	admin.HTTP.Timeout = time.Minute
	// Local fixture tokens cannot delegate Session start. Require an empty device list.
	var subs []struct {
		ID string `json:"id"`
	}
	request(t, admin, http.MethodGet, "/notification/subscribe", nil, &subs, 200)
	if len(subs) != 0 {
		t.Fatal("isolated Preview without subscriptions required")
	}
	sender, _, _ := notificationRoleFixture(t, admin, "admin", "notification:send")
	other, foreign, _ := notificationFixture(t, admin, "notification:send")
	request(t, sender, http.MethodPost, "/notifications/send", map[string]string{"user_id": foreign, "title": "test", "body": "fixture"}, nil, 200)
	var session searchSession
	tag := apitest.UniqueName()
	input := map[string]any{"scope": "user", "tags": map[string]string{"e2e_run": tag}, "params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m", "docker": map[string]bool{"enabled": false}}}
	request(t, admin, http.MethodPost, "/start", input, &session, 200, 201, 202)
	if session.SessionID == "" {
		t.Fatal("missing session")
	}
	path := "/sessions/" + url.PathEscape(session.SessionID)
	deleted := false
	t.Cleanup(func() {
		if !deleted {
			deleteAndWaitForNoRunnerOwner(t, admin, path, session.SessionID, 2*time.Minute)
		}
	})
	waitForSessionStatus(t, admin, tag, session.SessionID, 4*time.Minute, "active", "running", "stable")
	msg := map[string]string{"session_id": session.SessionID, "title": apitest.UniqueName(), "body": "fixture"}
	const send = "/notifications/send"
	request(t, admin, http.MethodPost, send, msg, nil, 200)
	request(t, other, http.MethodPost, send, msg, nil, 404)
	request(t, admin, http.MethodPost, send, msg, nil, 200)
	request(t, sender, http.MethodPost, send, msg, nil, 200)
	msg["user_id"] = foreign
	request(t, sender, http.MethodPost, send, msg, nil, 403)
	delete(msg, "user_id")
	deleteAndWaitForNoRunnerOwner(t, admin, path, session.SessionID, 2*time.Minute)
	deleted = true
	request(t, sender, http.MethodPost, send, msg, nil, 404)
}
