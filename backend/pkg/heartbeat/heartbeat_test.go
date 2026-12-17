package heartbeat

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestObserverReportsFailureAndRecovery(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	var observer Observer
	var previousID string
	steps := []struct {
		status int
		fields []string
	}{
		{http.StatusNoContent, []string{"heartbeat accepted", "previous_failures=0"}},
		{http.StatusServiceUnavailable, []string{"heartbeat send failed", "stage=http_response", "http_status=503", "consecutive_failures=1", "last_success_at="}},
		{http.StatusNoContent, []string{"heartbeat accepted", "previous_failures=1", "gap_ms="}},
		{http.StatusNoContent, nil},
	}
	for _, step := range steps {
		logs.Reset()
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(RequestIDHeader, RequestID(r))
			w.WriteHeader(step.status)
		}))
		ctx := context.Background()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, receiver.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer test-credential")
		status, err := observer.Send(ctx, receiver.Client(), req, nil, RunnerPoll, "runner-a", time.Now(), nil)
		receiver.Close()
		if status != step.status || (err != nil) != (status >= 400) {
			t.Fatalf("status=%d err=%v", status, err)
		}
		if len(step.fields) == 0 {
			if logs.Len() != 0 {
				t.Fatalf("steady-state poll produced a log: %s", &logs)
			}
			continue
		}
		for _, field := range append(step.fields, "target_id=runner-a", "receiver_acknowledged=true") {
			if !strings.Contains(logs.String(), field) {
				t.Fatalf("missing %q in %s", field, &logs)
			}
		}
		_, idField, found := strings.Cut(logs.String(), "heartbeat_id=")
		id, _, _ := strings.Cut(idField, " ")
		if !found || id == "" || id == previousID {
			t.Fatalf("invalid correlation ID in %s", &logs)
		}
		previousID = id
		if strings.Contains(logs.String(), "test-credential") {
			t.Fatal("credential was logged")
		}
	}
}
