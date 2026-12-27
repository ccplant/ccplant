package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/controlapi"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionttlworker"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"k8s.io/client-go/kubernetes/fake"
)

var workerConfigPath string
var workerVerbose bool

var WorkerCmd = &cobra.Command{Use: "worker", Short: "Start AgentAPI background workers", Args: cobra.NoArgs, RunE: runWorkers}

func init() {
	WorkerCmd.Flags().StringVarP(&workerConfigPath, "config", "c", "config.json", "Configuration file path")
	WorkerCmd.Flags().BoolVarP(&workerVerbose, "verbose", "v", false, "Enable verbose logging")
}

func runWorkers(_ *cobra.Command, _ []string) error {
	shutdownTelemetry, err := telemetry.Setup(context.Background())
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTelemetry(shutdownCtx)
	}()

	cfg, err := loadRuntimeConfig(workerConfigPath)
	if err != nil {
		return err
	}
	if workerVerbose {
		log.SetFlags(log.LstdFlags | log.Lshortfile)
	}
	controlURL := cfg.Worker.ControlAPIURL
	if controlURL == "" {
		// Keep config-file compatibility while charts migrate to worker.controlApi.
		// The credential is intentionally not inherited: a provisioner credential
		// must never grant worker-control access.
		controlURL = cfg.KubernetesSession.ProvisionerProxyURL
	}
	if controlURL == "" || cfg.Worker.ControlAPIToken == "" {
		return errors.New("worker control API URL and worker control token are required")
	}
	cfg.Worker.ControlAPIURL = controlURL
	if cfg.Worker.SessionAPIURL == "" {
		cfg.Worker.SessionAPIURL = controlURL
	}
	runtimeNamespace := resolveKubernetesNamespace(cfg.ScheduleWorker.Namespace, cfg.KubernetesSession.Namespace)
	remote := controlapi.NewSessionManager(controlURL, cfg.Worker.ControlAPIToken).
		WithExecutionTokenSigningKey(cfg.Worker.ExecutionTokenSigningKey).
		WithSessionAPIURL(cfg.Worker.SessionAPIURL)
	slackRepo := controlapi.NewSlackBotRepository(remote)
	if cfg.Worker.SlackAPIToken != "" {
		if err := configureWorkerSlackCredential(cfg); err != nil {
			return err
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	const minRetry = 5 * time.Second
	const maxRetry = 40 * time.Second
	retry := minRetry
	for ctx.Err() == nil {
		// A new cycle first checks the API, then runs until its monitor fails.
		started, err := runWorkerCycle(ctx, cfg, runtimeNamespace, remote, slackRepo)
		if ctx.Err() != nil {
			return nil
		}
		if permanentWorkerControlError(err) {
			return err
		}
		if started {
			retry = minRetry
		}
		wait := retry + rand.N(retry/2)
		log.Printf("[WORKER_CONTROL] Workers paused; checking API again in %s: %v", wait.Round(time.Millisecond), err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		retry = min(2*retry, maxRetry)
	}
	return nil
}

func runWorkerCycle(ctx context.Context, cfg *config.Config, runtimeNamespace string, remote *controlapi.SessionManager, slackRepo *controlapi.SlackBotRepository) (bool, error) {
	if err := checkWorkerControlAPI(ctx, slackRepo); err != nil {
		return false, fmt.Errorf("worker control API startup check failed: %w", err)
	}
	var slackManager *slackbot.SlackSocketManager
	var deliveryWorker *slackbot.DeliveryWorker
	if cfg.Worker.SlackAPIToken != "" {
		var err error
		slackManager, deliveryWorker, err = newIntegratedSlackManager(ctx, cfg, runtimeNamespace)
		if err != nil {
			return false, err
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	controlFailure := monitorWorkerControlAPI(ctx, slackRepo, 30*time.Second, 4)
	var workers sync.WaitGroup
	var scheduleWorker *remoteScheduleWorker
	var ttlWorker *sessionttlworker.LeaderWorker
	if slackManager != nil {
		workers.Add(1)
		go func() {
			defer workers.Done()
			slackManager.Run(ctx)
		}()
	}
	if deliveryWorker != nil {
		workers.Add(1)
		go func() {
			defer workers.Done()
			deliveryWorker.Run(ctx)
		}()
	}
	if cfg.ScheduleWorker.Enabled {
		scheduleWorker = newRemoteScheduleWorker(cfg, remote, remote, runtimeNamespace)
		workers.Add(1)
		go func() {
			defer workers.Done()
			scheduleWorker.Run(ctx)
		}()
	}
	ttlWorker = newRemoteSessionTTLWorker(cfg, remote, remote, runtimeNamespace)
	workers.Add(1)
	go func() {
		defer workers.Done()
		ttlWorker.Run(ctx)
	}()
	workers.Add(1)
	go func() {
		defer workers.Done()
		runGitHubBrokerCleanup(ctx, remote, time.Hour)
	}()
	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-controlFailure:
	}
	cancel()
	if scheduleWorker != nil {
		scheduleWorker.Stop()
	}
	ttlWorker.Stop()
	workers.Wait()
	return true, runErr
}

func runGitHubBrokerCleanup(ctx context.Context, remote *controlapi.SessionManager, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := remote.CleanupGitHubBrokerLeases(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[GITHUB_BROKER] Cleanup API failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func newIntegratedSlackManager(ctx context.Context, cfg *config.Config, runtimeNamespace string) (*slackbot.SlackSocketManager, *slackbot.DeliveryWorker, error) {
	slackRemote := controlapi.NewSessionManager(cfg.Worker.ControlAPIURL, cfg.Worker.SlackAPIToken).
		WithControlPath("/internal/slack-worker").
		WithExecutionTokenSigningKey(cfg.Worker.ExecutionTokenSigningKey).
		WithSessionAPIURL(cfg.Worker.SessionAPIURL)
	slackRepo := controlapi.NewSlackBotRepository(slackRemote)
	if err := checkWorkerControlAPI(ctx, slackRepo); err != nil {
		return nil, nil, fmt.Errorf("Slack worker API startup check failed: %w", err)
	}
	manager, worker := newRemoteSlackSocketManager(cfg, runtimeNamespace, slackRemote, slackRepo, slackRemote)
	return manager, worker, nil
}

func checkWorkerControlAPI(ctx context.Context, repo *controlapi.SlackBotRepository) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := repo.ListAll(ctx)
	return err
}

func permanentWorkerControlError(err error) bool {
	var statusErr *controlapi.HTTPStatusError
	return errors.As(err, &statusErr) && (statusErr.StatusCode == http.StatusUnauthorized ||
		statusErr.StatusCode == http.StatusForbidden || statusErr.StatusCode == http.StatusNotFound)
}

func monitorWorkerControlAPI(ctx context.Context, repo *controlapi.SlackBotRepository, interval time.Duration, maxTransientFailures int) <-chan error {
	failed := make(chan error, 1)
	go func() {
		defer close(failed)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		consecutiveFailures := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := checkWorkerControlAPI(ctx, repo)
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					consecutiveFailures = 0
					continue
				}
				if permanentWorkerControlError(err) {
					failed <- fmt.Errorf("worker control API permanent failure: %w", err)
					return
				}
				consecutiveFailures++
				log.Printf("[WORKER_CONTROL] API check failed (%d/%d): %v", consecutiveFailures, maxTransientFailures, err)
				if consecutiveFailures >= maxTransientFailures {
					failed <- fmt.Errorf("worker control API unavailable after %d consecutive checks: %w", consecutiveFailures, err)
					return
				}
			}
		}
	}()
	return failed
}

const workerDefaultSlackSecretName = "agentapi-worker-slack-default"

func configureWorkerSlackCredential(cfg *config.Config) error {
	if cfg.Slack.AppToken == "" && cfg.Slack.BotToken == "" {
		return nil
	}
	if cfg.Slack.AppToken == "" || cfg.Slack.BotToken == "" {
		return errors.New("worker Slack Socket Mode requires both app and bot tokens")
	}

	cfg.Slack.AppTokenSecretName = workerDefaultSlackSecretName
	cfg.Slack.AppTokenSecretKey = "app-token"
	cfg.KubernetesSession.SlackBotTokenSecretName = workerDefaultSlackSecretName
	cfg.KubernetesSession.SlackBotTokenSecretKey = "bot-token"
	return nil
}

func newRemoteSlackSocketManager(cfg *config.Config, runtimeNamespace string, remote *controlapi.SessionManager, repo *controlapi.SlackBotRepository, leaseClient schedule.LeaseClient) (*slackbot.SlackSocketManager, *slackbot.DeliveryWorker) {
	resolver := slackbot.NewSlackChannelResolver(fake.NewSimpleClientset(), "worker").WithoutPersistentCache()
	eventClient := &workerSlackEventClient{SlackChannelResolver: resolver, repo: repo, defaultAppToken: cfg.Slack.AppToken, defaultBotToken: cfg.Slack.BotToken}
	handler := slackbot.NewSlackBotEventHandler(repo, remote, cfg.KubernetesSession.SlackBotTokenSecretName, cfg.KubernetesSession.SlackBotTokenSecretKey, eventClient, cfg.Webhook.BaseURL, cfg.Slack.DryRun, nil)
	handler.WithSlackHomeControl(remote)
	handler.WithDeliveryOutbox(remote)
	handler.WithSessionRelay(slackbot.NewWorkerRelay(cfg.Worker.ControlAPIURL, cfg.Worker.SlackAPIToken, eventClient).WithDeliveryOutbox(remote))
	appSecret := cfg.Slack.AppTokenSecretName
	if appSecret == "" {
		appSecret = cfg.KubernetesSession.SlackBotTokenSecretName
	}
	appKey := cfg.Slack.AppTokenSecretKey
	if appKey == "" {
		appKey = "app-token"
	}
	election := workerElection(cfg.ScheduleWorker.LeaseDuration, cfg.ScheduleWorker.RenewDeadline, cfg.ScheduleWorker.RetryPeriod, "", runtimeNamespace)
	manager := slackbot.NewSlackSocketManager(fake.NewSimpleClientset(), runtimeNamespace, repo, handler, resolver, slackbot.SlackSocketManagerConfig{DefaultAppToken: cfg.Slack.AppToken, DefaultBotToken: cfg.Slack.BotToken, DefaultAppTokenSecretName: appSecret, DefaultAppTokenSecretKey: appKey, DefaultBotTokenSecretName: cfg.KubernetesSession.SlackBotTokenSecretName, DefaultBotTokenSecretKey: cfg.KubernetesSession.SlackBotTokenSecretKey, LeaderElectionConfig: election, LeaderElectionClient: leaseClient, ManagedWorkspaceReporter: remote})
	hostname, _ := os.Hostname()
	owner := fmt.Sprintf("%s-%d", hostname, os.Getpid())
	return manager, slackbot.NewDeliveryWorker(remote, eventClient, owner)
}

type workerSlackEventClient struct {
	*slackbot.SlackChannelResolver
	repo                             *controlapi.SlackBotRepository
	defaultAppToken, defaultBotToken string
}

func (c *workerSlackEventClient) DeliveryBotToken(ctx context.Context, botID string) (string, error) {
	if botID == "default" || strings.HasPrefix(botID, "slack-home:") {
		return c.defaultDeliveryBotToken()
	}
	bot, err := c.repo.Get(ctx, botID)
	if err != nil {
		return "", err
	}
	if bot.SettingsSecretID() == "" && bot.BotTokenSecretName() == "" {
		return c.defaultDeliveryBotToken()
	}
	_, token, err := c.repo.Credentials(ctx, bot.ID())
	return token, err
}

func (c *workerSlackEventClient) defaultDeliveryBotToken() (string, error) {
	if c.defaultBotToken == "" {
		return "", fmt.Errorf("default Slack credential is unavailable")
	}
	return c.defaultBotToken, nil
}

func (c *workerSlackEventClient) GetBotToken(ctx context.Context, secretName, secretKey string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if secretName == workerDefaultSlackSecretName {
		switch secretKey {
		case "app-token":
			return c.defaultAppToken, nil
		case "bot-token":
			return c.defaultBotToken, nil
		}
	}
	if secretName == "" || slackbot.IsWorkerSecret(secretName) {
		return "", fmt.Errorf("invalid worker credential reference")
	}
	bots, err := c.repo.ListAll(ctx)
	if err != nil {
		return "", err
	}
	for _, bot := range bots {
		if bot.Status() == entities.SlackBotStatusActive && bot.SettingsSecretID() == "" && bot.BotTokenSecretName() == secretName {
			return c.credentialKey(ctx, bot.ID(), secretKey, bot.AppTokenSecretKey(), bot.BotTokenSecretKey())
		}
	}
	return "", fmt.Errorf("Slack credential not found")
}

func (c *workerSlackEventClient) credentialKey(ctx context.Context, id, key, appKey, botKey string) (string, error) {
	if key == "" || appKey == botKey || (key != appKey && key != botKey) {
		return "", fmt.Errorf("invalid Slack credential key")
	}
	app, bot, err := c.repo.Credentials(ctx, id)
	if key == appKey {
		return app, err
	}
	return bot, err
}

func (c *workerSlackEventClient) GetSettingsSecretValue(ctx context.Context, owner string, secretID, key string) (string, error) {
	if owner == "" || secretID == "" {
		return "", fmt.Errorf("missing Slack credential owner or reference")
	}
	bots, err := c.repo.ListAll(ctx)
	if err != nil {
		return "", err
	}
	for _, bot := range bots {
		matches := bot.Scope() == entities.ScopeUser && bot.UserID() == owner && bot.TeamID() == "" || bot.Scope() == entities.ScopeTeam && bot.TeamID() == owner
		if matches && bot.Status() == entities.SlackBotStatusActive && bot.SettingsSecretID() == secretID {
			return c.credentialKey(ctx, bot.ID(), key, bot.SettingsAppTokenKey(), bot.SettingsBotTokenKey())
		}
	}
	return "", fmt.Errorf("Slack credential not found")
}

type remoteScheduleWorker struct {
	client         *controlapi.SessionManager
	sessionAPIURL  string
	elector        *schedule.LeaderElector
	interval       time.Duration
	runtimeTimeout time.Duration
	runtimePoll    time.Duration
}

func newRemoteScheduleWorker(cfg *config.Config, remote *controlapi.SessionManager, leaseClient schedule.LeaseClient, namespace string) *remoteScheduleWorker {
	interval, _ := time.ParseDuration(cfg.ScheduleWorker.CheckInterval)
	if interval <= 0 {
		interval = 30 * time.Second
	}
	election := workerElection(cfg.ScheduleWorker.LeaseDuration, cfg.ScheduleWorker.RenewDeadline, cfg.ScheduleWorker.RetryPeriod, schedule.ScheduleWorkerLeaseName, namespace)
	return &remoteScheduleWorker{
		client: remote, sessionAPIURL: cfg.Worker.SessionAPIURL,
		elector: schedule.NewLeaderElector(leaseClient, election), interval: interval,
		runtimeTimeout: sessionuc.DefaultRuntimeReadinessTimeout,
		runtimePoll:    sessionuc.DefaultRuntimePollInterval,
	}
}

func (w *remoteScheduleWorker) Run(ctx context.Context) {
	w.elector.Run(ctx, func(leaderCtx context.Context) {
		log.Printf("[SCHEDULE_WORKER] Started API polling with check interval %v", w.interval)
		w.process(leaderCtx)
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()
		for {
			select {
			case <-leaderCtx.Done():
				return
			case <-ticker.C:
				w.process(leaderCtx)
			}
		}
	}, nil)
}

func (w *remoteScheduleWorker) process(ctx context.Context) {
	telemetry.OperationVoid(ctx, "cmd.remoteScheduleWorker.process", w.processOnce)
}

func (w *remoteScheduleWorker) processOnce(ctx context.Context) {
	jobs, err := w.client.ClaimDueSchedules(ctx)
	if err != nil {
		log.Printf("[SCHEDULE_WORKER] Claim API failed: %v", err)
		return
	}
	sem := make(chan struct{}, 8)
	var group sync.WaitGroup
	for _, job := range jobs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			group.Wait()
			return
		}
		group.Add(1)
		go func() {
			defer group.Done()
			defer func() { <-sem }()
			w.processJob(ctx, job)
		}()
	}
	group.Wait()
}

