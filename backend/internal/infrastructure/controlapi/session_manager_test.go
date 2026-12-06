package controlapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
)

func TestSlackSessionCommandsUseRestrictedEndpointsAndBindMessages(t *testing.T) {
	requests := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.RequestURI()
		switch r.URL.Path {
		case "/internal/slack-worker/attachable-sessions":
			_ = json.NewEncoder(w).Encode([]sessionInfo{{ID: "session-1", Status: "active", Description: "調査"}})
		case "/internal/slack-worker/sessions/session-1/attach":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["channel"] != "C1" || body["thread_ts"] != "100.1" || body["member_id"] != "U1" {
				t.Fatalf("attach body = %#v", body)
			}
			_ = json.NewEncoder(w).Encode(sessionInfo{ID: "session-1", Status: "active"})
		case "/internal/slack-worker/sessions/session-1/messages":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["message"] != "続き" || body["slackbot_id"] != "bot-1" || body["channel"] != "C1" || body["thread_ts"] != "100.1" || body["workspace_id"] != "T1" || body["member_id"] != "U1" {
				t.Fatalf("message body = %#v", body)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	manager := NewSessionManager(server.URL, "token").WithControlPath("/internal/slack-worker")
	assignment := slackbot.SlackSessionAssignment{BotID: "bot-1", Channel: "C1", ThreadTS: "100.1", WorkspaceID: "T1", MemberID: "U1"}
	sessions, err := manager.ListAttachableSlackSessions(context.Background(), assignment)
	if err != nil || len(sessions) != 1 || sessions[0].Description != "調査" {
		t.Fatalf("sessions=%#v err=%v", sessions, err)
	}
	if _, err := manager.AttachSlackSession(context.Background(), "session-1", assignment); err != nil {
		t.Fatal(err)
	}
	if err := manager.SendMessage(context.Background(), "session-1", "続き"); err != nil {
		t.Fatal(err)
	}
	if got := <-requests; got != "GET /internal/slack-worker/attachable-sessions?member_id=U1&slackbot_id=bot-1&workspace_id=T1" {
		t.Fatalf("list request = %q", got)
	}
	if got := <-requests; got != "POST /internal/slack-worker/sessions/session-1/attach" {
		t.Fatalf("attach request = %q", got)
	}
	if got := <-requests; got != "POST /internal/slack-worker/sessions/session-1/messages" {
		t.Fatalf("message request = %q", got)
	}
}

func TestSessionManagerForwardsListFilterToControlAPI(t *testing.T) {
	var requestURI string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestURI = r.URL.RequestURI()
		_ = json.NewEncoder(w).Encode([]sessionInfo{{
			ID: "matching", UserID: "owner", Scope: entities.ScopeUser,
			Tags: map[string]string{"slack_channel": "C1", "slack_thread_ts": "1.2"}, Status: "running",
		}})
	}))
	defer server.Close()

	filter := entities.SessionFilter{UserID: "owner", Scope: entities.ScopeUser, Tags: map[string]string{
		"slack_thread_ts": "1.2", "slack_channel": "C1",
	}}
	sessions, err := NewSessionManager(server.URL, "token").ListSessionsContext(context.Background(), filter)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions=%v err=%v", sessions, err)
	}
	want := "/internal/worker/sessions?scope=user&tag.slack_channel=C1&tag.slack_thread_ts=1.2&user_id=owner"
	if requestURI != want {
		t.Fatalf("request URI = %q, want %q", requestURI, want)
	}
}

func TestSlackSessionManagerDiscoversStoredBotForAttachedThread(t *testing.T) {
	var messageBody map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/slack-worker/sessions":
			if got := r.URL.Query().Get("tag.slackbot_id"); got != "" {
				t.Fatalf("unexpected slackbot_id before attachment discovery: %q", got)
			}
			_ = json.NewEncoder(w).Encode([]sessionInfo{{
				ID: "session-1", UserID: "owner", Scope: entities.ScopeUser, Status: "active",
				Tags: map[string]string{
					"slackbot_id": "slack-home:owner", "slack_channel": "C1", "slack_thread_ts": "1.2",
					"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
				},
			}})
		case "/internal/slack-worker/sessions/session-1/messages":
			if err := json.NewDecoder(r.Body).Decode(&messageBody); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	manager := NewSessionManager(server.URL, "token").WithControlPath("/internal/slack-worker")
	filter := entities.SessionFilter{Tags: map[string]string{
		"slack_channel": "C1", "slack_thread_ts": "1.2", "slack_workspace_id": "T1", "slack_member_id": "U1",
		"slack_delivery_transport": "worker-rpc-v1",
	}}
	sessions, err := manager.ListSessionsContext(context.Background(), filter)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions=%v err=%v", sessions, err)
	}
	if err := manager.SendMessage(context.Background(), "session-1", "follow-up"); err != nil {
		t.Fatal(err)
	}
	if messageBody["slackbot_id"] != "slack-home:owner" || messageBody["channel"] != "C1" || messageBody["thread_ts"] != "1.2" {
		t.Fatalf("message assignment = %#v", messageBody)
	}
}

