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

type scheduleExecution struct {
	ExecutionID string `json:"execution_id"`
	SessionID   string `json:"session_id"`
	Status      string `json:"status"`
}

type scheduleState struct {
	ID             string              `json:"id"`
	Status         string              `json:"status"`
	ExecutionCount int                 `json:"execution_count"`
	History        []scheduleExecution `json:"execution_history"`
}

// TestScheduledSessionAdmission is the XSM-05 live boundary: a persisted,
// already-due one-shot is fenced while paused, admitted exactly once by the
// cron worker after resume, reaches a real SM-04 runtime, and remains terminal
// under later manual and edit attempts.
func TestScheduledSessionAdmission(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow the scheduled session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated session pool")
	}
	c := client(t)
	name := apitest.UniqueName()
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var schedulePath, sessionID string

	t.Cleanup(func() {
		if schedulePath != "" {
			cleanupLiveResources(t, c, "", schedulePath)
			request(t, c, http.MethodGet, schedulePath, nil, nil, http.StatusNotFound)
		}
		deadline := time.Now().Add(90 * time.Second)
		for {
			sessions := scheduleSessions(t, c, searchPath)
			for _, session := range sessions {
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(session.SessionID), nil, nil, 200, 202, 404)
				cancel()
				if err != nil {
					t.Errorf("delete schedule-owned session %s: %v", session.SessionID, err)
				}
			}
			if len(sessions) == 0 {
				if sessionID != "" {
					request(t, c, http.MethodGet, "/"+url.PathEscape(sessionID)+"/status", nil, nil, http.StatusNotFound)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("schedule-owned sessions remain: %+v", sessions)
				return
			}
			time.Sleep(2 * time.Second)
		}
	})

	var created scheduleState
	request(t, c, http.MethodPost, "/schedules", map[string]any{
		"name": name, "scope": "user", "status": "paused",
		"scheduled_at": time.Now().UTC().Add(5 * time.Second),
		"session_config": map[string]any{
			"tags":   map[string]string{"e2e_run": name},
			"params": map[string]string{"pool": pool, "agent_type": "pi"},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("schedule creation returned no ID")
	}
	schedulePath = "/schedules/" + url.PathEscape(created.ID)

	request(t, c, http.MethodPost, schedulePath+"/trigger", nil, nil, http.StatusConflict)
	// The default worker ticks every 30 seconds. Keep the schedule due but
	// paused through at least two ticks before enabling it.
	for deadline := time.Now().Add(70 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
		var state scheduleState
		request(t, c, http.MethodGet, schedulePath, nil, &state, http.StatusOK)
		if state.Status != "paused" || state.ExecutionCount != 0 || len(state.History) != 0 || len(scheduleSessions(t, c, searchPath)) != 0 {
			t.Fatalf("paused schedule ran: %+v", state)
		}
	}
	t.Log("paused trigger rejected and worker left due schedule idle")

	request(t, c, http.MethodPut, schedulePath, map[string]string{"status": "active"}, nil, http.StatusOK)
	var completed scheduleState
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(3 * time.Second) {
		request(t, c, http.MethodGet, schedulePath, nil, &completed, http.StatusOK)
		if completed.Status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker did not complete one-shot: %+v", completed)
		}
	}
	if completed.ExecutionCount != 1 || len(completed.History) != 1 {
		t.Fatalf("expected exactly one execution: %+v", completed)
	}
	first := completed.History[0]
	if first.ExecutionID == "" || first.SessionID == "" || first.Status != "success" {
		t.Fatalf("expected one successful execution with stable IDs: %+v", first)
	}
	sessionID = first.SessionID
	waitForSessionStatus(t, c, name, sessionID, 3*time.Minute, "active", "running", "stable")

	request(t, c, http.MethodPost, schedulePath+"/trigger", nil, nil, http.StatusConflict)
	request(t, c, http.MethodPut, schedulePath, map[string]string{"status": "active"}, nil, http.StatusConflict)
	var final scheduleState
	request(t, c, http.MethodGet, schedulePath, nil, &final, http.StatusOK)
	if final.Status != "completed" || final.ExecutionCount != 1 || len(final.History) != 1 || final.History[0] != first {
		t.Fatalf("completed schedule changed: %+v", final)
	}
	if sessions := scheduleSessions(t, c, searchPath); len(sessions) != 1 || sessions[0].SessionID != sessionID {
		t.Fatalf("one-shot session set changed: %+v", sessions)
	}
	t.Logf("one-shot completed once and rejected subsequent runs, execution=%s session=%s", first.ExecutionID, sessionID)
}

func scheduleSessions(t *testing.T, c *apitest.Client, path string) []searchSession {
	t.Helper()
	var response struct {
		Sessions []searchSession `json:"sessions"`
	}
	request(t, c, http.MethodGet, path, nil, &response, http.StatusOK)
	return response.Sessions
}