func (w *remoteScheduleWorker) processJob(ctx context.Context, job controlapi.ScheduleJob) {
	var sessionID string
	var sessionReused bool
	var retryable bool
	var createErr error
	for attempt := 1; attempt <= 3; attempt++ {
		sessionID, sessionReused, createErr = w.client.StartScheduledSession(ctx, w.sessionAPIURL, job)
		if createErr == nil {
			break
		}
		if attempt < 3 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
	}
	if createErr == nil {
		readiness, waitErr := sessionuc.WaitForRuntimeReadiness(ctx, sessionID, w.runtimeTimeout, w.runtimePoll, w.client.GetSessionContext)
		switch {
		case waitErr != nil:
			createErr = waitErr
		case !readiness.Ready:
			createErr = errors.New(readiness.Message)
			retryable = true
		}
	}
	status, message := "success", ""
	if createErr != nil {
		status, message = "failed", createErr.Error()
	}
	if err := w.client.FinalizeSchedule(ctx, job, status, sessionID, message, sessionReused, retryable); err != nil {
		log.Printf("[SCHEDULE_WORKER] Finalize failed for %s: %v", job.ScheduleID, err)
		return
	}
	log.Printf("[SCHEDULE_WORKER] schedule=%s execution=%s status=%s session=%s reused=%t", job.ScheduleID, job.ExecutionID, status, sessionID, sessionReused)
}

