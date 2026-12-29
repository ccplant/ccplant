package provisioner

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestDirectRuntimeStatusErrorIncludesBoundedResponseDetail(t *testing.T) {
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"route status conflict"}`))
	}))
	defer parent.Close()
	worker := &directRuntimeWorker{
		cfg:    &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "session-a", Token: "secret", Generation: 1},
		client: parent.Client(),
	}
	_, err := worker.postStatus(context.Background(), directRuntimeStatus{Status: "running"})
	if err == nil || !strings.Contains(err.Error(), "route status conflict") {
		t.Fatalf("postStatus error = %v", err)
	}
}

func TestDirectRuntimeCompressesLargeFrameUpload(t *testing.T) {
	var contentEncoding string
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentEncoding = r.Header.Get("Content-Encoding")
		reader, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer func() { _ = reader.Close() }()
		var body struct {
			Frames []core.ResponseFrame `json:"frames"`
		}
		if err := json.NewDecoder(reader).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body.Frames) != 1 || len(body.Frames[0].Body) != 128*1024 {
			t.Errorf("unexpected frames: count=%d", len(body.Frames))
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer parent.Close()
	worker := &directRuntimeWorker{cfg: &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "session-a", Token: "secret", Generation: 1}, client: parent.Client()}
	err := worker.postFrames(context.Background(), []core.ResponseFrame{{ID: "frame-a", RequestID: "request-a", Body: make([]byte, 128*1024)}})
	if err != nil {
		t.Fatal(err)
	}
	if contentEncoding != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", contentEncoding)
	}
}

func TestDirectRuntimeLocalStatusPreservesProvisionError(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(StatusResponse{Status: StatusError, Message: "setup failed"})
	}))
	defer local.Close()

	worker := &directRuntimeWorker{client: local.Client(), provisionerURL: local.URL}
	if got := worker.localStatus(context.Background()); got != string(StatusError) {
		t.Fatalf("localStatus() = %q, want %q", got, StatusError)
	}
}

func TestProvisionerStatusExposesAllocatedAgentType(t *testing.T) {
	s := NewWithHost("127.0.0.1", 0, "")
	s.mu.Lock()
	s.status = StatusReady
	s.activeSettings = &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{AgentType: "codex-acp"}}
	s.mu.Unlock()
	rec := httptest.NewRecorder()
	s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var got StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AgentType != "codex-acp" {
		t.Fatalf("agent_type=%q", got.AgentType)
	}
	if got := s.currentAgentType(); got != "codex-acp" {
		t.Fatalf("currentAgentType()=%q", got)
	}
}

func TestDirectRuntimeLocalStatusUsesAgentStatusAfterProvisioning(t *testing.T) {
	provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(StatusResponse{Status: StatusReady})
	}))
	defer provisioner.Close()

	agentStatus := "running"
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"status": agentStatus})
	}))
	defer agent.Close()

	worker := &directRuntimeWorker{client: provisioner.Client(), provisionerURL: provisioner.URL, agentURL: agent.URL}
	if got := worker.localStatus(context.Background()); got != "running" {
		t.Fatalf("localStatus() = %q, want running", got)
	}
	agentStatus = "stable"
	if got := worker.localStatus(context.Background()); got != "stable" {
		t.Fatalf("localStatus() = %q, want stable", got)
	}
}

func TestDirectRuntimeLocalStatusMapsProvisionerStartupToPublicStarting(t *testing.T) {
	for _, status := range []Status{StatusPending, StatusProvisioning} {
		t.Run(string(status), func(t *testing.T) {
			provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(StatusResponse{Status: status})
			}))
			defer provisioner.Close()

			worker := &directRuntimeWorker{client: provisioner.Client(), provisionerURL: provisioner.URL}
			if got := worker.localStatus(context.Background()); got != "starting" {
				t.Fatalf("localStatus() = %q, want starting", got)
			}
		})
	}
}

func TestDirectRuntimeLocalStatusIncludesRunningHerdrTerminals(t *testing.T) {
	tests := []struct {
		name     string
		terminal string
		want     string
	}{
		{name: "working agent", terminal: `{"state":"live","status":{"state":"working"}}`, want: "running"},
		{name: "blocked agent", terminal: `{"state":"live","status":{"state":"blocked"}}`, want: "running"},
		{name: "plain program", terminal: `{"state":"live","status":null}`, want: "running"},
		{name: "notification bridge", terminal: `{"state":"live","labels":{"ccplant.system":"notification-bridge"},"status":{"state":"working"}}`, want: "stable"},
		{name: "notification bridge and user work", terminal: `{"state":"live","labels":{"ccplant.system":"notification-bridge"},"status":{"state":"working"}},{"state":"live","status":null}`, want: "running"},
		{name: "idle agent", terminal: `{"state":"live","status":{"state":"idle"}}`, want: "stable"},
		{name: "finished terminal", terminal: `{"state":"finished","status":null}`, want: "stable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/status":
					_ = json.NewEncoder(w).Encode(StatusResponse{Status: StatusReady})
				case "/herdr/rpc":
					_ = json.NewEncoder(w).Encode(json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"terminals":[` + tt.terminal + `]}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer provisioner.Close()
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"status": "stable"})
			}))
			defer agent.Close()

			worker := &directRuntimeWorker{client: provisioner.Client(), provisionerURL: provisioner.URL, agentURL: agent.URL}
			if got := worker.localStatus(context.Background()); got != tt.want {
				t.Fatalf("localStatus() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDirectRuntimeLocalStatusDoesNotDowngradeToReadyWhenAgentUnavailable(t *testing.T) {
	provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(StatusResponse{Status: StatusReady})
	}))
	defer provisioner.Close()

	worker := &directRuntimeWorker{client: provisioner.Client(), provisionerURL: provisioner.URL, agentURL: "http://127.0.0.1:1"}
	if got := worker.localStatus(context.Background()); got != "" {
		t.Fatalf("localStatus() = %q, want empty status", got)
	}
}

func TestDirectRuntimeInitialOutcomeRequiresHealthyAgent(t *testing.T) {
	for _, tt := range []struct {
		name string
		code int
		body string
		want string
	}{
		{"completed", 200, `{"status":"stable","completion_delivery":"v1","initial_outcome":"completed"}`, "completed"},
		{"failed", 200, `{"status":"error","completion_delivery":"v1","initial_outcome":"failed"}`, "failed"},
		{"cancelled", 200, `{"status":"stable","completion_delivery":"v1","initial_outcome":"cancelled"}`, "cancelled"},
		{"interrupted", 200, `{"status":"stable","completion_delivery":"v1","initial_outcome":"interrupted"}`, "interrupted"},
		{"pending", 200, `{"status":"running","completion_delivery":"v1","initial_outcome":"pending"}`, ""},
		{"no prompt", 200, `{"status":"stable","completion_delivery":"v1"}`, ""},
		{"unrecognized", 200, `{"status":"stable","completion_delivery":"v1","initial_outcome":"private text"}`, ""},
		{"old bridge", 200, `{"status":"stable"}`, "unsupported"},
		{"incomplete response", 200, `{}`, ""},
		{"invalid response", 200, `{"status":`, ""},
		{"unavailable", 503, `{"status":"stable"}`, ""},
		{"server error", 500, `{"status":"error"}`, ""},
		{"agent error without version", 200, `{"status":"error"}`, ""},
		{"not ready", 202, `{"status":"running"}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.code)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer agent.Close()
			worker := directRuntimeWorker{client: agent.Client()}
			if got := worker.readLocalStatus(t.Context(), agent.URL+"/status?completion=1", false); got.InitialOutcome != tt.want {
				t.Fatalf("initial outcome = %q, want %q", got.InitialOutcome, tt.want)
			}
			if got := worker.readLocalStatus(t.Context(), agent.URL+"/status", true); got.InitialOutcome != "" {
				t.Fatalf("provisioner supplied initial outcome %q", got.InitialOutcome)
			}
		})
	}
}