func TestSessionManagerDelegatesCreateAndStockToControlAPI(t *testing.T) {
	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		requests <- r.Method + " " + r.URL.RequestURI()
		switch r.URL.Path {
		case "/internal/worker/sessions/session-1":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(sessionInfo{ID: "session-1", UserID: "user", Scope: entities.ScopeUser, Status: "running"})
		case "/internal/worker/stock":
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := NewSessionManager(server.URL, "token")
	if _, err := client.CreateSession(context.Background(), "session-1", &entities.RunServerRequest{UserID: "user"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.CreateStockSession(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if got := <-requests; got != "POST /internal/worker/sessions/session-1" {
		t.Fatalf("request = %q", got)
	}
	if got := <-requests; got != "POST /internal/worker/stock?dind=true" {
		t.Fatalf("request = %q", got)
	}
}

func TestSessionManagerDelegatesLeaseToControlAPI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/worker/leases/agentapi:leader:test:worker" {
			http.NotFound(w, r)
			return
		}
		var request leaseRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.Action != "acquire" || request.Identity != "worker-1" || request.DurationMS != 15000 {
			t.Fatalf("request = %#v", request)
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"acquired": true})
	}))
	defer server.Close()

	acquired, err := NewSessionManager(server.URL, "token").Acquire(context.Background(), "agentapi:leader:test:worker", "worker-1", 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !acquired {
		t.Fatal("lease was not acquired")
	}
}

func TestScheduleClientClaimsStartsAndFinalizes(t *testing.T) {
	var finalized bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/worker/schedules/claim-due":
			if r.Header.Get("Authorization") != "Bearer control" {
				t.Fatal("missing control token")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []ScheduleJob{{ScheduleID: "s", ExecutionID: "e", SessionID: "session", ExecutionToken: "execution", StartRequest: entities.StartRequest{}}}})
		case "/start":
			if r.Header.Get("Authorization") != "Bearer execution" || r.Header.Get("Idempotency-Key") != "e" {
				t.Fatal("missing execution authentication")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "session", "session_reused": true})
		case "/internal/worker/schedules/s/finalize":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["session_reused"] != true {
				t.Fatalf("session_reused = %#v, want true", body["session_reused"])
			}
			finalized = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := NewSessionManager(server.URL, "control")
	jobs, err := client.ClaimDueSchedules(context.Background())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs=%v err=%v", jobs, err)
	}
	id, reused, err := client.StartScheduledSession(context.Background(), server.URL, jobs[0])
	if err != nil || id != "session" || !reused {
		t.Fatalf("id=%q reused=%t err=%v", id, reused, err)
	}
	if err := client.FinalizeSchedule(context.Background(), jobs[0], "success", id, "", reused, false); err != nil {
		t.Fatal(err)
	}
	if !finalized {
		t.Fatal("execution was not finalized")
	}
}

func TestSlackStartFailureDoesNotFallBackToControlAPI(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/start" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	_, err := NewSessionManager(server.URL, "control-secret").WithExecutionTokenSigningKey("secret").CreateSession(context.Background(), "session", &entities.RunServerRequest{UserID: "owner", Tags: map[string]string{"slackbot_id": "bot"}}, nil)
	if err == nil {
		t.Fatal("start failure ignored")
	}
	if calls != 1 {
		t.Fatalf("requests=%d want 1", calls)
	}
}

func TestSlackStartPreservesSessionReused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/start" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "existing", "session_reused": true})
	}))
	defer server.Close()

	session, err := NewSessionManager(server.URL, "control-secret").WithExecutionTokenSigningKey("secret").CreateSession(context.Background(), "attempt", &entities.RunServerRequest{
		UserID: "owner", Tags: map[string]string{"slackbot_id": "bot"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reused, ok := session.(interface{ SessionReused() bool })
	if !ok || !reused.SessionReused() || session.ID() != "existing" {
		t.Fatalf("session=%#v reused=%t", session, ok && reused.SessionReused())
	}
}
