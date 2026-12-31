package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestRuntimeLifecycleBoundToRunner(t *testing.T) {
	s := New(0, "")
	runtime := &sessionsettings.ParentRuntimeConfig{Enabled: true, SessionID: "session", Generation: 4}
	s.activeSettings = &sessionsettings.SessionSettings{ParentRuntime: runtime, Session: sessionsettings.SessionMeta{ID: "session", AgentType: "pi"}}
	s.status = StatusReady
	w := &directRuntimeWorker{server: s, cfg: runtime, instanceID: "runner"}
	ref := sessionsettings.RuntimeLifecycle{Operation: "pause", RequestID: "request", Generation: 4}
	raw, err := json.Marshal(ref)
	require.NoError(t, err)
	cmd := core.Command{ManagerID: "session", SessionID: "session", RemoteSessionID: "runner", Deadline: time.Now().Add(time.Minute), Method: http.MethodPost, Path: core.RuntimeLifecyclePath, Body: raw}
	for _, mutate := range []func(*core.Command){
		func(c *core.Command) { c.RemoteSessionID = "another" },
		func(c *core.Command) { c.ManagerID = "manager" },
		func(c *core.Command) { c.SessionID = "other" },
		func(c *core.Command) { c.Deadline = time.Now() },
		func(c *core.Command) { c.Body = []byte(`{"operation":"pause","generation":3,"request_id":"request"}`) },
	} {
		invalid := cmd
		mutate(&invalid)
		require.GreaterOrEqual(t, w.lifecycle(t.Context(), invalid), 400)
		require.Equal(t, StatusReady, s.GetStatus())
	}
	t.Setenv("PROVISIONER_TOKEN", "fixture")
	req := httptest.NewRequest("POST", "/pause", nil)
	req.Header.Set("Authorization", "Bearer fixture")
	rec := httptest.NewRecorder()
	s.handlePauseAgent(rec, req)
	require.Equal(t, 403, rec.Code)
	child, cancel := context.WithCancel(t.Context())
	s.agentCancel = cancel
	require.Equal(t, 204, w.lifecycle(t.Context(), cmd))
	require.ErrorIs(t, child.Err(), context.Canceled)
	require.Equal(t, Status("paused"), s.GetStatus())
}

func TestRuntimeSuspendCheckpointFailureKeepsAgentReady(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CCPLANT_BINARY_PATH", "/bin/false")
	s := New(0, "")
	cfg := &sessionsettings.ParentRuntimeConfig{Enabled: true, SessionID: "session", Generation: 4}
	s.activeSettings = &sessionsettings.SessionSettings{ParentRuntime: cfg, Session: sessionsettings.SessionMeta{ID: "session", AgentType: "codex-acp"}}
	s.status = StatusReady
	child, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.agentCancel = cancel
	var busyAfterFirstCheck atomic.Bool
	var checks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/provisioner/herdr/rpc" {
			if busyAfterFirstCheck.Load() && checks.Add(1) > 1 {
				_, _ = w.Write([]byte(`{"result":{"terminals":[{"state":"live"}]}}`))
			} else {
				_, _ = w.Write([]byte(`{"result":{"terminals":[]}}`))
			}
			return
		}
		if r.URL.Path == "/provisioner/status" {
			_, _ = w.Write([]byte(`{"status":"ready"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"stable"}`))
	}))
	defer server.Close()
	worker := &directRuntimeWorker{server: s, cfg: cfg, instanceID: "runner", client: server.Client(), agentURL: server.URL, provisionerURL: server.URL + "/provisioner"}
	cmd := core.Command{ManagerID: "session", SessionID: "session", RemoteSessionID: "runner", Deadline: time.Now().Add(time.Minute), Method: http.MethodPost, Path: core.RuntimeLifecyclePath, Body: []byte(`{"operation":"suspend","generation":4,"request_id":"request"}`)}
	t.Setenv("AGENTAPI_SESSION_ID", "session")
	require.Equal(t, http.StatusTooEarly, worker.lifecycle(t.Context(), cmd))
	t.Setenv("AGENTAPI_SESSION_ID", "")
	require.Equal(t, http.StatusBadGateway, worker.lifecycle(t.Context(), cmd))
	require.NoError(t, child.Err())
	require.Equal(t, StatusReady, s.GetStatus())

	t.Setenv("CCPLANT_BINARY_PATH", "/bin/true")
	busyAfterFirstCheck.Store(true)
	require.Equal(t, http.StatusServiceUnavailable, worker.lifecycle(t.Context(), cmd))
	require.NoError(t, child.Err())
	require.Equal(t, StatusReady, s.GetStatus())
	busyAfterFirstCheck.Store(false)

	// Both the successful checkpoint and a concurrent duplicate must yield
	// the same internal acknowledgement consumed by runnerLifecycle.
	require.Equal(t, http.StatusNoContent, worker.lifecycle(t.Context(), cmd))
	require.ErrorIs(t, child.Err(), context.Canceled)
	require.Equal(t, Status("paused"), s.GetStatus())
	require.Equal(t, http.StatusNoContent, worker.lifecycle(t.Context(), cmd))
}

func TestUnpromptedSuspendRequiresPositiveEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history")
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"status":"stable","conversation":"unprompted"}`, true},
		{`{"status":"running","conversation":"unprompted"}`, false},
		{`{"status":"stable"}`, false},
		{"", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
		worker := &directRuntimeWorker{agentURL: srv.URL, client: srv.Client()}
		before, ok := worker.unpromptedConversation(t.Context(), path)
		srv.Close()
		require.Equal(t, tc.want, ok)
		require.True(t, unchangedHistory(path, before))
	}
	require.NoError(t, os.WriteFile(path, []byte("turn"), 0600))
	require.False(t, unchangedHistory(path, nil))
	before, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, unchangedHistory(path, before))
	require.NoError(t, os.WriteFile(path, []byte("late prompt"), 0600))
	require.False(t, unchangedHistory(path, before))
}