func TestDirectRuntimeReportsInitialOutcomeUntilAcknowledged(t *testing.T) {
	// Keep the session busy via hc for the whole test. There is no observable
	// status transition, including on a fast completion between two polls.
	var progress directRuntimeStatusProgress
	for _, step := range []struct {
		second       int64
		agentOutcome string
		response     int // zero means no status POST is expected
		ack          string
		wantOutcome  string
	}{
		{0, "pending", 204, "", ""},
		{1, "completed", 503, "completed", "completed"}, // non-2xx ACK is invalid
		{2, "", 400, "", "completed"},                   // unavailable agent, legacy parent requires status
		{3, "", 0, "", ""},
		{4, "pending", 204, "", "completed"}, // bridge restarted, parent lost its ACK
		{5, "pending", 0, "", ""},
		{9, "pending", 204, "failed", "completed"},
		{10, "completed", 0, "", ""},
		{14, "completed", 204, "completed", "completed"},
		{15, "completed", 0, "", ""},
		{19, "completed", 204, "", ""}, // ordinary refresh after ACK
		{24, "", 0, "", ""},            // no stale outcome or status
	} {
		var posts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.RequestURI() {
			case "/provisioner/status":
				_ = json.NewEncoder(w).Encode(StatusResponse{Status: StatusReady})
			case "/provisioner/herdr/rpc":
				_, _ = w.Write([]byte(`{"result":{"terminals":[{"state":"live"}]}}`))
			case "/agent/status?completion=1":
				if step.agentOutcome == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{
					"status": "stable", "initial_outcome": step.agentOutcome, "completion_delivery": "v1", "message": "private response",
				})
			case "/internal/session-runtime/session-a/status?generation=3":
				posts.Add(1)
				if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer runtime-token" {
					t.Errorf("unexpected method or credential at second %d", step.second)
				}
				want := map[string]string{}
				if step.agentOutcome != "" {
					want["status"] = "running"
				}
				if step.wantOutcome != "" {
					want["initial_outcome"] = step.wantOutcome
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want) {
					t.Errorf("second %d: posted %v, want %v, decode error %v", step.second, body, want, err)
				}
				if step.ack != "" {
					w.Header().Set("X-CCPlant-Completion-Ack", step.ack)
				}
				if step.response != 0 {
					w.WriteHeader(step.response)
				}
			default:
				t.Errorf("unexpected path %s", r.URL)
				http.NotFound(w, r)
			}
		}))
		worker := directRuntimeWorker{
			client: server.Client(), agentURL: server.URL + "/agent", provisionerURL: server.URL + "/provisioner",
			cfg: &sessionsettings.ParentRuntimeConfig{Endpoint: server.URL, SessionID: "session-a", Token: "runtime-token", Generation: 3},
		}
		err := worker.reportStatusOnce(t.Context(), &progress, time.Unix(step.second, 0))
		server.Close()
		if (err != nil) != (step.response >= 400) {
			t.Fatalf("second %d: unexpected status error %v", step.second, err)
		}
		if (posts.Load() == 1) != (step.response != 0) {
			t.Fatalf("second %d: got %d posts, expected response %d", step.second, posts.Load(), step.response)
		}
	}
}

