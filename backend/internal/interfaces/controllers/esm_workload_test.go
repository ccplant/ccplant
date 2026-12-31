package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	esm "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	queue "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"k8s.io/client-go/kubernetes/fake"
)

type workloadRoutes struct {
	portrepos.SessionRouteRepository
	fresh func(context.Context, string) (*portrepos.SessionRoute, error)
}

func (r workloadRoutes) GetFresh(ctx context.Context, id string) (*portrepos.SessionRoute, error) {
	return r.fresh(ctx, id)
}

func TestESMWorkloadDeleteAndStatus(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	f := newPersistenceFixture(infra.NewStore(kvstore.NewKubernetesStore(client), "test"))
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	token, hash, err := newSessionRunnerToken()
	require.NoError(t, err)
	require.NoError(t, f.CreateManager(ctx, &core.Manager{ID: "manager", Enabled: true, ConnectionTokenHash: hash}))
	f.add(t, routes, &portrepos.SessionRoute{SessionID: "session", RemoteSessionID: "runner", ManagerID: "manager", UserID: "alice", Status: "templated"})
	redisClient := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	store := queue.NewRedisStore(redisClient)
	c := NewESMControlController(store, nil, f)
	c.SetRoutes(routes)
	params := map[string]string{"managerId": "manager"}
	headers := map[string]string{"Authorization": "Bearer " + token}
	enqueue := func(cmd esm.Command) string {
		stream, e := store.EnqueueCommand(ctx, "manager", cmd)
		require.NoError(t, e)
		return stream
	}
	poll := func(after string, want string) []esm.Command {
		t.Helper()
		res := callSessionPoolHandler(t, c.WaitCommands, http.MethodGet, "/?after="+after, nil, params, headers)
		require.Equal(t, 200, res.Code)
		var batch struct {
			Commands []esm.Command `json:"commands"`
			Cursor   string        `json:"next_cursor"`
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &batch))
		require.Equal(t, want, batch.Cursor)
		return batch.Commands
	}
	del := esm.Command{ID: "retire", ManagerID: "manager", SessionID: "session", RemoteSessionID: "runner", Method: http.MethodDelete, Path: "/api/v1/sessions/runner", Headers: map[string][]string{"X-Forwarded-User": {"alice"}}, CreatedAt: time.Now().UTC(), Deadline: time.Now().Add(time.Minute)}
	for _, mutate := range []func(*esm.Command){
		func(x *esm.Command) { x.Method = http.MethodGet },
		func(x *esm.Command) { x.Path += "/messages" },
		func(x *esm.Command) { x.RawQuery = "force=true" },
		func(x *esm.Command) { x.Body = []byte("private") },
		func(x *esm.Command) { x.CancelRequestID = "other" },
		func(x *esm.Command) { x.RemoteSessionID = ".."; x.Path = "/api/v1/sessions/.." },
	} {
		x := del
		mutate(&x)
		require.False(t, managementCommand(x, "manager"))
	}
	bad := del
	bad.Method = http.MethodGet
	bad.ID = "read"
	blocked := enqueue(bad)
	require.Empty(t, poll("0-0", blocked))
	stream := enqueue(del)
	c.SetRoutes(workloadRoutes{routes, func(context.Context, string) (*portrepos.SessionRoute, error) { return nil, context.DeadlineExceeded }})
	require.Empty(t, poll("0-0", blocked))
	require.Equal(t, 503, callSessionPoolHandler(t, c.WaitCommands, http.MethodGet, "/?after="+blocked, nil, params, headers).Code)
	c.SetRoutes(routes)
	a := f.allocations["session"]
	for _, mutate := range []func(*core.Allocation){
		func(x *core.Allocation) { x.ManagerID = "other" },
		func(x *core.Allocation) { x.Generation++ },
		func(x *core.Allocation) { x.Pool = "other" },
		func(x *core.Allocation) { x.RunnerID = "other" },
		func(x *core.Allocation) { x.CreatedAt = del.CreatedAt.Add(time.Second) },
	} {
		x := *a
		mutate(&x)
		f.allocations["session"] = &x
		assigned, e := c.assignedWorkload(ctx, del)
		require.NoError(t, e)
		require.False(t, assigned)
	}
	f.allocations["session"] = a
	enqueue(esm.Command{ID: "status", ManagerID: "manager", Method: http.MethodGet, Path: "/internal/esm-management/status"})
	bad.ID = "last"
	last := enqueue(bad)
	batch := poll("0-0", last)
	require.Len(t, batch, 2)
	require.Equal(t, del.Path, batch[0].Path)
	require.Empty(t, batch[0].Headers)
	require.Empty(t, batch[0].SessionID)
	require.Equal(t, "status", batch[1].ID)
	c.SetRoutes(workloadRoutes{routes, func(ctx context.Context, id string) (*portrepos.SessionRoute, error) {
		m, e := f.GetManager(ctx, "manager")
		require.NoError(t, e)
		m.Enabled = false
		require.NoError(t, f.UpdateManager(ctx, m))
		return routes.GetFresh(ctx, id)
	}})
	require.Equal(t, 401, callSessionPoolHandler(t, c.WaitCommands, http.MethodGet, "/?after="+blocked, nil, params, headers).Code)
	m, e := f.GetManager(ctx, "manager")
	require.NoError(t, e)
	m.Enabled = true
	require.NoError(t, f.UpdateManager(ctx, m))
	c.SetRoutes(routes)
	ack := func(id, cursor string, params map[string]string) int {
		return callSessionPoolHandler(t, c.AppendFrames, http.MethodPost, "/", map[string]any{"frames": []esm.ResponseFrame{{ID: "frame", RequestID: id, CommandStreamID: cursor, Done: true, Status: 204}}}, params, headers).Code
	}
	require.Equal(t, 403, ack("read", blocked, params))
	require.Equal(t, 403, ack("retire", last, params))
	require.Equal(t, 202, ack("retire", stream, params))
	remaining := poll("0-0", last)
	require.Len(t, remaining, 1)
	require.Equal(t, "status", remaining[0].ID)
	// Current workers send frames without a managerId path parameter.
	require.Equal(t, 202, ack("status", remaining[0].StreamID, nil))
	require.Empty(t, poll("0-0", last))
	stale := del
	stale.ID = "stale"
	stale.SessionID = "gone"
	staleCursor := enqueue(stale)
	require.Empty(t, poll(last, staleCursor))
	frames, e := store.ReadFrames(ctx, stale.ID, "0-0", 0, 10)
	require.NoError(t, e)
	require.Len(t, frames, 1)
	require.True(t, frames[0].Done)
	require.Equal(t, http.StatusForbidden, frames[0].Status)
}

