package sessionmanager

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type orphanDeleteRecorder struct {
	deleted []string
	fail    string
}

type directCreateRecorder struct{ createdID string }

func (r *directCreateRecorder) CreateSession(context.Context, string, *entities.RunServerRequest, []byte) (entities.Session, error) {
	return nil, errors.New("unexpected CreateSession call")
}
func (r *directCreateRecorder) CreateSessionDirect(_ context.Context, id string, _ *entities.RunServerRequest, _ []byte) (entities.Session, error) {
	r.createdID = id
	return runnerWorkerSession{id: id, status: "running"}, nil
}
func (r *directCreateRecorder) GetSession(string) entities.Session                     { return nil }
func (r *directCreateRecorder) ListSessions(entities.SessionFilter) []entities.Session { return nil }
func (r *directCreateRecorder) DeleteSession(string) error                             { return nil }
func (r *directCreateRecorder) SendMessage(context.Context, string, string) error      { return nil }
func (r *directCreateRecorder) StopAgent(context.Context, string) error                { return nil }
func (r *directCreateRecorder) GetMessages(context.Context, string) ([]portrepos.Message, error) {
	return nil, nil
}
func (r *directCreateRecorder) Shutdown(time.Duration) error { return nil }

func TestRunnerWorkerCreatesWorkloadWithAllocatedRunnerID(t *testing.T) {
	var registeredRunnerID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/internal/session-runners/register":
			var body map[string]string
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			registeredRunnerID = body["runner_id"]
			_ = json.NewEncoder(w).Encode(map[string]string{"runner_token": "token"})
		case req.Method == http.MethodGet && req.URL.Path == "/internal/session-runners/allocations/next":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"allocation": map[string]any{"session_id": "public-session", "manager_id": "manager", "generation": 1},
				"lease_id":   "lease", "runtime_token": "runtime-token", "settings": &sessionsettings.SessionSettings{},
			})
		case req.Method == http.MethodPost && req.URL.Path == "/internal/session-runners/allocations/public-session/ack":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
	}))
	defer server.Close()

	manager := &directCreateRecorder{}
	NewRunnerWorker(manager, server.URL, "manager", "manager-token").runSlotOnce(context.Background(), "native")
	require.NotEmpty(t, registeredRunnerID)
	require.Equal(t, registeredRunnerID, manager.createdID)
	require.NotEqual(t, "public-session", manager.createdID)
}

func (r *orphanDeleteRecorder) DeleteSession(id string) error {
	if id == r.fail {
		return errors.New("cleanup failed")
	}
	r.deleted = append(r.deleted, id)
	return nil
}

func TestCleanupOrphanedSessionsContinuesAfterFailure(t *testing.T) {
	recorder := &orphanDeleteRecorder{fail: "broken"}
	cleanupOrphanedSessions(recorder, []string{"first", "", "broken", "last"})
	require.Equal(t, []string{"first", "last"}, recorder.deleted)
}

type runnerWorkerSession struct{ id, status string }

func (s runnerWorkerSession) ID() string                    { return s.id }
func (s runnerWorkerSession) Addr() string                  { return "" }
func (s runnerWorkerSession) UserID() string                { return "" }
func (s runnerWorkerSession) Scope() entities.ResourceScope { return "" }
func (s runnerWorkerSession) TeamID() string                { return "" }
func (s runnerWorkerSession) Tags() map[string]string       { return nil }
func (s runnerWorkerSession) Status() string                { return s.status }
func (s runnerWorkerSession) StartedAt() time.Time          { return time.Time{} }
func (s runnerWorkerSession) UpdatedAt() time.Time          { return time.Time{} }
func (s runnerWorkerSession) LastMessageAt() time.Time      { return time.Time{} }
func (s runnerWorkerSession) Description() string           { return "" }
func (s runnerWorkerSession) Cancel()                       {}

func TestActiveSessionCountExcludesTerminalSessions(t *testing.T) {
	sessions := []entities.Session{
		runnerWorkerSession{id: "running", status: "running"},
		runnerWorkerSession{id: "creating", status: "creating"},
		runnerWorkerSession{id: "error", status: "error"},
		runnerWorkerSession{id: "stopped", status: "stopped"},
	}
	require.Equal(t, 2, activeSessionCount(sessions))
}

type isolatedRecorder struct{ directCreateRecorder }

func (*isolatedRecorder) NativeIsolationEnabled() bool { return true }

func TestNativeRunnerAdmission(t *testing.T) {
	c := &nativeClaim{LeaseID: "lease"}
	a := &c.Allocation
	a.Generation = 1
	a.RunnerID = "runner"
	a.ManagerID = "manager"
	a.AllocationID = "allocation"
	trusted := NewRunnerWorker(&directCreateRecorder{}, "", "manager", "")
	legacy := NewRunnerWorker(&isolatedRecorder{}, "", "manager", "")
	isolated := NewIsolatedRunnerWorker(&isolatedRecorder{}, "", "manager", "", runtime.GOOS+"-v1")
	require.True(t, trusted.admitNativeClaim(c, "runner"))
	for _, v := range []string{"", "unknown", "linux-v1", "darwin-v1"} {
		a.Requirements = map[string]string{"native_isolation": v}
		require.False(t, trusted.admitNativeClaim(c, "runner"))
		for _, goos := range []string{"linux", "darwin", "freebsd"} {
			worker := NewIsolatedRunnerWorker(&isolatedRecorder{}, "", "manager", "", goos+"-v1")
			require.False(t, legacy.admitNativeClaimForOS(c, "runner", goos))
			require.Equal(t, v == goos+"-v1", worker.admitNativeClaimForOS(c, "runner", goos))
		}
		require.Equal(t, v == runtime.GOOS+"-v1", isolated.admitNativeClaim(c, "runner"))
	}
	a.Requirements["native_isolation"] = runtime.GOOS + "-v1"
	require.False(t, isolated.admitNativeClaim(c, "other"))
	a.ManagerID = "other"
	require.False(t, isolated.admitNativeClaim(c, "runner"))
	a.ManagerID = "manager"
	a.Generation = 0
	require.False(t, isolated.admitNativeClaim(c, "runner"))
}