func (w *remoteScheduleWorker) Stop() {}

func newRemoteSessionTTLWorker(cfg *config.Config, remote *controlapi.SessionManager, leaseClient schedule.LeaseClient, namespace string) *sessionttlworker.LeaderWorker {
	triggerInterval, _ := time.ParseDuration(cfg.SessionTTLWorker.TriggerInterval)
	election := workerElection(cfg.SessionTTLWorker.LeaseDuration, cfg.SessionTTLWorker.RenewDeadline, cfg.SessionTTLWorker.RetryPeriod, schedule.SessionTTLWorkerLeaseName, namespace)
	return sessionttlworker.NewLeaderWorker(remote, leaseClient, sessionttlworker.Config{TriggerInterval: triggerInterval, DryRun: cfg.SessionTTLWorker.DryRun}, election)
}

func workerElection(lease, renew, retry, name, namespace string) schedule.LeaderElectionConfig {
	l, _ := time.ParseDuration(lease)
	r, _ := time.ParseDuration(renew)
	p, _ := time.ParseDuration(retry)
	if l <= 0 {
		l = 9 * time.Minute
	}
	if r <= 0 {
		r = 6 * time.Minute
	}
	if p <= 0 {
		p = time.Minute
	}
	return schedule.LeaderElectionConfig{LeaseDuration: l, RenewDeadline: r, RetryPeriod: p, LeaseName: name, Namespace: namespace}
}

func loadRuntimeConfig(path string) (*config.Config, error) {
	cfg, err := config.LoadConfig(path)
	if err == nil {
		return cfg, nil
	}
	log.Printf("Failed to load config from %s, trying environment: %v", path, err)
	return config.LoadConfig("")
}
