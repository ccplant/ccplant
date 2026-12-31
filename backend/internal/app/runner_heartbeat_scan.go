package app

import (
	"context"
	"errors"
	"log"
	"sort"
	"time"

	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

type runnerHeartbeatScan struct{ last string }
type runnerHeartbeatInventory struct {
	ResumeObservations map[string]sessionrunnercore.ResumeProbe `json:"resume_observations,omitempty"`
	IDs                *[]string                                `json:"local_runner_ids,omitempty"`
	Statuses           map[string]string                        `json:"session_statuses,omitempty"`
}

// ListRunnerSessionIDs returns sorted IDs. Resume strictly after the last
// attempted runner even when it timed out or disappeared between iterations.
func (s *runnerHeartbeatScan) collect(ctx context.Context, list func(context.Context) ([]string, error), refresh func(context.Context, string) (string, error)) (runnerHeartbeatInventory, bool) {
	// Leave the HTTP client its full ten seconds even if Kubernetes stalls.
	ctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	started := time.Now()
	ids, err := list(ctx)
	if err != nil || ids == nil || ctx.Err() != nil {
		log.Printf("[SESSION_MANAGER] Runner inventory unavailable: %v", err)
		return runnerHeartbeatInventory{}, false
	}
	failed := false
	// Service membership is authoritative independently of incremental statuses.
	result := runnerHeartbeatInventory{IDs: &ids, Statuses: make(map[string]string)}
	start := sort.Search(len(ids), func(i int) bool { return ids[i] > s.last })
	for i := range ids {
		// Yield between successful reads while Kubernetes is still responsive.
		if i > 0 && time.Since(started) >= 12*time.Second {
			break
		}
		if ctx.Err() != nil {
			break
		}
		id := ids[(start+i)%len(ids)]
		s.last = id
		status, err := refresh(ctx, id)
		if err != nil {
			failed = true
			log.Printf("[SESSION_MANAGER] Refresh runner %s status: %v", id, err)
			continue
		}
		result.Statuses[id] = status
	}
	return result, ctx.Err() == nil && !failed
}

const (
	managerHeartbeatInterval = 30 * time.Second
	managerHeartbeatTimeout  = 25 * time.Second
)

func runManagerHeartbeatLoop(ctx context.Context, interval, timeout time.Duration, attempt func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		attempt(attemptCtx)
		if errors.Is(attemptCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			log.Printf("[SESSION_MANAGER] Heartbeat iteration exceeded its deadline of %s", timeout)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