func TestDirectRuntimeWorkerFallsBackToProvisionerPort(t *testing.T) {
	t.Setenv("PROVISIONER_LOCAL_SOCKET", "")
	worker := newDirectRuntimeWorker(nil, &sessionsettings.ParentRuntimeConfig{}, "runner-a", 19001)
	if got, want := worker.agentURL, "http://agent.local"; got != want {
		t.Fatalf("agentURL = %q, want %q", got, want)
	}
	if got, want := worker.provisionerURL, "http://127.0.0.1:19001"; got != want {
		t.Fatalf("provisionerURL = %q, want %q", got, want)
	}
}

func TestDirectRuntimeWorkerConnectsToProvisionerUnixSocket(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "provisioner.sock")
	t.Setenv("PROVISIONER_LOCAL_SOCKET", socketPath)
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(StatusResponse{Status: StatusReady})
	})}
	defer func() { _ = server.Close() }()
	go func() { _ = server.Serve(listener) }()

	worker := newDirectRuntimeWorker(nil, &sessionsettings.ParentRuntimeConfig{}, "runner-a", 19001)
	if got, want := worker.provisionerURL, "http://provisioner.local"; got != want {
		t.Fatalf("provisionerURL = %q, want %q", got, want)
	}
	if got := worker.readLocalStatus(context.Background(), worker.provisionerURL+"/status", true).Status; got != string(StatusReady) {
		t.Fatalf("status = %q, want %q", got, StatusReady)
	}
}

