//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type notificationHistory struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Delivered    bool    `json:"delivered"`
	Clicked      bool    `json:"clicked"`
	ErrorMessage *string `json:"error_message"`
}

// TestNotificationStateMachine observes the deployed notification path. A
// deliberately invalid Web Push key makes delivery fail deterministically;
// history must expose failed without also exposing delivered/clicked. Retrying
// is explicitly at-least-once: each API request creates a distinct attempt.
func TestNotificationStateMachine(t *testing.T) {
	c, _, _ := notificationFixture(t, client(t), "notification:subscribe", "notification:unsubscribe", "notification:send", "notification:history")
	name := apitest.UniqueName()
	endpoint := "https://fcm.googleapis.com/fcm/send/" + name
	request(t, c, http.MethodPost, "/notification/subscribe", map[string]any{
		"endpoint": endpoint,
		"keys":     map[string]string{"p256dh": "invalid-e2e-key", "auth": "invalid-e2e-auth"},
	}, nil, http.StatusOK)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/notification/subscribe", map[string]string{"endpoint": endpoint}, nil, http.StatusOK, http.StatusNotFound); err != nil {
			t.Errorf("notification subscription cleanup failed: %v", err)
		}
	})

	for attempt := 0; attempt < 2; attempt++ {
		request(t, c, http.MethodPost, "/notifications/send", map[string]string{
			"title": name, "body": "SM-14 deterministic failed delivery", "user_id": currentUserID(t, c),
		}, nil, http.StatusInternalServerError)
	}

	var history struct {
		Notifications []notificationHistory `json:"notifications"`
	}
	request(t, c, http.MethodGet, "/notifications/history?limit=100", nil, &history, http.StatusOK)
	var attempts []notificationHistory
	for _, row := range history.Notifications {
		if row.Title == name {
			attempts = append(attempts, row)
		}
	}
	if len(attempts) != 2 {
		t.Fatalf("at-least-once retry must record two distinct attempts, got %d", len(attempts))
	}
	if attempts[0].ID == attempts[1].ID {
		t.Fatal("retry reused a notification attempt ID")
	}
	for _, attempt := range attempts {
		if attempt.Delivered || attempt.Clicked || attempt.ErrorMessage == nil || *attempt.ErrorMessage == "" {
			t.Fatalf("failed attempt has contradictory state: %+v", attempt)
		}
	}
}

func currentUserID(t *testing.T, c *apitest.Client) string {
	t.Helper()
	var out struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &out, http.StatusOK)
	if out.PrincipalID == "" {
		t.Fatal("current user has no principal_id")
	}
	return out.PrincipalID
}
