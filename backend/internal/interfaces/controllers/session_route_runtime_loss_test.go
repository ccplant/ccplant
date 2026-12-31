package controllers_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	control "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	runner "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

// Exercise the real tunnel, including its boolean compatibility API and queue.
type runtimeLeaseStore struct {
	control.Store
	managerError error
	lookup       func() (bool, error)
	commands     []control.Command
}

func (s *runtimeLeaseStore) IsManagerConnected(_ context.Context, id string) (bool, error) {
	if id == "manager-a" {
		return s.managerError == nil, s.managerError
	}
	return s.lookup()
}
func (s *runtimeLeaseStore) EnqueueCommand(_ context.Context, _ string, command control.Command) (string, error) {
	s.commands = append(s.commands, command)
	return "stream", nil
}
func (*runtimeLeaseStore) ReadFrames(context.Context, string, string, time.Duration, int64) ([]control.ResponseFrame, error) {
	return nil, nil
}

type leaseRoutes struct {
	*reconcileRouteRepo
	conflict bool
}

func (r *leaseRoutes) Save(ctx context.Context, route *repositories.SessionRoute) error {
	if r.conflict {
		r.routes[route.SessionID].Status = "active"
		return errors.New("route changed before commit")
	}
	return r.reconcileRouteRepo.Save(ctx, route)
}

func TestReconcileSessionRoutesRuntimeLease(t *testing.T) {
	for _, tc := range []struct {
		name string
		// Each step is a five-minute pass. The final check runs within the same pass.
		steps []string
	}{
		{"timeouts", []string{"timeout", "timeout", "timeout", "timeout"}},
		{"interrupted", []string{"absent", "timeout", "absent", "absent", "delete"}},
		{"canceled", []string{"absent", "cancel", "absent", "absent", "delete"}},
		{"replacement", []string{"absent", "absent", "replace", "absent", "delete"}},
		{"reconnected before delete", []string{"absent", "absent", "reconnect", "absent"}},
		{"timeout before delete", []string{"absent", "absent", "late timeout", "absent"}},
		{"allocation changed before delete", []string{"absent", "absent", "allocation"}},
		{"route changed before delete", []string{"absent", "absent", "generation"}},
		{"status changed before delete", []string{"absent", "absent", "active"}},
		{"manager timeout", []string{"absent", "absent", "manager timeout", "absent"}},
		{"missing allocation id", []string{"missing id", "absent", "absent"}},
		{"wrong pool", []string{"pool", "absent", "absent"}},
		{"wrong token", []string{"token", "absent", "absent"}},
		{"missing manager", []string{"manager", "absent", "absent"}},
		{"missing status", []string{"status", "absent", "absent"}},
		{"zero generation", []string{"zero", "absent", "absent"}},
		{"commit conflict", []string{"absent", "absent", "conflict"}},
		{"confirmed", []string{"absent", "absent", "delete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1700000000, 0)
			routes, store := newReconcileFixture(now)
			const id = "healthy"
			route := routes.routes[id]
			route.RemoteSessionID = "runner-healthy"
			route.AllocationID = "allocation"
			route.Generation = 1
			route.Pool = "pool"
			route.RuntimeTokenHash = "hash"
			route.Tags = map[string]string{"session_ttl": "1h"}
			routes.routes = map[string]*repositories.SessionRoute{id: route}
			a := store.allocations[id]
			a.Generation = 1
			a.Pool = route.Pool
			a.RuntimeTokenHash = route.RuntimeTokenHash
			a.AllocationID = route.AllocationID
			a.Status = runner.AllocationRunning
			store.allocations = map[string]*runner.Allocation{id: a}
			store.configurations = []runner.ConfigurationRef{{SessionID: id, UpdatedAt: now.Add(-time.Hour)}}
			leases := &runtimeLeaseStore{}
			repo := &leaseRoutes{reconcileRouteRepo: routes}
			controller := controllers.NewSessionController(&routeSessionManagerProvider{manager: &fakeSessionManager{sessions: map[string]*fakeSession{}}}, nil,
				controllers.WithSessionRouteRepository(repo), controllers.WithSessionRunnerStore(store), controllers.WithESMControlTunnel(esmcontrol.NewTunnel(leases)))
			for i, step := range tc.steps {
				repo.conflict = step == "conflict"
				leases.managerError = nil
				switch step {
				case "manager timeout":
					leases.managerError = context.DeadlineExceeded
				case "missing id":
					a.AllocationID = ""
					route.AllocationID = ""
				case "pool":
					a.Pool = "other"
				case "token":
					a.RuntimeTokenHash = "other"
				case "manager":
					a.ManagerID = ""
				case "status":
					a.Status = ""
				case "zero":
					a.Generation = 0
					route.Generation = 0
				case "replace":
					route.Generation++
					a.Generation++
				}
				ctx, cancel := context.WithCancel(t.Context())
				calls := 0
				leases.lookup = func() (bool, error) {
					calls++
					if step == "timeout" {
						return false, context.DeadlineExceeded
					}
					if step == "cancel" {
						cancel()
					}
					if calls == 2 {
						switch step {
						case "reconnect":
							return true, nil
						case "late timeout":
							return false, context.DeadlineExceeded
						case "generation":
							route.Generation++
						case "allocation":
							a.Generation++
						case "active":
							route.Status = "active"
						}
					}
					return false, nil
				}
				result := controller.ReconcileSessionRoutes(ctx, controllers.SessionRouteReconcileOptions{Now: func() time.Time { return now.Add(time.Duration(i) * 5 * time.Minute) }})
				cancel()
				wantErrors, wantCalls, wantDeletes, wantFailures := 0, 1, 0, 0
				switch step {
				case "timeout", "cancel", "manager timeout":
					wantErrors = 1
				case "late timeout":
					wantErrors, wantCalls = 1, 2
				case "generation", "allocation", "active", "reconnect":
					wantCalls = 2
				case "conflict":
					wantCalls, wantFailures = 2, 1
				case "delete":
					wantDeletes, wantCalls = 1, 2
				}
				if calls != wantCalls || result.ConnectionErrors != wantErrors || result.Failed != wantFailures || result.Finalized[controllers.RouteReconcileRuntimeLost] != wantDeletes || len(leases.commands) != wantDeletes {
					t.Fatalf("pass %d (%s): checks=%d commands=%d result=%+v", i, step, calls, len(leases.commands), result)
				}
				if routes.routes[id] == nil || store.allocations[id] != a || len(routes.deleted) != 0 || len(store.deletedConfigs) != 0 {
					t.Fatalf("pass %d (%s): lost route, allocation or configuration", i, step)
				}
				route = routes.routes[id]
				if step == "conflict" && route.Status != "active" {
					t.Fatal("overwrote recovered route")
				}
				if wantDeletes == 0 && (route.DeletionRequestID != "" || route.Status == "terminating") {
					t.Fatalf("pass %d unexpectedly started deletion", i)
				}
				if wantDeletes == 1 && (leases.commands[0].Method != http.MethodDelete || leases.commands[0].RemoteSessionID != a.RunnerID || route.DeletionRequestID == "") {
					t.Fatal("missing durable runner DELETE")
				}
			}
		})
	}
}