func TestDirectRuntimeWorkerConnectsToAgentUnixSocket(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "agent.sock")
	t.Setenv("AGENTAPI_LOCAL_SOCKET", socketPath)
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "stable"})
	})}
	defer server.Close()
	go func() { _ = server.Serve(listener) }()

	worker := newDirectRuntimeWorker(nil, &sessionsettings.ParentRuntimeConfig{}, "runner-a", 19001)
	if got := worker.readLocalStatus(context.Background(), worker.agentURL+"/status", false).Status; got != "stable" {
		t.Fatalf("status = %q, want stable", got)
	}
}

func TestDirectRuntimeLocalStatusRejectsUnstructuredServerError(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(StatusResponse{Status: StatusProvisioning})
	}))
	defer local.Close()

	worker := &directRuntimeWorker{client: local.Client(), provisionerURL: local.URL}
	if got := worker.localStatus(context.Background()); got != "" {
		t.Fatalf("localStatus() = %q, want empty status", got)
	}
}

func TestDirectRuntimePollAndExecute(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/message" || r.URL.Query().Get("mode") != "fast" {
			t.Errorf("local request URI=%s", r.URL.RequestURI())
		}
		if got := r.Header.Get("Traceparent"); len(got) < 35 || got[3:35] != traceID {
			t.Errorf("local traceparent = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer local.Close()

	framesCh := make(chan []core.ResponseFrame, 4)
	var frameUploads atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer runtime-secret" || r.URL.Query().Get("generation") != "4" {
			t.Errorf("missing runtime authentication: %s %s", r.Header.Get("Authorization"), r.URL.RawQuery)
		}
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /internal/session-runtime/public-session/requests":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"requests": []core.Command{{ID: "request-1", StreamID: "1-0", Method: http.MethodPost, Path: "/message", RawQuery: "mode=fast", Body: []byte(`{"content":"hello"}`), Headers: map[string][]string{
					"Traceparent": {"00-" + traceID + "-00f067aa0ba902b7-01"},
				}, Deadline: time.Now().Add(time.Minute)}},
				"next_cursor": "1-0",
			})
		case http.MethodPost + " /internal/session-runtime/public-session/frames":
			if got := r.Header.Get("Traceparent"); len(got) < 35 || got[3:35] != traceID {
				t.Errorf("frame traceparent = %q", got)
			}
			frameUploads.Add(1)
			var body struct {
				Frames []core.ResponseFrame `json:"frames"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			framesCh <- body.Frames
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer parent.Close()

	worker := &directRuntimeWorker{
		cfg:    &sessionsettings.ParentRuntimeConfig{Enabled: true, Endpoint: parent.URL, SessionID: "public-session", Token: "runtime-secret", Generation: 4},
		client: parent.Client(), agentURL: local.URL, instanceID: "pod-a",
	}
	requests, next, err := worker.poll(context.Background(), "0-0")
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || next != "1-0" {
		t.Fatalf("requests=%#v next=%q", requests, next)
	}
	worker.execute(context.Background(), requests[0])

	var all []core.ResponseFrame
	for len(all) < 3 {
		select {
		case frames := <-framesCh:
			all = append(all, frames...)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for frames: %#v", all)
		}
	}
	if all[0].Status != http.StatusCreated || string(all[1].Body) != `{"ok":true}` || !all[2].Done || all[2].CommandStreamID != "1-0" {
		t.Fatalf("unexpected frames: %#v", all)
	}
	if got := frameUploads.Load(); got != 1 {
		t.Fatalf("frame uploads = %d, want 1", got)
	}
}

func TestDirectRuntimeSessionPromptUsesACPProtocol(t *testing.T) {
	var rpcBody map[string]interface{}
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /status":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
		case http.MethodGet + " /session":
			_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": "acp-session"})
		case http.MethodPost + " /rpc":
			if err := json.NewDecoder(r.Body).Decode(&rpcBody); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer local.Close()

	var frames []core.ResponseFrame
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Frames []core.ResponseFrame `json:"frames"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		frames = append(frames, body.Frames...)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer parent.Close()

	worker := &directRuntimeWorker{
		cfg:    &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "public", Token: "secret", Generation: 1},
		client: parent.Client(), agentURL: local.URL, provisionerURL: local.URL,
	}
	worker.executeRequest(context.Background(), core.Command{
		ID: "prompt-1", StreamID: "1-0", Method: http.MethodPost, Path: "/internal/session-prompt", Body: []byte(`{"content":"continue this thread"}`),
	})

	if rpcBody["method"] != "session/prompt" {
		t.Fatalf("rpc body = %#v", rpcBody)
	}
	params, _ := rpcBody["params"].(map[string]interface{})
	if params["sessionId"] != "acp-session" {
		t.Fatalf("rpc params = %#v", params)
	}
	if len(frames) != 1 || frames[0].Status != http.StatusNoContent || !frames[0].Done || frames[0].CommandStreamID != "1-0" {
		t.Fatalf("frames = %#v", frames)
	}
}

