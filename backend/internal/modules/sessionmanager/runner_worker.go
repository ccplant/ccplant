package sessionmanager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/heartbeat"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"github.com/takutakahashi/agentapi-proxy/pkg/utils"
)

// RunnerWorker exposes native process capacity through the same runner_claim_v1
// protocol used by pre-warmed Kubernetes Pods. Each goroutine represents one
// idle slot, so the parent store's compare-and-swap claim remains the sole
// allocator when multiple managers supply the same pool.
type RunnerWorker struct {
	manager                    repositories.SessionManager
	upstream, managerID, token string
	isolationPolicy            string
	client                     *http.Client
	mu                         sync.Mutex
	idle                       map[string]int
	runnerDir                  string
	saved                      map[string][]idleRunner
	heartbeat                  heartbeat.Observer
	backoff                    heartbeat.ManagerBackoff
}

type directSessionManager interface {
	CreateSessionDirect(context.Context, string, *entities.RunServerRequest, []byte) (entities.Session, error)
}

type runnerPool struct {
	Pool       string `json:"pool"`
	MinIdle    int    `json:"min_idle"`
	MaxRunners int    `json:"max_runners"`
	Enabled    bool   `json:"enabled"`
	Draining   bool   `json:"draining"`
}
type nativeClaim struct {
	Allocation struct {
		AllocationID string            `json:"allocation_id"`
		RunnerID     string            `json:"runner_id"`
		Requirements map[string]string `json:"requirements"`
		SessionID    string            `json:"session_id"`
		ManagerID    string            `json:"manager_id"`
		Generation   int64             `json:"generation"`
	} `json:"allocation"`
	LeaseID      string                           `json:"lease_id"`
	RuntimeToken string                           `json:"runtime_token"`
	Settings     *sessionsettings.SessionSettings `json:"settings"`
}

func NewRunnerWorker(manager repositories.SessionManager, upstream, managerID, token string) *RunnerWorker {
	return &RunnerWorker{manager: manager, upstream: strings.TrimRight(upstream, "/"), managerID: managerID, token: token, client: utils.NewHTTPClient(utils.HTTPClientConfig{Timeout: 35 * time.Second}), idle: map[string]int{}}
}

// NewIsolatedRunnerWorker binds the daemon's configured helper policy to this worker.
// A legacy boolean capability alone cannot identify the isolation protocol.
func NewIsolatedRunnerWorker(manager repositories.SessionManager, upstream, managerID, token, policy string) *RunnerWorker {
	w := NewRunnerWorker(manager, upstream, managerID, token)
	w.isolationPolicy = policy
	return w
}

func (w *RunnerWorker) Start(ctx context.Context) {
	if w.managerID == "" {
		log.Printf("[SESSION_RUNNER] manager ID is required")
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		w.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *RunnerWorker) reconcile(ctx context.Context) {
	telemetry.OperationVoid(ctx, "sessionmanager.RunnerWorker.reconcile", w.reconcileOnce)
}

func (w *RunnerWorker) reconcileOnce(ctx context.Context) {
	// Native managers communicate only with the backend. The backend owns the
	// shared Redis connection used for liveness, pool state, and control traffic.
	started := time.Now()
	if !w.backoff.Ready(started) {
		return
	}
	sessions := w.manager.ListSessions(entities.SessionFilter{})
	statuses := make(map[string]string, len(sessions))
	for _, session := range sessions {
		statuses[session.ID()] = entities.ManagerHeartbeatStatus(session.Status())
	}
	body, _ := json.Marshal(map[string]any{"session_statuses": statuses})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.upstream+"/internal/session-managers/"+url.PathEscape(w.managerID)+"/heartbeat", bytes.NewReader(body))
	if err == nil {
		req.Header.Set("Authorization", "Bearer "+w.token)
		req.Header.Set("Content-Type", "application/json")
	}
	var result struct {
		Pools              []runnerPool `json:"pools"`
		OrphanedSessionIDs []string     `json:"orphaned_session_ids"`
	}
	status, err := w.heartbeat.Send(ctx, w.client, req, err, heartbeat.Manager, w.managerID, started, &result)
	w.backoff.Observe(status, started)
	if err != nil {
		return
	}
	cleanupOrphanedSessions(w.manager, result.OrphanedSessionIDs)
	// Re-read after orphan cleanup so stale local workloads do not consume pool
	// capacity for another heartbeat interval.
	sessions = w.manager.ListSessions(entities.SessionFilter{})
	active := activeSessionCount(sessions)
	for _, p := range result.Pools {
		if !p.Enabled || p.Draining {
			continue
		}
		desired := p.MinIdle
		if desired < 1 {
			desired = 1
		}
		if p.MaxRunners > 0 && desired > p.MaxRunners-active {
			desired = p.MaxRunners - active
		}
		if desired < 0 {
			desired = 0
		}
		w.mu.Lock()
		missing := desired - w.idle[p.Pool]
		w.idle[p.Pool] += max(0, missing)
		w.mu.Unlock()
		for range max(0, missing) {
			go w.runSlot(ctx, p.Pool)
		}
	}
}

