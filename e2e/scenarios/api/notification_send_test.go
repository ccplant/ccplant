//go:build e2e

package api_test

import (
	"net/http"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestNotificationSendFailures(t *testing.T) {
	admin := client(t)
	owner, id, _ := notificationFixture(t, admin, "notification:subscribe", "notification:unsubscribe", "notification:history", "notification:send")
	limited, other, revoke := notificationFixture(t, admin, "notification:history")
	request(t, limited, http.MethodGet, "/notifications/history", nil, nil, http.StatusOK)
	const send = "/notifications/send"
	msg := map[string]string{"title": apitest.UniqueName(), "body": "fixture", "user_id": other}
	request(t, limited, http.MethodPost, send, msg, nil, http.StatusForbidden)
	request(t, admin, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	request(t, limited, http.MethodPost, send, msg, nil, http.StatusUnauthorized)

	msg["user_id"] = id
	var accepted struct{ Success bool }
	request(t, owner, http.MethodPost, send, msg, &accepted, http.StatusOK)
	if !accepted.Success {
		t.Fatal("send without devices was not accepted")
	}

	const subscribe = "/notification/subscribe"
	endpoint := "https://fcm.googleapis.com/fcm/send/" + apitest.UniqueName()
	sub := map[string]any{"endpoint": endpoint, "keys": map[string]string{"p256dh": "invalid", "auth": "invalid"}}
	request(t, owner, http.MethodPost, subscribe, sub, nil, http.StatusOK)
	t.Cleanup(func() {
		request(t, owner, http.MethodDelete, subscribe, map[string]string{"endpoint": endpoint}, nil, 200, 404)
	})
	var failure struct{ Message string }
	request(t, owner, http.MethodPost, send, msg, &failure, http.StatusInternalServerError)
	if failure.Message != "Notification delivery failed" {
		t.Fatal("expected sanitized delivery failure")
	}
	var page struct{ Notifications []notificationHistory }
	request(t, owner, http.MethodGet, "/notifications/history", nil, &page, http.StatusOK)
	if len(page.Notifications) != 1 || page.Notifications[0].Title != msg["title"] || page.Notifications[0].Delivered {
		t.Fatal("expected exactly one failed delivery")
	}
}
