package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/controlapi"
)

func TestRemoteScheduleWorkerCallsStartThenFinalizes(t *testing.T) {
	finalized := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/worker/schedules/claim-due":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []controlapi.ScheduleJob{{LeaseExpiresUnix: 123, ScheduleID: "schedule", ExecutionID: "execution", SessionID: "session", ExecutionToken: "signed"}}})
		case "/start":
			if r.Header.Get("Authorization") != "Bearer signed" || r.Header.Get("Idempotency-Key") != "execution" {
				t.Errorf("invalid start headers")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "session"})
		case "/internal/worker/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "session", "status": "active"}})
		case "/internal/worker/schedules/schedule/finalize":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			finalized <- body
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	w := &remoteScheduleWorker{client: controlapi.NewSessionManager(server.URL, "control"), sessionAPIURL: server.URL}
	w.process(context.Background())
	result := <-finalized
	if result["lease_expires_unix"] != float64(123) || result["status"] != "success" || result["session_id"] != "session" {
		t.Fatalf("finalize=%v", result)
	}
}

func TestRemoteScheduleWorkerRecordsRuntimeFailure(t *testing.T) {
	finalized := make(chan map[string]any, 1)
	lookups := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/worker/schedules/claim-due":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []controlapi.ScheduleJob{{LeaseExpiresUnix: 123, ScheduleID: "schedule", ExecutionID: "execution", SessionID: "session", ExecutionToken: "signed"}}})
		case "/start":
			_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "session"})
		case "/internal/worker/sessions":
			lookups++
			status := "creating"
			message := ""
			if lookups > 1 {
				status = "error"
				message = "agentapi not ready: dial unix /tmp/ccplant/agent.sock: no such file or directory"
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "session", "status": status, "status_message": message}})
		case "/internal/worker/schedules/schedule/finalize":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			finalized <- body
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	worker := &remoteScheduleWorker{
		client: controlapi.NewSessionManager(server.URL, "control"), sessionAPIURL: server.URL,
		runtimeTimeout: time.Second, runtimePoll: time.Millisecond,
	}
	worker.process(context.Background())
	result := <-finalized
	if result["status"] != "failed" || result["session_id"] != "session" {
		t.Fatalf("finalize=%v", result)
	}
	if message, _ := result["error"].(string); !strings.Contains(message, "agent.sock") {
		t.Fatalf("error=%q, want agent.sock readiness failure", message)
	}
	if lookups < 2 {
		t.Fatalf("lookups=%d, finalized before runtime left creating", lookups)
	}
}
