package controllers

import (
	"context"
	"sync"
	"testing"
	"time"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type assignmentReadStore struct {
	core.Store
	allocation core.Allocation
	runner     core.Runner
	manager    core.Manager
	barrier    sync.WaitGroup
}

func (s *assignmentReadStore) GetAllocation(_ context.Context, id string) (*core.Allocation, error) {
	s.barrier.Done()
	s.barrier.Wait()
	if id != s.allocation.SessionID {
		return nil, core.ErrNotFound
	}
	return &s.allocation, nil
}

func (s *assignmentReadStore) GetRunner(_ context.Context, id string) (*core.Runner, error) {
	s.barrier.Done()
	s.barrier.Wait()
	if id != s.runner.ID {
		return nil, core.ErrNotFound
	}
	return &s.runner, nil
}

func (s *assignmentReadStore) GetManager(_ context.Context, id string) (*core.Manager, error) {
	s.barrier.Done()
	s.barrier.Wait()
	if id != s.manager.ID {
		return nil, core.ErrNotFound
	}
	return &s.manager, nil
}

func TestCurrentRuntimeAssignmentConcurrentReads(t *testing.T) {
	s := &assignmentReadStore{
		runner:  core.Runner{ID: "r", ManagerID: "m", Pool: "p", Status: core.RunnerRunning},
		manager: core.Manager{ID: "m", Enabled: true},
	}
	s.allocation = core.Allocation{
		SessionID: "s", AllocationID: "a", Pool: "p", ManagerID: "m", RunnerID: "r",
		Generation: 1, RuntimeTokenHash: "h", RunnerRegistration: core.RegistrationDigest(&s.runner),
		Status: core.AllocationRunning,
	}
	route := &repositories.SessionRoute{
		SessionID: "s", Pool: "p", ManagerID: "m", RemoteSessionID: "r",
		Generation: 1, RuntimeTokenHash: "h",
	}
	check := func(want bool) {
		t.Helper()
		s.barrier.Add(3)
		result := make(chan bool, 1)
		go func() {
			id, ok := currentRuntimeAssignment(t.Context(), s, route, time.Now())
			result <- (want && ok && id == "a") || (!want && !ok && id == "")
		}()
		select {
		case correct := <-result:
			if !correct {
				t.Fatalf("expected authorized=%v", want)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("assignment reads did not run concurrently")
		}
	}
	check(true)
	s.manager.Enabled = false
	check(false)
	s.manager.Enabled = true
	s.runner.TokenHash = "rotated"
	check(false)
	s.runner.TokenHash = ""
	s.allocation.RunnerID = "other"
	check(false)
}