func TestRunnerWorkerReplacesRevokedRegistration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var ids, polls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/session-runners/register":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			id := body["runner_id"]
			ids = append(ids, id)
			_ = json.NewEncoder(w).Encode(map[string]string{"runner_token": "token-" + id})
		case "/internal/session-runners/allocations/next":
			id := r.Header.Get("X-Session-Runner-ID")
			if r.Header.Get("Authorization") != "Bearer token-"+id {
				t.Error("wrong runner credential")
			}
			polls = append(polls, id)
			if len(polls) == 1 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	worker := NewRunnerWorker(&directCreateRecorder{}, server.URL, "manager", "manager-token")
	for range 2 {
		worker.idle["native"]++
		worker.runSlotOnce(ctx, "native")
		require.Zero(t, worker.idle["native"])
	}
	server.Close()
	require.NoError(t, ctx.Err())
	require.Len(t, ids, 2)
	require.NotEqual(t, ids[0], ids[1])
	require.Equal(t, []string{ids[0], ids[0], ids[1]}, polls)
}

type heartbeatManager struct{ directCreateRecorder }

func (*heartbeatManager) ListSessions(entities.SessionFilter) []entities.Session {
	return []entities.Session{
		runnerWorkerSession{id: "busy", status: "running"},
		runnerWorkerSession{id: "idle", status: "active"},
		runnerWorkerSession{id: "failed", status: "error"},
	}
}

func TestRunnerWorkerHeartbeatReportsInventoryWithoutTurnState(t *testing.T) {
	received := make(chan map[string]string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Statuses map[string]string `json:"session_statuses"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		received <- body.Statuses
		_ = json.NewEncoder(w).Encode(struct{}{})
	}))
	defer server.Close()
	NewRunnerWorker(&heartbeatManager{}, server.URL, "manager", "token").reconcile(context.Background())
	select {
	case statuses := <-received:
		require.Equal(t, map[string]string{"busy": "", "idle": "", "failed": "error"}, statuses)
	default:
		t.Fatal("missing manager heartbeat")
	}
}

func TestRunnerWorkerRestart(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		name := "allocated"
		if revoked {
			name = "revoked"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			registrations := make(chan string, 3)
			polls := make(chan [2]string, 3)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/internal/session-runners/register":
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					registrations <- body["runner_id"]
					_, _ = w.Write([]byte(`{"runner_token":"runner-secret"}`))
				case "/internal/session-runners/allocations/next":
					polls <- [2]string{r.Header.Get("X-Session-Runner-ID"), r.Header.Get("Authorization")}
					if revoked {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = w.Write([]byte(`{"allocation":{"session_id":"public"},"runtime_token":"runtime","settings":{}}`))
				case "/internal/session-runners/allocations/public/ack":
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer server.Close()
			manager := &directCreateRecorder{}
			restart := func(token string) *RunnerWorker {
				worker := NewRunnerWorker(manager, server.URL, "manager", token)
				require.NoError(t, worker.RestoreIdleRunners(dir, false))
				return worker
			}
			first := restart("credential")
			runner, err := first.acquireRunner(t.Context(), "native")
			require.NoError(t, err)
			require.Equal(t, runner.ID, <-registrations)
			path := filepath.Join(first.runnerDir, runner.ID+".json")
			info, err := os.Stat(path)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0600), info.Mode().Perm())
			require.Empty(t, restart("different").saved)
			require.NoError(t, os.WriteFile(filepath.Join(first.runnerDir, "broken.json"), []byte("{"), 0600))
			second := restart("credential")
			require.Len(t, second.saved["native"], 1)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			second.runSlotOnce(ctx, "native")
			require.Empty(t, registrations)
			require.Len(t, polls, 1)
			require.Equal(t, [2]string{runner.ID, "Bearer runner-secret"}, <-polls)
			if revoked {
				require.Empty(t, manager.createdID)
			} else {
				require.Equal(t, runner.ID, manager.createdID)
			}
			require.NoFileExists(t, path)
			third := restart("credential")
			replacement, err := third.acquireRunner(t.Context(), "native")
			require.NoError(t, err)
			require.NotEqual(t, runner.ID, replacement.ID)
		})
	}
}

func TestRunnerWorkerHeartbeatPausesAfterUnauthorized(t *testing.T) {
	var requests atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer parent.Close()
	worker := NewRunnerWorker(&heartbeatManager{}, parent.URL, "manager", "token")
	worker.reconcile(t.Context())
	worker.reconcile(t.Context())
	require.EqualValues(t, 1, requests.Load())
}