func activeSessionCount(sessions []entities.Session) int {
	active := 0
	for _, session := range sessions {
		if session == nil {
			continue
		}
		switch strings.ToLower(session.Status()) {
		case "error", "failed", "exited", "stopped", "terminated":
			continue
		default:
			active++
		}
	}
	return active
}

type orphanSessionDeleter interface {
	DeleteSession(string) error
}

func cleanupOrphanedSessions(manager orphanSessionDeleter, sessionIDs []string) {
	for _, sessionID := range sessionIDs {
		if sessionID == "" {
			continue
		}
		if err := manager.DeleteSession(sessionID); err != nil {
			log.Printf("[SESSION_RUNNER] cleanup orphaned session %s: %v", sessionID, err)
			continue
		}
		log.Printf("[SESSION_RUNNER] cleaned up orphaned session %s absent from parent routes", sessionID)
	}
}

func (w *RunnerWorker) runSlot(ctx context.Context, pool string) {
	telemetry.OperationVoid(ctx, "sessionmanager.RunnerWorker.runSlot", func(ctx context.Context) {
		w.runSlotOnce(ctx, pool)
	}, telemetry.String("runner.pool", pool))
}

func (w *RunnerWorker) runSlotOnce(ctx context.Context, pool string) {
	defer func() { w.mu.Lock(); w.idle[pool]--; w.mu.Unlock() }()
	runner, err := w.acquireRunner(ctx, pool)
	if err != nil {
		log.Printf("[SESSION_RUNNER] acquire runner: %v", err)
		return
	}
	runnerID, runnerToken := runner.ID, runner.Token
	var observer heartbeat.Observer
	for ctx.Err() == nil {
		claim, status, err := w.claim(ctx, runnerID, runnerToken, pool, &observer)
		// Session deletion can revoke a registration while this slot is polling.
		// Release the slot so reconciliation can register a fresh runner.
		if status == http.StatusUnauthorized {
			if err := w.retireRunner(runnerID); err != nil {
				log.Printf("[SESSION_RUNNER] retire %s: %v", runnerID, err)
			}
			return
		}
		if err != nil {
			sleepOrDone(ctx, 3*time.Second)
			continue
		}
		if status != http.StatusOK {
			continue
		}
		// Consume the registration before starting any workload. A restart
		// must never poll for a second allocation under a live session ID.
		retireErr := w.retireRunner(runnerID)
		if retireErr != nil {
			log.Printf("[SESSION_RUNNER] retire %s: %v", runnerID, retireErr)
		}
		if retireErr != nil || claim.Settings == nil || claim.RuntimeToken == "" || claim.Allocation.SessionID == "" {
			_ = w.complete(ctx, runnerID, runnerToken, claim.Allocation.SessionID, claim.LeaseID, claim.Allocation.AllocationID, claim.Allocation.Generation, "fail")
			return
		}
		claim.Settings.ParentRuntime = &sessionsettings.ParentRuntimeConfig{Enabled: true, Endpoint: w.upstream, SessionID: claim.Allocation.SessionID, ManagerID: claim.Allocation.ManagerID, Token: claim.RuntimeToken, Generation: claim.Allocation.Generation}
		req := runRequestFromSettings(claim.Settings)
		creator, ok := w.manager.(directSessionManager)
		if !ok || !w.admitNativeClaim(claim, runnerID) {
			_ = w.complete(ctx, runnerID, runnerToken, claim.Allocation.SessionID, claim.LeaseID, claim.Allocation.AllocationID, claim.Allocation.Generation, "fail")
			return
		}
		// The parent route addresses the allocated workload by runner ID. Keep the
		// manager's local session key aligned with that route so lifecycle commands
		// (especially DELETE) target the process that was actually created.
		if _, err = creator.CreateSessionDirect(ctx, runnerID, req, nil); err != nil {
			log.Printf("[SESSION_RUNNER] create %s for session %s: %v", runnerID, claim.Allocation.SessionID, err)
			_ = w.complete(ctx, runnerID, runnerToken, claim.Allocation.SessionID, claim.LeaseID, claim.Allocation.AllocationID, claim.Allocation.Generation, "fail")
			return
		}
		if err = w.complete(ctx, runnerID, runnerToken, claim.Allocation.SessionID, claim.LeaseID, claim.Allocation.AllocationID, claim.Allocation.Generation, "ack"); err != nil {
			log.Printf("[SESSION_RUNNER] ack %s: %v", claim.Allocation.SessionID, err)
		}
		return
	}
}

