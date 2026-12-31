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
	Error       string `json:"error"`
	Retryable   bool   `json:"retryable"`
}

type scheduleState struct {
	ID             string              `json:"id"`
	Status         string              `json:"status"`
	ExecutionCount int                 `json:"execution_count"`
	History        []scheduleExecution `json:"execution_history"`
}

// TestScheduledSessionRuntimeFailure verifies that schedule success follows
// runtime readiness rather than /start admission. The first profile exits
// before agent.sock can be created; after correcting the profile, an explicit
// retry is admitted as a new execution and reaches a usable runtime.
func TestScheduledSessionRuntimeFailure(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow scheduled sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated session pool")
	}
	c := client(t)
	name := apitest.UniqueName()
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "scope": "user", "is_default": false,
		"config": scheduledRuntimeProfile(pool, "exit 42; {{ .Command }}"),
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("profile creation returned no ID")
	}

	var created scheduleState
	request(t, c, http.MethodPost, "/schedules", map[string]any{
		"name": name, "scope": "user", "status": "active",
		"scheduled_at": time.Now().UTC().Add(5 * time.Second),
		"session_config": map[string]any{
			"session_profile_id": profile.ID,
			"tags":               map[string]string{"e2e_run": name},
			"params":             map[string]string{"pool": pool, "agent_type": "pi"},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("schedule creation returned no ID")
	}
	schedulePath := "/schedules/" + url.PathEscape(created.ID)
	t.Cleanup(func() {
		cleanupScheduledRuntimeFailure(t, c, searchPath, schedulePath, profile.ID)
	})

	failed := waitForCompletedSchedule(t, c, schedulePath, 5*time.Minute)
	if failed.ExecutionCount != 1 || len(failed.History) != 1 {
		t.Fatalf("expected one failed execution: %+v", failed)
	}
	first := failed.History[0]
	if first.Status != "failed" || !first.Retryable || first.SessionID == "" || first.Error == "" {
		t.Fatalf("runtime failure was not preserved as retryable: %+v", first)
	}
	waitForSessionStatus(t, c, name, first.SessionID, 2*time.Minute, "error", "timeout")

	request(t, c, http.MethodPut, "/session-profiles/"+url.PathEscape(profile.ID), map[string]any{
		"config": scheduledRuntimeProfile(pool, "exec {{ .Command }}"),
	}, nil, http.StatusOK)
	var retried triggerResult
	requestScheduledTrigger(t, c, schedulePath+"/trigger", &retried)
	if retried.SessionID == "" || retried.SessionID == first.SessionID {
		t.Fatalf("retry did not create a new session: first=%s retry=%s", first.SessionID, retried.SessionID)
	}
	waitForSessionStatus(t, c, name, retried.SessionID, 3*time.Minute, "active", "running", "stable")

	var final scheduleState
	request(t, c, http.MethodGet, schedulePath, nil, &final, http.StatusOK)
	if final.Status != "completed" || final.ExecutionCount != 2 || len(final.History) != 2 || final.History[1].Status != "success" {
		t.Fatalf("retry did not finalize successfully: %+v", final)
	}
	request(t, c, http.MethodPost, schedulePath+"/trigger", nil, nil, http.StatusConflict)
}

func requestScheduledTrigger(t *testing.T, c *apitest.Client, path string, out any) {
	t.Helper()
	// Manual schedule execution does not report success until the runtime is
	// ready. Match the client bound to the server's four-minute readiness bound.
	bounded := *c
	httpClient := *c.HTTP
	httpClient.Timeout = 5 * time.Minute
	bounded.HTTP = &httpClient
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := bounded.Do(ctx, http.MethodPost, path, nil, out, http.StatusOK); err != nil {
		t.Fatal(err)
	}
}

func scheduledRuntimeProfile(pool, wrapper string) map[string]any {
	return map[string]any{
		"pool": pool, "command_wrapper_template": wrapper,
		"params": map[string]any{"agent_type": "pi", "session_ttl": "10m"},
	}
}

func waitForCompletedSchedule(t *testing.T, c *apitest.Client, schedulePath string, timeout time.Duration) scheduleState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var state scheduleState
		request(t, c, http.MethodGet, schedulePath, nil, &state, http.StatusOK)
		if state.Status == "completed" {
			return state
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("schedule did not complete: %+v", state)
		}
		time.Sleep(2 * time.Second)
	}
}

