package controllers_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/sessionttl"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type cleanupTTLRepository struct {
	due         []sessionttl.Deletion
	deleted     []string
	rescheduled []sessionttl.Deletion
}

func (r *cleanupTTLRepository) Schedule(context.Context, string, time.Time, time.Duration) error {
	return nil
}
func (r *cleanupTTLRepository) Reschedule(_ context.Context, deletion sessionttl.Deletion, deleteAt time.Time, phase string) error {
	deletion.DeleteAt, deletion.Phase = deleteAt, phase
	r.rescheduled = append(r.rescheduled, deletion)
	r.due = []sessionttl.Deletion{deletion}
	return nil
}
func (r *cleanupTTLRepository) ListDue(context.Context, time.Time) ([]sessionttl.Deletion, error) {
	return append([]sessionttl.Deletion(nil), r.due...), nil
}
func (r *cleanupTTLRepository) Delete(_ context.Context, deletion sessionttl.Deletion) error {
	r.deleted = append(r.deleted, deletion.SessionID)
	return nil
}

type cleanupRouteRepository struct {
	route      *portrepos.SessionRoute
	deletedIDs []string
}

func (r *cleanupRouteRepository) Save(context.Context, *portrepos.SessionRoute) error { return nil }
func (r *cleanupRouteRepository) Get(_ context.Context, id string) (*portrepos.SessionRoute, error) {
	if r.route != nil && r.route.SessionID == id {
		return r.route, nil
	}
	return nil, nil
}
func (r *cleanupRouteRepository) List(context.Context, string) ([]*portrepos.SessionRoute, error) {
	if r.route == nil {
		return nil, nil
	}
	return []*portrepos.SessionRoute{r.route}, nil
}
func (r *cleanupRouteRepository) Delete(_ context.Context, id string) error {
	r.deletedIDs = append(r.deletedIDs, id)
	return nil
}

