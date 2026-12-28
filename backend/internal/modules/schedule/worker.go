package schedule

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
)

// WorkerConfig contains configuration for the schedule worker
type WorkerConfig struct {
	// CheckInterval is how often to check for due schedules
	CheckInterval time.Duration
	// Enabled indicates whether the worker should run
	Enabled bool
}

// DefaultWorkerConfig returns the default worker configuration
func DefaultWorkerConfig() WorkerConfig {
	return WorkerConfig{
		CheckInterval: 30 * time.Second,
		Enabled:       true,
	}
}

// Worker processes scheduled sessions
type Worker struct {
	manager        Manager
	sessionManager portrepos.SessionManager
	launcher       *sessionuc.LaunchUseCase
	config         WorkerConfig
	logger         *log.Logger
	clock          Clock
	runtimeTimeout time.Duration
	runtimePoll    time.Duration

	// Internal state
	running bool
	stopCh  chan struct{}
	wg      sync.WaitGroup
	mu      sync.Mutex
}

// NewWorker creates a new schedule worker
func NewWorker(manager Manager, sessionManager portrepos.SessionManager, config WorkerConfig, sessionProfileRepo portrepos.SessionProfileRepository) *Worker {
	return &Worker{
		manager:        manager,
		sessionManager: sessionManager,
		launcher:       sessionuc.NewLaunchUseCase(sessionManager).WithSessionProfileRepository(sessionProfileRepo),
		config:         config,
		logger:         log.Default(),
		clock:          realClock{},
		runtimeTimeout: sessionuc.DefaultRuntimeReadinessTimeout,
		runtimePoll:    sessionuc.DefaultRuntimePollInterval,
		stopCh:         make(chan struct{}),
	}
}

// WithSettingsRepository enables personal team-profile opt-in resolution.
func (w *Worker) WithSettingsRepository(repo portrepos.SettingsRepository) *Worker {
	w.launcher.WithSettingsRepository(repo)
	return w
}

// WithRuntime replaces nondeterministic runtime dependencies. It lets tests
// execute a worker tick synchronously with fixed time and identifiers.
func (w *Worker) WithRuntime(clock Clock) *Worker {
	if clock != nil {
		w.clock = clock
	}
	return w
}

// WithRuntimeReadiness replaces runtime wait bounds for controlled tests.
func (w *Worker) WithRuntimeReadiness(timeout, pollInterval time.Duration) *Worker {
	w.runtimeTimeout = timeout
	w.runtimePoll = pollInterval
	return w
}

// Start begins the worker loop
func (w *Worker) Start(ctx context.Context) error {
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return nil
	}
	w.running = true
	w.mu.Unlock()

	w.wg.Add(1)
	go w.run(ctx)

	log.Printf("[SCHEDULE_WORKER] Started with check interval %v", w.config.CheckInterval)
	return nil
}

// Stop gracefully stops the worker
func (w *Worker) Stop() {
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		return
	}
	w.running = false
	w.mu.Unlock()

	close(w.stopCh)
	w.wg.Wait()
	log.Printf("[SCHEDULE_WORKER] Stopped")
}

// run is the main worker loop
func (w *Worker) run(ctx context.Context) {
	defer w.wg.Done()

	ticker := time.NewTicker(w.config.CheckInterval)
	defer ticker.Stop()

	// Run immediately on start
	_, _ = w.ProcessDueSchedules(ctx)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[SCHEDULE_WORKER] Context cancelled, stopping")
			return
		case <-w.stopCh:
			log.Printf("[SCHEDULE_WORKER] Stop signal received")
			return
		case <-ticker.C:
			_, _ = w.ProcessDueSchedules(ctx)
		}
	}
}

// ProcessDueSchedules executes every schedule due at the current time. It is
// exported so the API can own schedule persistence and expose a narrow,
// authenticated processing operation to remote workers.
func (w *Worker) ProcessDueSchedules(ctx context.Context) (int, error) {
	now := w.clock.Now()

	schedules, err := w.manager.ClaimDueSchedules(ctx, now, ExecutionLeaseDuration)
	if err != nil {
		log.Printf("[SCHEDULE_WORKER] Failed to get due schedules: %v", err)
		return 0, err
	}

	if len(schedules) == 0 {
		return 0, nil
	}

	log.Printf("[SCHEDULE_WORKER] Found %d due schedules", len(schedules))

	for _, schedule := range schedules {
		w.executeSchedule(ctx, schedule)
	}
	return len(schedules), nil
}

// processSchedules is kept for package-local callers and tests.
func (w *Worker) processSchedules(ctx context.Context) {
	_, _ = w.ProcessDueSchedules(ctx)
}

