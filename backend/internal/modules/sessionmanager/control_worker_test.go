package sessionmanager

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
)

func TestControlWorkerExecutesCommandsConcurrently(t *testing.T) {
	var entered atomic.Int32
	bothEntered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if entered.Add(1) == 2 {
			once.Do(func() { close(bothEntered) })
		}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer local.Close()

	var served atomic.Bool
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/external-session-manager/control/commands":
			if served.Swap(true) {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			deadline := time.Now().Add(time.Minute)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"commands": []core.Command{
					{ID: "request-1", StreamID: "1-0", Method: http.MethodGet, Path: "/one", Deadline: deadline},
					{ID: "request-2", StreamID: "2-0", Method: http.MethodGet, Path: "/two", Deadline: deadline},
				},
				"next_cursor": "2-0",
			})
		case "/internal/external-session-manager/control/frames":
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer parent.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go NewControlWorker(parent.URL, "manager-token", "", local.URL, "instance-a", "local-secret").Start(ctx)
	select {
	case <-bothEntered:
		close(release)
	case <-time.After(2 * time.Second):
		close(release)
		cancel()
		t.Fatalf("commands were serialized; only %d entered", entered.Load())
	}
	cancel()
}

func TestControlWorkerPollsAndReturnsResponseFrames(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/remote/status" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"active"}`))
	}))
	defer local.Close()

	var mu sync.Mutex
	var received []core.ResponseFrame
	var firstUpload []core.ResponseFrame
	var frameUploads atomic.Int32
	done := make(chan struct{})
	var once sync.Once
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer manager-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/internal/external-session-manager/control/commands":
			if r.URL.Query().Get("after") != "0-0" {
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"commands": []core.Command{{ID: "request-1", StreamID: "1-0", ManagerID: "manager-a", SessionID: "public", RemoteSessionID: "remote", Method: http.MethodGet, Path: "/remote/status", Deadline: time.Now().Add(time.Minute)}}, "next_cursor": "1-0"})
		case "/internal/external-session-manager/control/frames":
			if r.Method != http.MethodPost || r.URL.Query().Get("instance_id") != "instance-a" {
				t.Errorf("unexpected frame upload: %s %s", r.Method, r.URL)
			}
			var body struct {
				Frames []core.ResponseFrame `json:"frames"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if frameUploads.Add(1) == 1 {
				firstUpload = body.Frames
				w.Header().Set("Connection", "close")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if !reflect.DeepEqual(firstUpload, body.Frames) {
				t.Error("frame batch changed on reconnect")
			}
			received = append(received, body.Frames...)
			for _, frame := range body.Frames {
				if frame.Done {
					once.Do(func() { close(done) })
				}
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer parent.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go NewControlWorker(parent.URL, "manager-token", "", local.URL, "instance-a", "local-secret").Start(ctx)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for frames")
	}
	cancel()
	if got := frameUploads.Load(); got != 2 {
		t.Fatalf("frame uploads = %d, want 2", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(received) < 3 || received[0].Status != http.StatusOK || string(received[1].Body) != `{"status":"active"}` || !received[len(received)-1].Done {
		t.Fatalf("unexpected frames: %#v", received)
	}
	if received[0].RequestID != "request-1" || received[len(received)-1].CommandStreamID != "1-0" {
		t.Fatal("response lost command identity")
	}
}

func TestControlUnauthorizedBackoff(t *testing.T) {
	var delay time.Duration
	for _, want := range []time.Duration{5, 10, 20, 40, 60, 60} {
		delay = controlRejectionDelay(delay, errControlUnauthorized)
		if delay != want*time.Second {
			t.Fatalf("delay %v, want %vs", delay, want)
		}
	}
	if controlRejectionDelay(delay, context.DeadlineExceeded) != 0 {
		t.Fatal("transport failure inherited auth delay")
	}
}
