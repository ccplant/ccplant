package slackbot_cleanup

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

// CleanupWorkerConfig holds configuration for the session TTL trigger worker.
type CleanupWorkerConfig struct {
	// CheckInterval is retained for configuration compatibility.
	CheckInterval time.Duration
	// SessionTTLCheckInterval is how often the worker triggers deletion queue execution.
	// Default: 1m
	SessionTTLCheckInterval time.Duration
	// SessionTTL is the default duration after startup before a Slackbot session is deleted.
	// Default: 72h (3 days)
	SessionTTL time.Duration
	// Enabled controls whether the worker actually runs.
	Enabled bool
	// DryRun disables the API trigger.
	// Default: false
	DryRun bool
}

// DefaultCleanupWorkerConfig returns the default configuration.
func DefaultCleanupWorkerConfig() CleanupWorkerConfig {
	return CleanupWorkerConfig{
		CheckInterval:           1 * time.Hour,
		SessionTTLCheckInterval: 1 * time.Minute,
		SessionTTL:              72 * time.Hour,
		Enabled:                 true,
		DryRun:                  false,
	}
}

// CleanupWorker periodically asks the API to execute due TTL deletion requests.
type CleanupWorker struct {
	sessionManager portrepos.SessionManager
	config         CleanupWorkerConfig

	stopCh  chan struct{}
	running bool
	mu      sync.Mutex
	wg      sync.WaitGroup
}

// NewCleanupWorker creates a new CleanupWorker.
func NewCleanupWorker(
	sessionManager portrepos.SessionManager,
	config CleanupWorkerConfig,
) *CleanupWorker {
	return &CleanupWorker{
		sessionManager: sessionManager,
		config:         config,
		stopCh:         make(chan struct{}),
	}
}

// Start begins the cleanup worker loop. It is safe to call from multiple goroutines.
func (w *CleanupWorker) Start(ctx context.Context) error {
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return nil
	}
	w.running = true
	w.stopCh = make(chan struct{})
	w.mu.Unlock()

	w.wg.Add(1)
	go w.run(ctx)

	dryRunNote := ""
	if w.config.DryRun {
		dryRunNote = " (dry-run mode: no sessions will be deleted)"
	}
	log.Printf("[SESSION_TTL_CLEANUP] Started with trigger interval %v%s", w.config.SessionTTLCheckInterval, dryRunNote)
	return nil
}

// Stop gracefully stops the worker.
func (w *CleanupWorker) Stop() {
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		return
	}
	w.running = false
	close(w.stopCh)
	w.mu.Unlock()

	w.wg.Wait()
	log.Printf("[SLACKBOT_CLEANUP] Stopped")
}

// run is the main worker loop.
func (w *CleanupWorker) run(ctx context.Context) {
	defer w.wg.Done()

	ttlInterval := w.config.SessionTTLCheckInterval
	if ttlInterval <= 0 {
		ttlInterval = 1 * time.Minute
	}
	ttlTicker := time.NewTicker(ttlInterval)
	defer ttlTicker.Stop()

	// Run immediately on start.
	w.pruneSessionsWithTTL(ctx)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[SLACKBOT_CLEANUP] Context cancelled, stopping")
			return
		case <-w.stopCh:
			log.Printf("[SLACKBOT_CLEANUP] Stop signal received")
			return
		case <-ttlTicker.C:
			w.pruneSessionsWithTTL(ctx)
		}
	}
}

type sessionTTLCleanupTrigger interface {
	TriggerSessionTTLCleanup(context.Context) error
}

// pruneSessionsWithTTL asks the API to execute its durable deletion queue. The
// worker deliberately owns neither the queue nor session deletion.
func (w *CleanupWorker) pruneSessionsWithTTL(ctx context.Context) {
	if w.config.DryRun {
		log.Printf("[SESSION_TTL_CLEANUP] [DRY-RUN] Would trigger the session TTL deletion API")
		return
	}
	trigger, ok := w.sessionManager.(sessionTTLCleanupTrigger)
	if !ok {
		log.Printf("[SESSION_TTL_CLEANUP] Session TTL deletion API trigger is unavailable")
		return
	}
	if err := trigger.TriggerSessionTTLCleanup(ctx); err != nil {
		log.Printf("[SESSION_TTL_CLEANUP] Failed to trigger deletion API: %v", err)
	}
}

// LeaderCleanupWorker combines leader election with the Slackbot cleanup worker.
// Only the elected leader runs the cleanup loop, preventing duplicate deletions
// in multi-replica deployments.
type LeaderCleanupWorker struct {
	worker  *CleanupWorker
	elector *schedule.LeaderElector
}

// NewLeaderCleanupWorker creates a new LeaderCleanupWorker.
func NewLeaderCleanupWorker(
	sessionManager portrepos.SessionManager,
	leaderElectionClient schedule.LeaseClient,
	workerConfig CleanupWorkerConfig,
	electionConfig schedule.LeaderElectionConfig,
) *LeaderCleanupWorker {
	// Use a distinct lease name so this worker does not compete with the schedule worker.
	electionConfig.LeaseName = schedule.SlackbotCleanupWorkerLeaseName

	worker := NewCleanupWorker(sessionManager, workerConfig)
	elector := schedule.NewLeaderElector(leaderElectionClient, electionConfig)

	return &LeaderCleanupWorker{
		worker:  worker,
		elector: elector,
	}
}

// Run starts the leader election loop. Only the leader runs the cleanup worker.
func (lw *LeaderCleanupWorker) Run(ctx context.Context) {
	lw.elector.Run(ctx,
		func(leaderCtx context.Context) {
			if err := lw.worker.Start(leaderCtx); err != nil {
				log.Printf("[SLACKBOT_CLEANUP] Failed to start worker: %v", err)
			}
		},
		func() {
			lw.worker.Stop()
		},
	)
}

// Stop gracefully stops the leader cleanup worker.
func (lw *LeaderCleanupWorker) Stop() {
	lw.worker.Stop()
}