func TestDirectRuntimeRoutesHerdrRPCToProvisioner(t *testing.T) {
	var provisionerCalls, agentCalls int
	provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provisionerCalls++
		if r.URL.Path != "/herdr/rpc" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"terminals":[]}}`))
	}))
	defer provisioner.Close()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentCalls++
		http.NotFound(w, r)
	}))
	defer agent.Close()
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer parent.Close()

	worker := &directRuntimeWorker{
		cfg:    &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "public", Token: "secret", Generation: 1},
		client: parent.Client(), agentURL: agent.URL, provisionerURL: provisioner.URL,
	}
	worker.executeRequest(context.Background(), core.Command{
		ID: "herdr-1", StreamID: "1-0", Method: http.MethodPost, Path: "/herdr/rpc",
		Body: []byte(`{"jsonrpc":"2.0","id":1,"method":"terminal.list","params":{"all":false}}`),
	})

	if provisionerCalls != 1 || agentCalls != 0 {
		t.Fatalf("provisioner calls=%d agent calls=%d", provisionerCalls, agentCalls)
	}
}

func TestDirectRuntimeRoutesHerdrEventsToProvisionerAsStream(t *testing.T) {
	var provisionerCalls, agentCalls int
	provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provisionerCalls++
		if r.URL.Path != "/herdr/events" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"seq\":1,\"terminals\":[]}\n\n"))
	}))
	defer provisioner.Close()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentCalls++
		http.NotFound(w, r)
	}))
	defer agent.Close()
	var frames []core.ResponseFrame
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Frames []core.ResponseFrame `json:"frames"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		frames = append(frames, body.Frames...)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer parent.Close()

	worker := &directRuntimeWorker{
		cfg:    &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "public", Token: "secret", Generation: 1},
		client: parent.Client(), agentURL: agent.URL, provisionerURL: provisioner.URL,
	}
	worker.executeRequest(context.Background(), core.Command{
		ID: "herdr-events-1", StreamID: "1-0", Method: http.MethodGet, Path: "/herdr/events",
		Headers: map[string][]string{"Accept": {"text/event-stream"}},
	})

	if provisionerCalls != 1 || agentCalls != 0 {
		t.Fatalf("provisioner calls=%d agent calls=%d", provisionerCalls, agentCalls)
	}
	if len(frames) < 3 || frames[0].Status != http.StatusOK || string(frames[1].Body) != "data: {\"seq\":1,\"terminals\":[]}\n\n" || !frames[len(frames)-1].Done {
		t.Fatalf("frames = %#v", frames)
	}
}