func cleanupScheduledRuntimeFailure(t *testing.T, c *apitest.Client, searchPath, schedulePath, profileID string) {
	t.Helper()
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(2 * time.Second) {
		sessions := scheduleSessions(t, c, searchPath)
		for _, session := range sessions {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(session.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete schedule-owned session %s: %v", session.SessionID, err)
			}
		}
		if len(sessions) == 0 || time.Now().After(deadline) {
			if len(sessions) != 0 {
				t.Errorf("schedule-owned sessions remain: %+v", sessions)
			}
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if schedulePath != "" {
		if err := c.Do(ctx, http.MethodDelete, schedulePath, nil, nil, http.StatusOK, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete schedule: %v", err)
		}
	}
	if err := c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profileID), nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
		t.Errorf("delete profile: %v", err)
	}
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

func TestConcurrentScheduledTriggers(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow scheduled sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated session pool")
	}

	c := client(t)
	name := apitest.UniqueName()
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "scope": "user", "is_default": false,
		"config": scheduledRuntimeProfile(pool, "sleep 10; exec {{ .Command }}"),
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("profile creation returned no ID")
	}
	var path string
	t.Cleanup(func() {
		cleanupScheduledRuntimeFailure(t, c, searchPath, path, profile.ID)
	})
	var created scheduleState
	request(t, c, http.MethodPost, "/schedules", map[string]any{
		"name": name, "scope": "user", "status": "active",
		"cron_expr": "0 0 * * *", "scheduled_at": time.Now().UTC().Add(48 * time.Hour),
		"session_config": map[string]any{
			"session_profile_id": profile.ID,
			"tags":               map[string]string{"e2e_run": name},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("schedule creation returned no ID")
	}
	path = "/schedules/" + url.PathEscape(created.ID)

	bounded := *c
	httpClient := *c.HTTP
	httpClient.Timeout = 5 * time.Minute
	bounded.HTTP = &httpClient
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	type outcome struct {
		triggerResult
		err error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			var result outcome
			result.err = bounded.Do(ctx, http.MethodPost, path+"/trigger", nil, &result.triggerResult, http.StatusOK)
			results <- result
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("both concurrent triggers must succeed: %v, %v", first.err, second.err)
	}
	if first.SessionID == "" || second.SessionID == "" || first.SessionID == second.SessionID {
		t.Fatalf("expected two distinct sessions: %q, %q", first.SessionID, second.SessionID)
	}

	var state scheduleState
	request(t, c, http.MethodGet, path, nil, &state, http.StatusOK)
	if state.Status != "active" || state.ExecutionCount != 2 || len(state.History) != 2 {
		t.Fatalf("expected two executions and active schedule: %+v", state)
	}
	bySession := map[string]string{}
	for _, record := range state.History {
		bySession[record.SessionID] = record.Status
	}
	if bySession[first.SessionID] != "success" || bySession[second.SessionID] != "success" {
		t.Fatalf("both sessions must be recorded as successful: %+v", state.History)
	}
}

func TestCanceledScheduleTriggerFinalizes(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow a scheduled session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated session pool")
	}
	c := client(t)
	name := apitest.UniqueName()
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "scope": "user", "is_default": false,
		"config": scheduledRuntimeProfile(pool, "sleep 180; exec {{ .Command }}"),
	}, &profile, http.StatusCreated)
	schedulePath := ""
	t.Cleanup(func() {
		cleanupScheduledRuntimeFailure(t, c, searchPath, schedulePath, profile.ID)
	})

	var created scheduleState
	request(t, c, http.MethodPost, "/schedules", map[string]any{
		"name": name, "scope": "user", "status": "active",
		"scheduled_at": time.Now().UTC().Add(time.Hour),
		"session_config": map[string]any{
			"session_profile_id": profile.ID,
			"tags":               map[string]string{"e2e_run": name},
			"params":             map[string]string{"pool": pool, "agent_type": "pi"},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("schedule creation returned no ID")
	}
	schedulePath = "/schedules/" + url.PathEscape(created.ID)

	trigger := *c
	httpClient := *c.HTTP
	httpClient.Timeout = 3 * time.Minute
	trigger.HTTP = &httpClient
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- trigger.Do(ctx, http.MethodPost, schedulePath+"/trigger", nil, nil, http.StatusOK)
	}()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	var sessionID string
	for sessionID == "" {
		select {
		case err := <-done:
			t.Fatalf("trigger returned before cancellation: %v", err)
		case <-deadline.C:
			t.Fatal("session creation was not observed")
		case <-ticker.C:
			if sessions := scheduleSessions(t, c, searchPath); len(sessions) == 1 {
				sessionID = sessions[0].SessionID
			}
		}
	}
	request(t, c, http.MethodPut, schedulePath, map[string]any{
		"scheduled_at": time.Now().UTC().Add(2 * time.Hour),
	}, nil, http.StatusConflict)

	cancel()
	if err := <-done; err == nil {
		t.Fatal("trigger completed before the client canceled")
	}
	final := waitForCompletedSchedule(t, c, schedulePath, 30*time.Second)
	if final.ExecutionCount != 1 || len(final.History) != 1 {
		t.Fatalf("expected exactly one execution: %+v", final)
	}
	record := final.History[0]
	if record.Status != "failed" || record.Retryable || !strings.Contains(record.Error, "context canceled") ||
		(record.SessionID != "" && record.SessionID != sessionID) {
		t.Fatalf("expected cancellation in the execution history: %+v", record)
	}
}