func TestWorkerSessionListCopiesRequestTTLForCleanup(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"oneshot": {
			id:            "oneshot",
			userID:        "alice",
			scope:         entities.ScopeUser,
			tags:          map[string]string{"schedule_id": "schedule-1"},
			status:        "active",
			statusMessage: "agent socket not found: agent.sock",
			startedAt:     time.Now(),
			updatedAt:     time.Now(),
			request:       &entities.RunServerRequest{SessionTTL: "1m"},
		},
	}}
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/internal/worker/sessions", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()

	require.NoError(t, controller.Authenticate(controller.ListSessions)(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
	var sessions []struct {
		Tags          map[string]string `json:"tags"`
		StatusMessage string            `json:"status_message"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "1m", sessions[0].Tags["session_ttl"])
	require.Equal(t, "agent socket not found: agent.sock", sessions[0].StatusMessage)
}

func TestWorkerDeleteSessionRemovesPoolRouteAfterRuntime(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{"runtime-session": {id: "runtime-session", userID: "owner", scope: "user", status: "active"}}}
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		UserID: "owner", Scope: "user", Status: "active", SessionID: "public-session",
		RemoteSessionID: "runtime-session",
	}}
	var cleanedAllocations []string
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, routes).
		WithSessionTTLDeletionRepository(duePublicSession()).WithSessionPoolAllocationCleaner(func(_ context.Context, sessionID string, _ *portrepos.SessionRoute) error {
		cleanedAllocations = append(cleanedAllocations, sessionID)
		return nil
	})
	req := httptest.NewRequest(http.MethodDelete, "/internal/worker/sessions/public-session", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("public-session")

	require.NoError(t, controller.Authenticate(controller.DeleteSession)(ctx))
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Equal(t, []string{"runtime-session"}, manager.deletedIDs)
	require.Equal(t, []string{"public-session"}, cleanedAllocations)
	require.Equal(t, []string{"public-session"}, routes.deletedIDs)
}

func TestExecuteSessionTTLDeletionsAcknowledgesSuccessfulDeletion(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{}}
	repo := &cleanupTTLRepository{due: []sessionttl.Deletion{{SessionID: "expired", DeleteAt: time.Now().Add(-time.Minute), Version: 1}}}
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, nil).
		WithSessionTTLDeletionRepository(repo)
	req := httptest.NewRequest(http.MethodPost, "/internal/worker/session-ttl-deletions/execute", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()

	require.NoError(t, controller.Authenticate(controller.ExecuteSessionTTLDeletions)(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, manager.deletedIDs, "missing target is already gone")
	require.Equal(t, []string{"expired"}, repo.deleted)
}

func TestExecuteSessionTTLDeletionsStartsTTLAfterActiveAndRestartsItAfterRunning(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"expired": {id: "expired", userID: "owner", scope: "user", status: "running"},
	}}
	repo := &cleanupTTLRepository{due: []sessionttl.Deletion{{SessionID: "expired", DeleteAt: time.Now().Add(-time.Minute), TTL: time.Minute, Version: 1}}}
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, nil).
		WithSessionTTLDeletionRepository(repo)
	execute := func() map[string]int {
		req := httptest.NewRequest(http.MethodPost, "/internal/worker/session-ttl-deletions/execute", nil)
		req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
		rec := httptest.NewRecorder()
		require.NoError(t, controller.Authenticate(controller.ExecuteSessionTTLDeletions)(echo.New().NewContext(req, rec)))
		require.Equal(t, http.StatusOK, rec.Code)
		var result map[string]int
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
		return result
	}

	require.Equal(t, 1, execute()["deferred"])
	require.Empty(t, manager.deletedIDs)
	require.Empty(t, repo.deleted, "deferred reservation must remain queued")
	require.Empty(t, repo.rescheduled, "an active deadline must not start while running")

	manager.sessions["expired"].status = "active"
	result := execute()
	require.Equal(t, 1, result["deferred"])
	require.Len(t, repo.rescheduled, 1)
	require.Equal(t, sessionttl.PhaseScheduled, repo.rescheduled[0].Phase)
	require.WithinDuration(t, time.Now().Add(time.Minute), repo.rescheduled[0].DeleteAt, time.Second)
	require.Empty(t, manager.deletedIDs)

	manager.sessions["expired"].status = "running"
	require.Equal(t, 1, execute()["deferred"])
	require.Len(t, repo.rescheduled, 2)
	require.Empty(t, repo.rescheduled[1].Phase, "running at the deadline must return to active-waiting")
	require.Empty(t, manager.deletedIDs)

	manager.sessions["expired"].status = "active"
	require.Equal(t, 1, execute()["deferred"])
	require.Len(t, repo.rescheduled, 3)
	require.Equal(t, sessionttl.PhaseScheduled, repo.rescheduled[2].Phase)
	require.WithinDuration(t, time.Now().Add(time.Minute), repo.rescheduled[2].DeleteAt, time.Second)

	repo.due[0].DeleteAt = time.Now().Add(-time.Second)
	result = execute()
	require.Equal(t, 1, result["succeeded"])
	require.Equal(t, []string{"expired"}, manager.deletedIDs)
	require.Equal(t, []string{"expired"}, repo.deleted)
}

func TestExecuteSessionTTLDeletionsUsesPublicRouteStatus(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"runtime": {id: "runtime", userID: "owner", scope: "user", status: "active"},
	}}
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "public", UserID: "owner", Scope: "user", RemoteSessionID: "runtime", Status: "running",
		Tags: map[string]string{"session_ttl": "1m"},
	}}
	// TTL=0 represents a v1 record created by the previous release. The route
	// metadata must migrate it safely when it is first rescheduled.
	repo := &cleanupTTLRepository{due: []sessionttl.Deletion{{SessionID: "public", DeleteAt: time.Now().Add(-time.Minute), Phase: sessionttl.PhaseScheduled, Version: 1}}}
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, routes).
		WithSessionTTLDeletionRepository(repo)
	req := httptest.NewRequest(http.MethodPost, "/internal/worker/session-ttl-deletions/execute", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()

	require.NoError(t, controller.Authenticate(controller.ExecuteSessionTTLDeletions)(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, manager.deletedIDs)
	require.Empty(t, repo.deleted)
	require.Len(t, repo.rescheduled, 1)
	require.Empty(t, repo.rescheduled[0].Phase)
	require.Equal(t, time.Minute, repo.rescheduled[0].TTL)
}

func TestExecuteSessionTTLDeletionsKeepsFailedDeletion(t *testing.T) {
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{SessionID: "expired", ManagerID: "manager", Status: "active"}}
	repo := &cleanupTTLRepository{due: []sessionttl.Deletion{{SessionID: "expired", DeleteAt: time.Now().Add(-time.Minute), TTL: time.Minute, Phase: sessionttl.PhaseScheduled, Version: 1}}}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{sessions: map[string]*fakeSession{}}, "secret", "execution-secret", nil, routes).
		WithSessionDeleter(func(c echo.Context) error { return c.NoContent(http.StatusBadGateway) }).
		WithSessionTTLDeletionRepository(repo)
	req := httptest.NewRequest(http.MethodPost, "/internal/worker/session-ttl-deletions/execute", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()

	require.NoError(t, controller.Authenticate(controller.ExecuteSessionTTLDeletions)(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, repo.deleted, "failed session deletion must remain queued")
}

func TestWorkerDeleteSessionKeepsPoolRouteWhenAllocationCleanupFails(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{"runtime-session": {id: "runtime-session", userID: "owner", scope: "user", status: "active"}}}
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		UserID: "owner", Scope: "user", Status: "active", SessionID: "public-session",
		RemoteSessionID: "runtime-session",
	}}
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, routes).
		WithSessionTTLDeletionRepository(duePublicSession()).WithSessionPoolAllocationCleaner(func(context.Context, string, *portrepos.SessionRoute) error {
		return errors.New("allocation cleanup failed")
	})
	req := httptest.NewRequest(http.MethodDelete, "/internal/worker/sessions/public-session", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("public-session")

	require.NoError(t, controller.Authenticate(controller.DeleteSession)(ctx))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Empty(t, routes.deletedIDs)
}

func TestWorkerSessionListPreservesPoolTTLRequest(t *testing.T) {
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"runtime": {id: "runtime", status: "stopped", request: &entities.RunServerRequest{SessionTTL: "2m"}},
	}}
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{SessionID: "public", RemoteSessionID: "runtime"}}
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, routes)
	req := httptest.NewRequest(http.MethodGet, "/internal/worker/sessions", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()
	require.NoError(t, controller.Authenticate(controller.ListSessions)(echo.New().NewContext(req, rec)))
	var sessions []struct {
		ID   string            `json:"id"`
		Tags map[string]string `json:"tags"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "public", sessions[0].ID)
	require.Equal(t, "2m", sessions[0].Tags["session_ttl"])
}

func TestWorkerSessionListUsesRouteLifecycleForClaimedPoolRuntime(t *testing.T) {
	completedAt := time.Now().Add(-2 * time.Minute).UTC()
	runtimeUpdatedAt := time.Now().UTC()
	runtimeTags := map[string]string{"runtime-only": "value", "shared": "runtime"}
	runtimeRequest := &entities.RunServerRequest{}
	manager := &fakeSessionManager{sessions: map[string]*fakeSession{
		"runtime": {
			id:        "runtime",
			status:    "running",
			updatedAt: runtimeUpdatedAt,
			tags:      runtimeTags,
			request:   runtimeRequest,
		},
	}}
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "public", RemoteSessionID: "runtime",
		Transport: portrepos.SessionRouteTransportDirectRuntime,
		Status:    "active", StatusUpdatedAt: completedAt,
		Tags: map[string]string{"session_ttl": "1m", "shared": "route"},
	}}
	controller := controllers.NewWorkerControlController(manager, "secret", "execution-secret", nil, routes)
	req := httptest.NewRequest(http.MethodGet, "/internal/worker/sessions", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()

	require.NoError(t, controller.Authenticate(controller.ListSessions)(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
	var sessions []struct {
		ID        string            `json:"id"`
		Tags      map[string]string `json:"tags"`
		Status    string            `json:"status"`
		UpdatedAt time.Time         `json:"updated_at"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "public", sessions[0].ID)
	require.Equal(t, "1m", sessions[0].Tags["session_ttl"])
	require.Equal(t, "route", sessions[0].Tags["shared"])
	require.Equal(t, "value", sessions[0].Tags["runtime-only"])
	require.Equal(t, "active", sessions[0].Status)
	require.True(t, sessions[0].UpdatedAt.Equal(completedAt))

	// Building the public alias must not mutate the claimed runtime metadata.
	require.Empty(t, runtimeRequest.SessionTTL)
	require.Equal(t, map[string]string{"runtime-only": "value", "shared": "runtime"}, runtimeTags)
}

func TestWorkerSessionListIncludesDirectRuntimeTTLRoute(t *testing.T) {
	startedAt := time.Now().Add(-2 * time.Minute)
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "public-session", RemoteSessionID: "runtime-session",
		Transport: portrepos.SessionRouteTransportDirectRuntime, UserID: "alice",
		Scope: string(entities.ScopeUser), StartedAt: startedAt, Status: "stopped", StatusUpdatedAt: startedAt.Add(time.Minute),
		Tags: map[string]string{"session_ttl": "1m"},
	}}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{sessions: map[string]*fakeSession{}}, "secret", "execution-secret", nil, routes)
	req := httptest.NewRequest(http.MethodGet, "/internal/worker/sessions", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()

	require.NoError(t, controller.Authenticate(controller.ListSessions)(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
	var sessions []struct {
		ID        string            `json:"id"`
		UpdatedAt time.Time         `json:"updated_at"`
		Status    string            `json:"status"`
		Tags      map[string]string `json:"tags"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "public-session", sessions[0].ID)
	require.Equal(t, "stopped", sessions[0].Status)
	require.True(t, sessions[0].UpdatedAt.Equal(routes.route.StatusUpdatedAt), "cleanup must use the completion time")
	require.Equal(t, "1m", sessions[0].Tags["session_ttl"])

}

func TestWorkerSessionListIncludesPendingDirectRuntimeRouteWithoutRemoteID(t *testing.T) {
	startedAt := time.Now().Add(-time.Minute)
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "direct-session", Transport: portrepos.SessionRouteTransportDirectRuntime,
		UserID: "alice", Scope: string(entities.ScopeUser), StartedAt: startedAt,
		Tags: map[string]string{
			"slackbot_id":       "bot-1",
			"slack_channel":     "C123",
			"slack_thread_ts":   "123.456",
			"triggered_user_id": "alice",
		},
	}}
	controller := controllers.NewWorkerControlController(&fakeSessionManager{sessions: map[string]*fakeSession{}}, "secret", "execution-secret", nil, routes)
	req := httptest.NewRequest(http.MethodGet, "/internal/worker/sessions", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()

	require.NoError(t, controller.Authenticate(controller.ListSessions)(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)
	var sessions []struct {
		ID     string            `json:"id"`
		Status string            `json:"status"`
		Tags   map[string]string `json:"tags"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "direct-session", sessions[0].ID)
	require.Equal(t, "creating", sessions[0].Status)
	require.Equal(t, routes.route.Tags, sessions[0].Tags)

	// Claiming assigns a runner ID. The direct-runtime route must remain visible
	// even when that runner is not part of the API manager's local session list.
	routes.route.RemoteSessionID = "runner-1"
	rec = httptest.NewRecorder()
	require.NoError(t, controller.Authenticate(controller.ListSessions)(echo.New().NewContext(req, rec)))
	sessions = nil
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, "direct-session", sessions[0].ID)
	require.Equal(t, "creating", sessions[0].Status)
	require.Equal(t, routes.route.Tags, sessions[0].Tags)
}

func TestRepeatedTTLStatusPreservesCompletionTime(t *testing.T) {
	completedAt := time.Now().Add(-2 * time.Minute)
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		SessionID: "ttl", Status: "active", StatusUpdatedAt: completedAt,
		Tags: map[string]string{"session_ttl": "1m"},
	}}
	controller := controllers.NewSessionController(nil, nil, controllers.WithSessionRouteRepository(routes))
	require.NoError(t, controller.RecordRemoteSessionStatus(context.Background(), routes.route, "stable"))
	require.Equal(t, "active", routes.route.Status)
	require.True(t, routes.route.StatusUpdatedAt.Equal(completedAt), "repeated status reads must not postpone cleanup")
}

func TestWorkerDeleteSessionUsesDurableRemoteDeletion(t *testing.T) {
	routes := &cleanupRouteRepository{route: &portrepos.SessionRoute{
		UserID: "owner", Scope: "user", Status: "active", SessionID: "public-session", RemoteSessionID: "runtime-session", ManagerID: "manager-a",
		Transport: portrepos.SessionRouteTransportDirectRuntime,
	}}
	called := false
	var cleanedAllocations []string
	controller := controllers.NewWorkerControlController(&fakeSessionManager{sessions: map[string]*fakeSession{}}, "secret", "execution-secret", nil, routes).
		WithSessionTTLDeletionRepository(duePublicSession()).WithSessionDeleter(func(c echo.Context) error {
		called = true
		return c.NoContent(http.StatusAccepted)
	}).
		WithSessionPoolAllocationCleaner(func(_ context.Context, sessionID string, _ *portrepos.SessionRoute) error {
			cleanedAllocations = append(cleanedAllocations, sessionID)
			return nil
		})
	req := httptest.NewRequest(http.MethodDelete, "/internal/worker/sessions/public-session", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("public-session")

	require.NoError(t, controller.Authenticate(controller.DeleteSession)(ctx))
	require.True(t, called)
	require.Equal(t, []string{"public-session"}, cleanedAllocations)
	require.Equal(t, http.StatusAccepted, rec.Code)
}

func (r *cleanupTTLRepository) Current(_ context.Context, d sessionttl.Deletion, now time.Time) bool {
	return len(r.due) > 0 && r.due[0] == d && !d.DeleteAt.After(now)
}
func duePublicSession() *cleanupTTLRepository {
	return &cleanupTTLRepository{due: []sessionttl.Deletion{{SessionID: "public-session", Phase: sessionttl.PhaseScheduled, TTL: time.Minute, Version: 1, DeleteAt: time.Now().Add(-time.Minute)}}}
}
func (r *cleanupRouteRepository) DeleteRunnerRoute(ctx context.Context, route *portrepos.SessionRoute) error {
	return r.Delete(ctx, route.SessionID)
}

type changingWorkerRoutes struct {
	*cleanupRouteRepository
	reads  int
	change func(*portrepos.SessionRoute) error
}

func (r *changingWorkerRoutes) GetFresh(_ context.Context, _ string) (*portrepos.SessionRoute, error) {
	r.reads++
	if r.reads == 2 {
		if err := r.change(r.route); err != nil {
			return nil, err
		}
	}
	return r.route, nil
}

func TestWorkerDeleteRevalidatesReservationAndAssignment(t *testing.T) {
	for _, mode := range []string{"ok", "owner", "scope", "team", "generation", "allocation", "runtime", "lookup", "reservation", "missing", "busy", "unknown", "personal-team", "empty-owner"} {
		t.Run(mode, func(t *testing.T) {
			mgr := &fakeSessionManager{sessions: map[string]*fakeSession{"runtime": {id: "runtime", userID: "owner", scope: "team", teamID: "org/team", status: "active"}}}
			repo := duePublicSession()
			route := &portrepos.SessionRoute{SessionID: "public-session", RemoteSessionID: "runtime", UserID: "owner", Scope: "team", TeamID: "org/team", Generation: 2, Status: "active"}
			switch mode {
			case "missing":
				repo.due = nil
			case "busy":
				route.Status = "running"
			case "unknown":
				route.Scope = "bogus"
			case "personal-team":
				route.Scope = "user"
			case "empty-owner":
				route.UserID = ""
			}
			routes := &changingWorkerRoutes{cleanupRouteRepository: &cleanupRouteRepository{route: route}, change: func(r *portrepos.SessionRoute) error {
				switch mode {
				case "owner":
					r.UserID = "new"
				case "team":
					r.TeamID = "org/new"
				case "scope":
					r.Scope = "user"
					r.TeamID = ""
				case "generation":
					r.Generation++
				case "allocation":
					r.AllocationID = "new"
				case "runtime":
					r.RemoteSessionID = "new"
				case "lookup":
					return errors.New("read failed")
				case "reservation":
					repo.due = nil
				}
				return nil
			}}
			wc := controllers.NewWorkerControlController(mgr, "secret", "execution-secret", nil, routes).WithSessionTTLDeletionRepository(repo)
			req := httptest.NewRequest(http.MethodDelete, "/internal/worker/sessions/public-session", nil)
			req.Header.Set(echo.HeaderAuthorization, "Bearer secret")
			rec := httptest.NewRecorder()
			c := echo.New().NewContext(req, rec)
			c.SetParamNames("sessionId")
			c.SetParamValues("public-session")
			require.NoError(t, wc.Authenticate(wc.DeleteSession)(c))
			if mode == "ok" {
				require.Equal(t, 204, rec.Code)
				require.Equal(t, []string{"runtime"}, mgr.deletedIDs)
				return
			}
			require.Equal(t, 403, rec.Code)
			require.Empty(t, mgr.deletedIDs)
			require.Empty(t, routes.deletedIDs)
		})
	}
}

func TestWorkerUnboundMutation(t *testing.T) {
	manager := &fakeSessionManager{}
	keys := &workerKeySpy{}
	wc := controllers.NewWorkerControlController(manager, "worker", "", keys, nil)
	for _, path := range []string{"", "/messages", "/stop"} {
		for _, body := range []string{`{"scope":"unknown"}`, `{"scope":"team","user_id":"u"}`, `{"user_id":"u","scope":"user"}`, `{"scope":"team","user_id":"u","team_id":"o/t"}`} {
			req := httptest.NewRequest(http.MethodPost, "/internal/worker/sessions/id"+path, strings.NewReader(body))
			req.Header.Set(echo.HeaderAuthorization, "Bearer worker")
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			c := echo.New().NewContext(req, rec)
			require.NoError(t, wc.Authenticate(wc.RejectUnboundSessionMutation)(c))
			require.Equal(t, http.StatusForbidden, rec.Code)
			require.Zero(t, keys.calls)
			require.Empty(t, manager.calls)
		}
	}
}

type workerKeySpy struct{ calls int }

func (k *workerKeySpy) EnsurePersonalAPIKey(context.Context, string) error     { k.calls++; return nil }
func (k *workerKeySpy) EnsureTeamServiceAccount(context.Context, string) error { k.calls++; return nil }