func TestDirectRuntimeInterruptPromptCancelsBeforePrompt(t *testing.T) {
	var methods []string
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /status":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
		case http.MethodGet + " /session":
			_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": "acp-session"})
		case http.MethodPost + " /rpc":
			var body map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			methods = append(methods, body["method"].(string))
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer local.Close()

	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer parent.Close()

	worker := &directRuntimeWorker{
		cfg:    &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "public", Token: "secret", Generation: 1},
		client: parent.Client(), agentURL: local.URL, provisionerURL: local.URL,
	}
	worker.executeRequest(context.Background(), core.Command{
		ID: "prompt-1", StreamID: "1-0", Method: http.MethodPost, Path: "/internal/session-interrupt-prompt", Body: []byte(`{"content":"replace current task"}`),
	})

	if !reflect.DeepEqual(methods, []string{"session/cancel", "session/prompt"}) {
		t.Fatalf("RPC methods = %#v", methods)
	}
}

func TestDirectRuntimeRetriesTemporaryUnauthorizedResponse(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var polls atomic.Int32
	ready := make(chan struct{})
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/session-runtime/public-session/requests" {
			http.NotFound(w, r)
			return
		}
		if polls.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		select {
		case <-ready:
		default:
			close(ready)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer parent.Close()

	worker := &directRuntimeWorker{
		cfg: &sessionsettings.ParentRuntimeConfig{
			Enabled: true, Endpoint: parent.URL, SessionID: "public-session",
			Token: "runtime-secret", Generation: 4,
		},
		client: parent.Client(), instanceID: "pod-a",
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		worker.run(ctx)
		close(done)
	}()

	select {
	case <-ready:
		cancel()
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("runtime worker did not reconnect after temporary unauthorized response")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runtime worker did not stop after cancellation")
	}
	if polls.Load() < 2 {
		t.Fatalf("polls = %d, want at least 2", polls.Load())
	}
}

func TestConfirmRuntimeStartRejectsFencedGeneration(t *testing.T) {
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("generation") != "2" || r.Header.Get("Authorization") != "Bearer token" {
			t.Error("missing generation or runtime token")
		}
		w.WriteHeader(http.StatusConflict)
	}))
	defer parent.Close()
	err := confirmRuntimeStart(context.Background(), &sessionsettings.ParentRuntimeConfig{Enabled: true, Endpoint: parent.URL, SessionID: "session", Token: "token", Generation: 2})
	if err == nil {
		t.Fatal("fenced runtime was allowed to provision")
	}
}

type promptHoldFixture struct {
	worker     *directRuntimeWorker
	status     atomic.Value
	statusCode atomic.Int32
	rpcCalls   atomic.Int32
	getCalls   atomic.Int32
	frames     chan core.ResponseFrame
}