func TestManualScheduleProfileRoles(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("enable live sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("dedicated pool required")
	}
	c := client(t)
	name := apitest.UniqueName()
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "user", "config": map[string]any{
			"pool": pool, "api_token_roles": []string{"session-viewer"},
			"params": map[string]string{"agent_type": "pi", "session_ttl": "10m"},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("missing profile ID")
	}
	search := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var path string
	t.Cleanup(func() { cleanupScheduledRuntimeFailure(t, c, search, path, profile.ID) })
	var created scheduleState
	request(t, c, http.MethodPost, "/schedules", map[string]any{
		"name": name, "scope": "user", "status": "active", "cron_expr": "0 0 * * *", "scheduled_at": time.Now().UTC().Add(48 * time.Hour),
		"session_config": map[string]any{"session_profile_id": profile.ID, "tags": map[string]string{"e2e_run": name}},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("missing schedule ID")
	}
	path = "/schedules/" + url.PathEscape(created.ID)
	restricted, _ := userFileToken(t, c, "", "schedule:trigger", "schedule:read", "session:start")
	var denied struct {
		Message string `json:"message"`
	}
	request(t, restricted, http.MethodPost, path+"/trigger", nil, &denied, http.StatusServiceUnavailable)
	if !strings.Contains(denied.Message, "authenticated parent launch") || len(scheduleSessions(t, c, search)) != 0 {
		t.Fatal("restricted launch did not fail at role delegation")
	}
	var launched triggerResult
	requestScheduledTrigger(t, c, path+"/trigger", &launched)
	var state scheduleState
	request(t, c, http.MethodGet, path, nil, &state, http.StatusOK)
	if launched.SessionID == "" || len(state.History) != 2 {
		t.Fatal("missing manual launch or history")
	}
	for _, record := range state.History {
		if record.SessionID == launched.SessionID && record.Status == "success" {
			return
		}
	}
	t.Fatal("no successful execution for the launched session")
}
