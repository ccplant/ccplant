package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	cmd := core.Command{ManagerID: "session", SessionID: "session", RemoteSessionID: "runner", Deadline: time.Now().Add(time.Minute), Method: http.MethodPost, Path: sessionsettings.RuntimeLifecyclePath, Body: raw}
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