// executeSchedule executes a single schedule
func (w *Worker) executeSchedule(ctx context.Context, schedule *Schedule) {
	pending := schedule.PendingExecution
	record := ExecutionRecord{ExecutedAt: w.clock.Now(), Status: "failed"}
	if !pending.AwaitingStart {
		w.applyRuntimeReadiness(ctx, pending.SessionID, &record)
	} else {
		if m, ok := w.manager.(*KubernetesManager); ok {
			teams, err := m.ExecutionTeams(ctx, schedule)
			if err != nil || !m.refs.valid(ctx, schedule, SessionConfig{}, teams) {
				return
			}
			schedule.UserTeams = teams
		}
		if err := w.manager.BeginClaim(ctx, schedule.ID, pending.ExecutionID, pending.SessionID, pending.ExpiresAt.Unix()); err != nil {
			w.logger.Printf("[SCHEDULE_WORKER] Could not start schedule %s: %v", schedule.ID, err)
			return
		}
		launchReq := w.buildLaunchRequest(schedule, pending.SessionID, record.ExecutedAt)
		result, err := w.launcher.Launch(ctx, pending.SessionID, launchReq)
		if err != nil {
			record.Error = err.Error()
		} else {
			record.SessionID = result.SessionID
			record.SessionReused = result.SessionReused
			w.applyRuntimeReadiness(ctx, result.SessionID, &record)
		}
	}
	if err := w.manager.FinalizeClaim(ctx, schedule.ID, pending.ExecutionID, pending.ExpiresAt.Unix(), record); err != nil {
		w.logger.Printf("[SCHEDULE_WORKER] Could not finalize schedule %s: %v", schedule.ID, err)
	}
}

func (w *Worker) applyRuntimeReadiness(ctx context.Context, sessionID string, record *ExecutionRecord) {
	result, err := sessionuc.WaitForRuntimeReadiness(ctx, sessionID, w.runtimeTimeout, w.runtimePoll,
		func(_ context.Context, id string) (entities.Session, error) {
			return w.sessionManager.GetSession(id), nil
		})
	record.SessionID = sessionID
	if err != nil {
		record.Error = err.Error()
		return
	}
	if !result.Ready {
		record.Error = result.Message
		record.Retryable = true
		return
	}
	record.Status = "success"
}

// buildLaunchRequest builds a LaunchRequest from a schedule.
// It uses ResolveTeams to ensure team-level settings are always injected correctly.
func (w *Worker) buildLaunchRequest(schedule *Schedule, sessionID string, executedAt time.Time) sessionuc.LaunchRequest {
	scheduleScope := schedule.GetScope() // Use GetScope() to handle default value

	// /start owns reuse. Non-reusable executions receive a unique time tag,
	// while reusable executions keep a stable tag set.
	tags := schedule.SessionConfig.SessionTags(schedule.ID, schedule.Name, executedAt)

	var initialMessage, githubToken, agentType, model, pool, managerID string
	var slackParams *entities.SlackParams
	var sandbox *entities.SandboxParams
	var docker *entities.DockerParams
	var authProxy *bool
	var initialMessageWaitSecond *int
	var cycleMessage, sessionTTL string
	var cycleMaxCount int
	if schedule.SessionConfig.Params != nil {
		initialMessage = schedule.SessionConfig.Params.Message
		// For team-scoped schedules, do not use the creator's github_token.
		if scheduleScope != entities.ScopeTeam {
			githubToken = schedule.SessionConfig.Params.GithubToken
		}
		agentType = schedule.SessionConfig.Params.AgentType
		model = schedule.SessionConfig.Params.Model
		pool = schedule.SessionConfig.Params.Pool
		managerID = schedule.SessionConfig.Params.ManagerID
		slackParams = schedule.SessionConfig.Params.Slack
		sandbox = schedule.SessionConfig.Params.Sandbox
		docker = schedule.SessionConfig.Params.Docker
		authProxy = schedule.SessionConfig.Params.AuthProxy
		initialMessageWaitSecond = schedule.SessionConfig.Params.InitialMessageWaitSecond
		cycleMessage = schedule.SessionConfig.Params.CycleMessage
		cycleMaxCount = schedule.SessionConfig.Params.CycleMaxCount
		sessionTTL = sessionuc.ResolveSessionTTL(schedule.SessionConfig.Params)
	}

	return sessionuc.LaunchRequest{
		AutonomousLaunch: true,
		UserID:           schedule.UserID,
		Scope:            scheduleScope,
		TeamID:           schedule.TeamID,
		// ResolveTeams centralises the scope-based teams logic so that it cannot
		// accidentally diverge between the worker and the manual-trigger handler.
		Teams:                    sessionuc.ResolveTeams(scheduleScope, schedule.TeamID, schedule.UserTeams),
		Environment:              schedule.SessionConfig.Environment,
		Tags:                     tags,
		InitialMessage:           initialMessage,
		GithubToken:              githubToken,
		AgentType:                agentType,
		Model:                    model,
		Pool:                     pool,
		ManagerID:                managerID,
		SlackParams:              slackParams,
		Sandbox:                  sandbox,
		Docker:                   docker,
		AuthProxy:                authProxy,
		InitialMessageWaitSecond: initialMessageWaitSecond,
		CycleMessage:             cycleMessage,
		CycleMaxCount:            cycleMaxCount,
		SessionTTL:               sessionTTL,
		RepoInfo:                 extractRepositoryInfo(tags, sessionID),
		SessionProfileID:         schedule.SessionConfig.SessionProfileID,
		ReuseMatchTags:           tags,
		ReuseMessage:             schedule.SessionConfig.EffectiveReuseMessage(),
		ReuseSession:             schedule.SessionConfig.ReuseSession,
		DeferReuseToStart:        true,
	}
}
