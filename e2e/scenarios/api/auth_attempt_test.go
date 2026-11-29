//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

type authAttempt struct {
	ID              string    `json:"attempt_id"`
	Status          string    `json:"status"`
	VerificationURI string    `json:"verification_uri"`
	ExpiresAt       time.Time `json:"expires_at"`
}

func TestAuthAttemptStateMachine(t *testing.T) {
	managerID := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID"))
	if managerID == "" {
		t.Fatal("E2E_PARAM_MANAGER_ID must identify the dedicated preview Session Manager")
	}
	c := client(t)
	for _, provider := range []struct {
		name, start, attempt, idPrefix string
	}{
		{"Codex", "/codex/device-auth", "/codex/device-auth", "cda-"},
		{"Antigravity", "/antigravity/auth/sso", "/antigravity/auth", "aga-"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			start := func() authAttempt {
				t.Helper()
				var a authAttempt
				request(t, c, http.MethodPost, provider.start, map[string]string{
					"manager_id": managerID,
					"scope":      "user",
				}, &a, http.StatusAccepted)
				if !strings.HasPrefix(a.ID, provider.idPrefix) || len(a.ID) != len(provider.idPrefix)+32 {
					t.Fatal("invalid attempt ID")
				}
				t.Logf("Created %s attempt %s", provider.name, a.ID)
				t.Cleanup(func() {
					ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
					defer stop()
					if err := c.Do(ctx, http.MethodDelete, provider.attempt+"/"+a.ID, nil, nil, http.StatusNoContent); err != nil {
						t.Errorf("cleanup of attempt %s: %v", a.ID, err)
					}
				})
				if !a.ExpiresAt.After(time.Now()) {
					t.Fatal("attempt deadline must be in the future")
				}
				return a
			}
			path := func(a authAttempt) string { return provider.attempt + "/" + a.ID }
			read := func(a authAttempt) authAttempt {
				t.Helper()
				var current authAttempt
				request(t, c, http.MethodGet, path(a), nil, &current, http.StatusOK)
				if current.ID != a.ID || !current.ExpiresAt.Equal(a.ExpiresAt) {
					t.Fatal("attempt identity or deadline changed")
				}
				return current
			}

			first := start()
			deadline := time.Now().Add(90 * time.Second)
			for {
				current := read(first)
				if current.Status == "waiting_for_user" && current.VerificationURI != "" {
					break
				}
				if current.Status != "starting" && current.Status != "waiting_for_user" {
					t.Fatalf("worker reached %s before presenting a challenge", current.Status)
				}
				if time.Now().After(deadline) {
					t.Fatal("worker did not present a challenge")
				}
				time.Sleep(time.Second)
			}
			request(t, c, http.MethodPost, provider.start, map[string]string{
				"manager_id": managerID, "scope": "user",
			}, nil, http.StatusConflict)
			request(t, c, http.MethodDelete, path(first), nil, nil, http.StatusNoContent)
			if got := read(first).Status; got != "cancelled" {
				t.Fatalf("cancelled attempt status = %s", got)
			}
			second := start()
			if first.ID == second.ID {
				t.Fatal("new attempt reused the cancelled attempt ID")
			}
			request(t, c, http.MethodDelete, path(first), nil, nil, http.StatusNoContent)
			if got := read(first).Status; got != "cancelled" {
				t.Fatalf("repeated cancel changed terminal state to %s", got)
			}
			if got := read(second).Status; got == "cancelled" || got == "authorized" {
				t.Fatalf("new attempt changed unexpectedly to %s", got)
			}
		})
	}
}
