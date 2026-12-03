package sessionttlworker

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

// Config controls how often the worker triggers execution of durable TTL
// deletion reservations.
type Config struct {
	// TriggerInterval is how often the worker triggers deletion queue execution.
	// Default: 1m
	TriggerInterval time.Duration
	// DryRun disables the API trigger.
	// Default: false
	DryRun bool
}

// DefaultConfig returns the default worker configuration.
func DefaultConfig() Config {
	return Config{TriggerInterval: time.Minute}
}

// Worker periodically asks the API to execute due TTL deletion requests.
type Worker struct {
	sessionManager portrepos.SessionManager
	config         Config

	stopCh  chan struct{}
	running bool
	mu      sync.Mutex
	wg      sync.WaitGroup
}

// New creates a Worker.
func New(sessionManager portrepos.SessionManager, config Config) *Worker {
	return &Worker{sessionManager: sessionManager, config: config, stopCh: make(chan struct{})}
}

// Start begins the trigger loop. It is safe to call from multiple goroutines.
func (w *Worker) Start(ctx context.Context) error {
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
		dryRunNote = " (dry-run mode: API trigger disabled)"
	}
	log.Printf("[SESSION_TTL_WORKER] Started with trigger interval %v%s", w.triggerInterval(), dryRunNote)
	return nil
}

// Stop gracefully stops the worker.
func (w *Worker) Stop() {
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		return
	}
	w.running = false
	close(w.stopCh)
	w.mu.Unlock()

	w.wg.Wait()
	log.Printf("[SESSION_TTL_WORKER] Stopped")
}

func (w *Worker) triggerInterval() time.Duration {
	if w.config.TriggerInterval > 0 {
		return w.config.TriggerInterval
	}
	return time.Minute
}

func (w *Worker) run(ctx context.Context) {
	defer w.wg.Done()
	ticker := time.NewTicker(w.triggerInterval())
	defer ticker.Stop()

	// Run immediately on start.
	w.trigger(ctx)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[SESSION_TTL_WORKER] Context cancelled, stopping")
			return
		case <-w.stopCh:
			log.Printf("[SESSION_TTL_WORKER] Stop signal received")
			return
		case <-ticker.C:
			w.trigger(ctx)
		}
	}
}

type cleanupTrigger interface {
	TriggerSessionTTLCleanup(context.Context) error
}

// trigger asks the API to execute its durable deletion queue. The worker owns
// neither the queue nor session deletion.
func (w *Worker) trigger(ctx context.Context) {
	if w.config.DryRun {
		log.Printf("[SESSION_TTL_WORKER] [DRY-RUN] Would trigger the session TTL deletion API")
		return
	}
	trigger, ok := w.sessionManager.(cleanupTrigger)
	if !ok {
		log.Printf("[SESSION_TTL_WORKER] Session TTL deletion API trigger is unavailable")
		return
	}
	if err := trigger.TriggerSessionTTLCleanup(ctx); err != nil {
		log.Printf("[SESSION_TTL_WORKER] Failed to trigger deletion API: %v", err)
	}
}

// LeaderWorker combines leader election with the TTL trigger worker. Only the
// elected leader runs the trigger loop.
type LeaderWorker struct {
	worker  *Worker
	elector *schedule.LeaderElector
}

// NewLeaderWorker creates a leader-elected TTL worker.
func NewLeaderWorker(
	sessionManager portrepos.SessionManager,
	leaderElectionClient schedule.LeaseClient,
	workerConfig Config,
	electionConfig schedule.LeaderElectionConfig,
) *LeaderWorker {
	electionConfig.LeaseName = schedule.SessionTTLWorkerLeaseName
	worker := New(sessionManager, workerConfig)
	elector := schedule.NewLeaderElector(leaderElectionClient, electionConfig)
	return &LeaderWorker{worker: worker, elector: elector}
}

// Run starts the leader election loop.
func (lw *LeaderWorker) Run(ctx context.Context) {
	lw.elector.Run(ctx,
		func(leaderCtx context.Context) {
			if err := lw.worker.Start(leaderCtx); err != nil {
				log.Printf("[SESSION_TTL_WORKER] Failed to start worker: %v", err)
			}
		},
		func() { lw.worker.Stop() },
	)
}

// Stop gracefully stops the worker.
func (lw *LeaderWorker) Stop() {
	lw.worker.Stop()
}
