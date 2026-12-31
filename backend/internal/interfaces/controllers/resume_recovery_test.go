package controllers

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	repo "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type resumeFixture struct {
	core.Store
	repo.SessionRouteRepository
	assignment *core.Allocation
	runner     *core.Runner
	live       bool
}

func (f *resumeFixture) GetAllocation(context.Context, string) (*core.Allocation, error) {
	return f.assignment, nil
}
func (f *resumeFixture) GetManager(context.Context, string) (*core.Manager, error) {
	return &core.Manager{ID: "manager", Enabled: true}, nil
}
func (f *resumeFixture) GetRunner(context.Context, string) (*core.Runner, error) {
	return f.runner, nil
}
func (f *resumeFixture) Save(context.Context, *repo.SessionRoute) error { return nil }
func (f *resumeFixture) IsConnected(context.Context, string) bool       { return f.live }
func (f *resumeFixture) Do(context.Context, string, string, string, *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"stable"}`))}, nil
}

type resumeCheckpoint string

func (s resumeCheckpoint) Load(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(string(s))), nil
}
func (s resumeCheckpoint) Save(context.Context, string, io.Reader) error { panic("unexpected write") }

func TestResumeRecoveryHeartbeat(t *testing.T) {
	now := time.Unix(10000, 0)
	for _, kind := range []string{"missing", "evicted", "stale generation", "changed assignment", "slow", "connected", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			f := &resumeFixture{runner: &core.Runner{ID: "runner", Pool: "pool", ManagerID: "manager", Status: core.RunnerRunning}, live: kind == "connected"}
			r := &repo.SessionRoute{SessionID: "public", AllocationID: "assignment", Pool: "pool", ManagerID: "manager", RemoteSessionID: "runner", Generation: 3, RuntimeTokenHash: "hash", Transport: repo.SessionRouteTransportDirectRuntime, Status: "resuming", StatusUpdatedAt: now.Add(-3 * time.Minute)}
			a := &core.Allocation{SessionID: r.SessionID, AllocationID: r.AllocationID, Pool: r.Pool, ManagerID: r.ManagerID, RunnerID: r.RemoteSessionID, Generation: r.Generation, RuntimeTokenHash: r.RuntimeTokenHash, RunnerRegistration: core.RegistrationDigest(f.runner), Status: core.AllocationRunning}
			f.assignment = a
			sc := NewSessionController(nil, nil, WithSessionRunnerStore(f), WithSessionRouteRepository(f), WithESMControlTunnel(f))
			c := SessionPoolController{store: f, routes: f, managerTunnel: f, now: func() time.Time { return now }}
			reconcile := func(p core.ResumeProbe) core.ResumeProbe {
				return c.reconcileResumes(context.Background(), "manager", []*repo.SessionRoute{r}, []*core.Allocation{a}, map[string]bool{"runner": true}, map[string]core.ResumeProbe{"runner": p})["runner"]
			}
			p := reconcile(core.ResumeProbe{})
			require.Equal(t, a.Generation, p.Generation)
			p.Missing = true
			switch kind {
			case "evicted":
				p.Missing = false
				p.UID = "uid"
				p.Reason = "Evicted"
			case "changed assignment":
				changed := *a
				changed.Generation++
				f.assignment = &changed
			case "stale generation":
				p.Generation--
			case "slow", "unknown":
				p.Missing = false
			}
			reconcile(p)
			switch kind {
			case "missing", "evicted":
				require.Equal(t, core.AllocationRunning, a.Status)
				require.Equal(t, "error", r.Status)
				require.NotEmpty(t, r.ResumeFailure)
				require.False(t, sc.canRetryResume(context.Background(), r))
				f.live = true
				require.False(t, sc.canRetryResume(context.Background(), r))
				sc.sessionStateStore = resumeCheckpoint("saved")
				require.True(t, sc.canRetryResume(context.Background(), r))
				r.ResumeRetried = true
				require.False(t, sc.canRetryResume(context.Background(), r))
				require.NoError(t, sc.RecordRemoteSessionStatus(context.Background(), r, "stable"))
				require.Equal(t, "active", r.Status)
				require.Empty(t, r.ResumeFailure)
			default:
				require.Equal(t, "resuming", r.Status)
				sc.reconcileByLiveStatus(context.Background(), r, now.Add(4*time.Minute), SessionRouteReconcileOptions{}, map[string]bool{}, &SessionRouteReconcileResult{})
				if kind == "changed assignment" {
					require.Equal(t, "resuming", r.Status)
				} else if f.live {
					require.Equal(t, "active", r.Status)
				} else {
					require.Equal(t, "error", r.Status)
				}
			}
		})
	}
}

func TestResumeRecoverySuppressesInitialInput(t *testing.T) {
	s := sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ID: "public"}, InitialMessage: "first", WebhookPayload: "event"}
	s.Startup.PreScript = "first"
	s.RequireCheckpoint()
	require.True(t, s.Restart)
	require.Equal(t, "public", s.Session.ResumeFrom)
	require.Empty(t, s.InitialMessage)
	require.Empty(t, s.WebhookPayload)
	require.Empty(t, s.Startup.PreScript)
}