func newPromptHoldFixture(t *testing.T, status string, statusCode int) *promptHoldFixture {
	t.Helper()
	previous := directRuntimeReadyPollInterval
	directRuntimeReadyPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { directRuntimeReadyPollInterval = previous })

	fixture := &promptHoldFixture{frames: make(chan core.ResponseFrame, 16)}
	fixture.status.Store(status)
	fixture.statusCode.Store(int32(statusCode))
	provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(int(fixture.statusCode.Load()))
		_ = json.NewEncoder(w).Encode(map[string]string{"status": fixture.status.Load().(string)})
	}))
	t.Cleanup(provisioner.Close)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /status":
			_ = json.NewEncoder(w).Encode(map[string]string{"agent_type": "claude-acp", "status": "stable"})
		case http.MethodGet + " /session":
			_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": "acp-session"})
		case http.MethodPost + " /rpc":
			fixture.rpcCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet + " /messages":
			fixture.getCalls.Add(1)
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(agent.Close)
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Frames []core.ResponseFrame `json:"frames"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		for _, frame := range body.Frames {
			fixture.frames <- frame
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(parent.Close)
	fixture.worker = &directRuntimeWorker{
		cfg:    &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "public", Token: "secret", Generation: 1},
		client: parent.Client(), agentURL: agent.URL, provisionerURL: provisioner.URL,
	}
	return fixture
}

func promptCommand(deadline time.Time) core.Command {
	return core.Command{
		ID: "prompt-1", StreamID: "1-0", Method: http.MethodPost, Path: "/internal/session-prompt",
		Body: []byte(`{"content":"run after resume"}`), Deadline: deadline,
	}
}

func TestDirectRuntimeHoldsPromptUntilAgentIsReady(t *testing.T) {
	fixture := newPromptHoldFixture(t, "provisioning", http.StatusOK)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fixture.worker.execute(context.Background(), promptCommand(time.Now().Add(time.Minute)))
	}()

	time.Sleep(100 * time.Millisecond)
	if got := fixture.rpcCalls.Load(); got != 0 {
		t.Fatalf("prompt reached the agent before ready: rpc calls = %d", got)
	}
	select {
	case frame := <-fixture.frames:
		t.Fatalf("frame was uploaded before ready: %#v", frame)
	default:
	}

	fixture.status.Store("ready")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("prompt was not delivered after the agent became ready")
	}
	if got := fixture.rpcCalls.Load(); got != 1 {
		t.Fatalf("rpc calls = %d, want 1", got)
	}
	select {
	case frame := <-fixture.frames:
		if frame.Status != http.StatusNoContent || !frame.Done || frame.CommandStreamID != "1-0" {
			t.Fatalf("frame = %#v", frame)
		}
	default:
		t.Fatal("completion frame was not uploaded")
	}
}

func TestDirectRuntimeLeavesExpiredPromptUnacknowledged(t *testing.T) {
	fixture := newPromptHoldFixture(t, "provisioning", http.StatusOK)
	fixture.worker.execute(context.Background(), promptCommand(time.Now().Add(150*time.Millisecond)))

	if got := fixture.rpcCalls.Load(); got != 0 {
		t.Fatalf("rpc calls = %d, want 0", got)
	}
	select {
	case frame := <-fixture.frames:
		t.Fatalf("expired prompt was acknowledged: %#v", frame)
	default:
	}
}

func TestDirectRuntimeLeavesPromptUnacknowledgedWhileProvisionFailed(t *testing.T) {
	fixture := newPromptHoldFixture(t, "error", http.StatusInternalServerError)
	fixture.worker.execute(context.Background(), promptCommand(time.Now().Add(150*time.Millisecond)))

	if got := fixture.rpcCalls.Load(); got != 0 {
		t.Fatalf("rpc calls = %d, want 0", got)
	}
	select {
	case frame := <-fixture.frames:
		t.Fatalf("prompt was acknowledged while provisioning failed: %#v", frame)
	default:
	}
}

func TestDirectRuntimeDoesNotHoldOrdinaryRequests(t *testing.T) {
	fixture := newPromptHoldFixture(t, "provisioning", http.StatusOK)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fixture.worker.execute(context.Background(), core.Command{
			ID: "request-1", StreamID: "2-0", Method: http.MethodGet, Path: "/messages", Deadline: time.Now().Add(time.Minute),
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ordinary request was held while provisioning")
	}
	if got := fixture.getCalls.Load(); got != 1 {
		t.Fatalf("forwarded requests = %d, want 1", got)
	}
}

func TestDirectRuntimeStatusPushErrorIncludesParentMessage(t *testing.T) {
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"save session route secret: conflict"}`))
	}))
	defer parent.Close()
	worker := &directRuntimeWorker{cfg: &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "session-a", Token: "secret", Generation: 1}, client: parent.Client()}

	_, err := worker.postStatus(context.Background(), directRuntimeStatus{Status: "starting"})

	want := `status push returned HTTP 503: "save session route secret: conflict"`
	if err == nil || err.Error() != want {
		t.Fatalf("postStatus() error = %v, want %s", err, want)
	}
}