func (w *RunnerWorker) register(ctx context.Context, id, pool string) (string, error) {
	var out struct {
		RunnerToken string `json:"runner_token"`
	}
	err := w.managerRequest(ctx, http.MethodPost, "/internal/session-runners/register", map[string]string{"runner_id": id, "pool": pool}, &out)
	return out.RunnerToken, err
}
func (w *RunnerWorker) claim(ctx context.Context, id, token, pool string, observer *heartbeat.Observer) (*nativeClaim, int, error) {
	started := time.Now()
	u := w.upstream + "/internal/session-runners/allocations/next?wait=30s&pool=" + url.QueryEscape(pool)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err == nil {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Session-Runner-ID", id)
	}
	var out nativeClaim
	status, err := observer.Send(ctx, w.client, req, err, heartbeat.RunnerPoll, id, started, &out)
	return &out, status, err
}
func (w *RunnerWorker) complete(ctx context.Context, id, token, sessionID, leaseID, allocationID string, generation int64, action string) error {
	raw, _ := json.Marshal(map[string]any{"allocation_id": allocationID, "generation": generation, "lease_id": leaseID})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, w.upstream+"/internal/session-runners/allocations/"+url.PathEscape(sessionID)+"/"+action, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Session-Runner-ID", id)
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
func (w *RunnerWorker) managerRequest(ctx context.Context, method, path string, in, out any) error {
	raw, _ := json.Marshal(in)
	req, _ := http.NewRequestWithContext(ctx, method, w.upstream+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+w.token)
	req.Header.Set("X-Session-Manager-ID", w.managerID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func runRequestFromSettings(settings *sessionsettings.SessionSettings) *entities.RunServerRequest {
	req := &entities.RunServerRequest{UserID: settings.Session.UserID, Scope: entities.ResourceScope(settings.Session.Scope), TeamID: settings.Session.TeamID, AgentType: settings.Session.AgentType, Teams: settings.Session.Teams, InitialMessage: settings.InitialMessage, ProvisionSettings: settings}
	for _, storage := range settings.Storages {
		resolved := entities.ResolvedStorageAttachment{StorageAttachment: entities.StorageAttachment{StorageID: storage.StorageID, StoragePath: storage.StoragePath, MountPath: storage.MountPath, ReadOnly: storage.ReadOnly, Managed: storage.Managed}, Kind: entities.StorageKind(storage.Kind), Revision: storage.Revision}
		for _, file := range storage.Files {
			resolved.Files = append(resolved.Files, entities.StorageFile{Path: file.Path, Digest: file.Digest, Size: file.Size, Mode: file.Mode, Revision: file.Revision})
		}
		req.Storages = append(req.Storages, resolved)
	}
	if settings.Repository != nil {
		req.RepoInfo = &entities.RepositoryInfo{FullName: settings.Repository.FullName, CloneDir: settings.Repository.CloneDir, Branch: settings.Repository.Branch, PR: settings.Repository.PR}
	}
	return req
}

func sleepOrDone(ctx context.Context, duration time.Duration) {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// Recheck the parent-pinned requirement locally. A stale or manually edited
// registration label must never cause a trusted-only daemon to execute it.
func (w *RunnerWorker) admitNativeClaim(c *nativeClaim, runner string) bool {
	return w.admitNativeClaimForOS(c, runner, runtime.GOOS)
}

func (w *RunnerWorker) admitNativeClaimForOS(c *nativeClaim, runner, goos string) bool {
	policy, required := c.Allocation.Requirements[core.NativeIsolationLabel]
	capable, ok := w.manager.(interface{ NativeIsolationEnabled() bool })
	isolated := ok && capable.NativeIsolationEnabled()
	local := core.NativeIsolationForOS(goos)
	if isolated != (w.isolationPolicy != "") || isolated && w.isolationPolicy != local {
		return false
	}
	if required && (!isolated || policy != local || !core.ValidNativeIsolationLabels(c.Allocation.Requirements)) {
		return false
	}
	if !isolated {
		return true
	}
	a := c.Allocation
	return runner != "" && a.RunnerID == runner && a.ManagerID != "" && a.ManagerID == w.managerID && a.Generation > 0 && a.AllocationID != "" && c.LeaseID != ""
}