type deletionRecorder struct {
	SessionCreator
	deleted []string
}

func (r *deletionRecorder) DeleteSessionPoolAllocation(_ context.Context, id string) error {
	r.deleted = append(r.deleted, id)
	return nil
}

func TestESMCompletedDeletionReleasesOnlyMatchingRoute(t *testing.T) {
	ctx := t.Context()
	client := fake.NewSimpleClientset()
	f := newPersistenceFixture(infra.NewStore(kvstore.NewKubernetesStore(client), "test"))
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	token, hash, err := newSessionRunnerToken()
	require.NoError(t, err)
	require.NoError(t, f.CreateManager(ctx, &core.Manager{ID: "manager", Enabled: true, ConnectionTokenHash: hash}))
	f.add(t, routes, &portrepos.SessionRoute{SessionID: "session", RemoteSessionID: "runner", ManagerID: "manager", UserID: "alice", Status: "terminating", DeletionRequestID: "current"})
	redisClient := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	store := queue.NewRedisStore(redisClient)
	c := NewESMControlController(store, nil, f)
	c.SetRoutes(routes)
	creator := &deletionRecorder{}
	c.SetSessionController(NewSessionController(nil, creator, WithSessionRouteRepository(routes), WithESMControlTunnel(queue.NewTunnel(store))))
	for _, id := range []string{"stale", "current"} {
		cmd := esm.Command{ID: id, ManagerID: "manager", SessionID: "session", RemoteSessionID: "runner", Method: http.MethodDelete, Path: "/api/v1/sessions/runner", CreatedAt: time.Now().UTC(), Deadline: time.Now().Add(time.Minute)}
		stream, err := store.EnqueueCommand(ctx, "manager", cmd)
		require.NoError(t, err)
		frames := []esm.ResponseFrame{{ID: "start", RequestID: id, Status: 204}, {ID: "end", RequestID: id, Sequence: 1, CommandStreamID: stream, Done: true}}
		result := callSessionPoolHandler(t, c.AppendFrames, http.MethodPost, "/", map[string]any{"frames": frames}, map[string]string{"managerId": "manager"}, map[string]string{"Authorization": "Bearer " + token})
		require.Equal(t, 202, result.Code)
		if id == "stale" {
			require.Empty(t, creator.deleted)
		}
	}
	require.Equal(t, []string{"session"}, creator.deleted)
	route, err := routes.GetFresh(ctx, "session")
	require.NoError(t, err)
	require.Nil(t, route)
}