func TestDirectRuntimeStatusPushErrorWithoutBody(t *testing.T) {
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer parent.Close()
	worker := &directRuntimeWorker{cfg: &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "session-a", Token: "secret", Generation: 1}, client: parent.Client()}

	_, err := worker.postStatus(context.Background(), directRuntimeStatus{Status: "starting"})

	if err == nil || err.Error() != "status push returned HTTP 503" {
		t.Fatalf("postStatus() error = %v", err)
	}
}

func TestDirectRuntimeSandboxDomainRead(t *testing.T) {
	t.Setenv("PROVISIONER_TOKEN", "local-fixture")
	var calls atomic.Int32
	provisioner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.RequestURI() != "/sandbox-domains" || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer local-fixture" || r.Header.Get("X-Forwarded-User") != "" {
			t.Error("wrong local request")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer provisioner.Close()
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer local-fixture" {
			t.Error("local credential sent upstream")
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer parent.Close()
	worker := &directRuntimeWorker{cfg: &sessionsettings.ParentRuntimeConfig{Endpoint: parent.URL, SessionID: "public", Token: "fixture", Generation: 2}, client: parent.Client(), provisionerURL: provisioner.URL}
	cmd := core.Command{ID: "domains", StreamID: "1-0", ManagerID: "public", SessionID: "public", RemoteSessionID: "runner", Method: http.MethodGet, Path: core.SandboxDomainsPath, Headers: map[string][]string{"X-Forwarded-User": {"alice"}}}
	for _, gen := range []int64{0, 1, 2} {
		cmd.SandboxGeneration = gen
		worker.executeRequest(context.Background(), cmd)
	}
	if calls.Load() != 1 {
		t.Fatal("expected only current authorized read")
	}
}

func TestDirectRuntimeReportsFailureToSubmitInitialPrompt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"status":"stable"}`))
		case "/messages":
			_, _ = w.Write([]byte(`{"messages":[]}`))
		case "/internal/session-runtime/source/status":
			var report directRuntimeStatus
			if err := json.NewDecoder(req.Body).Decode(&report); err != nil || report.InitialOutcome != "failed" || report.Status != "" {
				t.Errorf("unexpected status: %+v, error %v", report, err)
			}
			w.Header().Set("X-CCPlant-Completion-Ack", "failed")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()
	if sendInitialMessage(t.Context(), srv.URL, "task", "codex-acp", 0, false, "") {
		t.Fatal("missing /session must fail the initial request")
	}
	worker := directRuntimeWorker{
		server: &Server{failedInitialSession: "source"}, client: srv.Client(), provisionerURL: srv.URL + "/unavailable",
		cfg: &sessionsettings.ParentRuntimeConfig{Endpoint: srv.URL, SessionID: "source", Generation: 3},
	}
	var progress directRuntimeStatusProgress
	if err := worker.reportStatusOnce(t.Context(), &progress, time.Now()); err != nil || !progress.acknowledged {
		t.Fatalf("failure not acknowledged: %v", err)
	}
}
