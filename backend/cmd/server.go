package cmd

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/takutakahashi/agentapi-proxy/internal/app"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/controlapi"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	mcpiface "github.com/takutakahashi/agentapi-proxy/internal/interfaces/mcp"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/webhook"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/heartbeat"
	prommetrics "github.com/takutakahashi/agentapi-proxy/pkg/metrics"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

var (
	port        string
	cfg         string
	verbose     bool
	metricsPort int
)

var ServerCmd = &cobra.Command{
	Use:   "server",
	Short: "Start the AgentAPI Proxy Server",
	Long:  "Start the reverse proxy server for AgentAPI that routes requests based on configuration",
	Run:   runProxy,
}

func resolveKubernetesNamespace(candidates ...string) string {
	return config.ResolveKubernetesNamespace(candidates...)
}

func resolvePersistenceNamespace(configData *config.Config) string {
	if configData != nil {
		if namespace := strings.TrimSpace(configData.KVStore.Namespace); namespace != "" {
			return namespace
		}
	}
	if namespace := strings.TrimSpace(os.Getenv("POD_NAMESPACE")); namespace != "" {
		return namespace
	}
	return "default"
}

func init() {
	ServerCmd.Flags().StringVarP(&port, "port", "p", "8080", "Port to listen on")
	ServerCmd.Flags().StringVarP(&cfg, "config", "c", "config.json", "Configuration file path")
	ServerCmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Enable verbose logging")
	ServerCmd.Flags().IntVar(&metricsPort, "metrics-port", 0, "Prometheus metrics port (disabled when 0)")

	// Bind flags to viper
	if err := viper.BindPFlag("port", ServerCmd.Flags().Lookup("port")); err != nil {
		log.Printf("Failed to bind port flag: %v", err)
	}
	if err := viper.BindPFlag("config", ServerCmd.Flags().Lookup("config")); err != nil {
		log.Printf("Failed to bind config flag: %v", err)
	}
	if err := viper.BindPFlag("verbose", ServerCmd.Flags().Lookup("verbose")); err != nil {
		log.Printf("Failed to bind verbose flag: %v", err)
	}
}

func runProxy(cmd *cobra.Command, args []string) {
	// Register shutdown handling before initialization so an early SIGTERM is
	// never delivered with the default (process-terminating) behavior.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(quit)

	shutdownTelemetry, err := telemetry.Setup(context.Background())
	if err != nil {
		log.Printf("[OTEL] OpenTelemetry initialization failed; continuing without export: %v", err)
		shutdownTelemetry = func(context.Context) error { return nil }
	} else if telemetry.Enabled() {
		log.Printf("[OTEL] OpenTelemetry OTLP trace and metric export enabled")
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := shutdownTelemetry(ctx); err != nil {
			log.Printf("[OTEL] OpenTelemetry shutdown failed: %v", err)
		}
	}()

	if verbose {
		log.SetFlags(log.LstdFlags | log.Lshortfile)
	}

	configData, err := config.LoadConfig(cfg)
	if err != nil {
		log.Printf("Failed to load config from %s, trying to load from environment variables: %v", cfg, err)
		// Try to load configuration from environment variables
		var envErr error
		configData, envErr = config.LoadConfig("")
		if envErr != nil {
			log.Printf("Failed to load config from environment variables, using defaults: %v", envErr)
			configData = config.DefaultConfig()
		}
	}
	if err := validateServerRedis(configData); err != nil {
		log.Fatal(err)
	}

	proxyServer := app.NewServer(configData, verbose)
	// From this point onward every subsystem is initialized from the effective
	// runtime snapshot (startup config overlaid with the latest versioned KV
	// settings), rather than from the raw Helm/environment layer.
	configData = proxyServer.GetConfig()
	serverCtx, cancelServer := context.WithCancel(context.Background())
	defer cancelServer()
	startMetricsServer(serverCtx, metricsPort, heartbeat.LastAccepted, heartbeat.LastFullSync, prommetrics.NewStatusCollector(
		"agentapi_sessions",
		"Current number of AgentAPI sessions by status.",
		[]string{"creating", "starting", "running", "active", "stable", "suspending", "suspended", "resuming", "restoring", "unhealthy", "stopped", "error", "timeout", "unknown"},
		func(context.Context) (map[string]int, error) {
			counts := make(map[string]int)
			for _, session := range proxyServer.GetSessionManager().ListSessions(entities.SessionFilter{}) {
				counts[session.Status()]++
			}
			return counts, nil
		},
	))

	// Load named tokens before accepting requests.
	if err := proxyServer.InitAPITokens(context.Background()); err != nil {
		log.Fatalf("[SERVER] API token initialization failed, refusing to serve: %v", err)
	}

	// Keep named-token revocation eventually consistent across replicas.
	// Local revocation is immediate; other replicas drop a deleted token on
	// the next reconciliation pass. Legacy static API keys are
	// unaffected.
	proxyServer.StartAPITokenReconciler(serverCtx, 30*time.Second)
	proxyServer.StartSessionCountWorker(serverCtx)
	// Finalize routes whose owning manager/runner is gone so lost lifecycle
	// events can never leave undeletable stale sessions behind.
	proxyServer.StartSessionRouteReconciler(serverCtx)

	// Start session monitoring after proxy is initialized
	proxyServer.StartMonitoring()

	// Register schedule handlers (independent of worker status, but requires Kubernetes mode)
	registerScheduleHandlers(proxyServer)

	// Register webhook handlers (requires Kubernetes mode)
	registerWebhookHandlers(configData, proxyServer)

	// Register SlackBot handlers (requires Kubernetes mode)
	registerSlackBotHandlers(configData, proxyServer)

	// Register MCP handler
	registerMCPHandler(proxyServer, port)

	startPprofServer(serverCtx, port, metricsPort)

	// Start server in a goroutine
	go func(listenPort string) {
		log.Printf("Starting agentapi-proxy on port %s", listenPort)
		if err := proxyServer.GetEcho().Start(":" + listenPort); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed to start: %v", err)
		}
	}(port)

	// Wait for interrupt signal to gracefully shutdown the server
	<-quit

	log.Println("Shutdown signal received, shutting down gracefully...")
	cancelServer()

	// Create a context with timeout for shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Shutdown the proxy and all sessions
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- proxyServer.Shutdown(25 * time.Second)
	}()

	// Shutdown the HTTP server
	serverShutdownDone := make(chan error, 1)
	go func() {
		serverShutdownDone <- proxyServer.GetEcho().Shutdown(ctx)
	}()

	// Wait for both shutdowns to complete
	var proxyErr, serverErr error
	for i := 0; i < 2; i++ {
		select {
		case err := <-shutdownDone:
			proxyErr = err
		case err := <-serverShutdownDone:
			serverErr = err
		case <-ctx.Done():
			log.Printf("Shutdown timeout reached")
			return
		}
	}

	if proxyErr != nil {
		log.Printf("Proxy shutdown error: %v", proxyErr)
	}
	if serverErr != nil {
		log.Printf("Server shutdown error: %v", serverErr)
	}

	log.Printf("Server shutdown complete")
}

func validateServerRedis(cfg *config.Config) error {
	if cfg == nil || strings.TrimSpace(cfg.Redis.Addr) == "" {
		return errors.New("Redis is required; configure redis.addr or AGENTAPI_REDIS_ADDR")
	}
	return nil
}

// newTriggerSessionManager routes API-side triggers through the same /start
// endpoint as workers, so pool selection and provisioning remain API-owned.
func newTriggerSessionManager(cfg *config.Config) *controlapi.SessionManager {
	localURL := "http://127.0.0.1:" + port
	apiURL := cfg.Worker.SessionAPIURL
	if apiURL == "" {
		apiURL = localURL
	}
	return controlapi.NewSessionManager(localURL, cfg.Worker.ControlAPIToken).
		WithExecutionTokenSigningKey(cfg.Worker.ExecutionTokenSigningKey).
		WithSessionAPIURL(apiURL)
}

func newSlackTriggerSessionManager(cfg *config.Config) *controlapi.SessionManager {
	localURL := "http://127.0.0.1:" + port
	apiURL := cfg.Worker.SessionAPIURL
	if apiURL == "" {
		apiURL = localURL
	}
	return controlapi.NewSessionManager(localURL, cfg.Worker.SlackAPIToken).
		WithControlPath("/internal/slack-worker").
		WithExecutionTokenSigningKey(cfg.Worker.ExecutionTokenSigningKey).
		WithSessionAPIURL(apiURL)
}

// registerScheduleHandlers registers schedule REST API handlers
func registerScheduleHandlers(proxyServer *app.Server) {
	log.Printf("[SCHEDULE_HANDLERS] Registering schedule handlers...")

	// Use the API-owned manager shared with the worker-control endpoint.
	scheduleManager := proxyServer.GetScheduleManager()

	// Create and register schedule handlers
	scheduleHandlers := schedule.NewHandlers(scheduleManager, newTriggerSessionManager(proxyServer.GetConfig()), proxyServer.GetSessionProfileRepository()).
		WithSettingsRepository(proxyServer.GetSettingsRepository())
	proxyServer.AddCustomHandler(scheduleHandlers)

	log.Printf("[SCHEDULE_HANDLERS] Schedule handlers registered successfully")
}

// registerWebhookHandlers registers webhook REST API handlers
func registerWebhookHandlers(configData *config.Config, proxyServer *app.Server) {
	log.Printf("[WEBHOOK_HANDLERS] Registering webhook handlers...")

	// Webhooks are persisted through the application KV store, so their logical
	// namespace must not depend on a mounted Kubernetes ServiceAccount token.
	namespace := resolvePersistenceNamespace(configData)

	// Create webhook repository (clean architecture)
	webhookRepo := repositories.NewKubernetesWebhookRepository(proxyServer.GetPersistenceClient(), namespace)

	// Set default GitHub Enterprise host if configured
	if configData.Webhook.GitHubEnterpriseHost != "" {
		webhookRepo.SetDefaultGitHubEnterpriseHost(configData.Webhook.GitHubEnterpriseHost)
		log.Printf("[WEBHOOK_HANDLERS] Default GitHub Enterprise host configured: %s", configData.Webhook.GitHubEnterpriseHost)
	}

	// Create and register webhook handlers with baseURL from config
	webhookHandlers := webhook.NewHandlers(webhookRepo, newTriggerSessionManager(configData), configData.Webhook.BaseURL, proxyServer.GetSessionProfileRepository()).
		WithReferences(proxyServer.GetScheduleManager()).
		WithSettingsRepository(proxyServer.GetSettingsRepository()).
		WithGitHubApplicationUserResolver(proxyServer)
	proxyServer.AddCustomHandler(webhookHandlers)

	if configData.Webhook.BaseURL != "" {
		log.Printf("[WEBHOOK_HANDLERS] Webhook base URL configured: %s", configData.Webhook.BaseURL)
	} else {
		log.Printf("[WEBHOOK_HANDLERS] Webhook base URL not configured, will auto-detect from request headers")
	}
	log.Printf("[WEBHOOK_HANDLERS] Webhook handlers registered successfully")
}

// registerSlackBotHandlers registers SlackBot management REST API handlers
func registerSlackBotHandlers(configData *config.Config, proxyServer *app.Server) {
	log.Printf("[SLACKBOT_HANDLERS] Registering slackbot handlers...")

	// SlackBots are persisted through the application KV store, so their logical
	// namespace must not depend on a mounted Kubernetes ServiceAccount token.
	namespace := resolvePersistenceNamespace(configData)

	// Create SlackBot repository
	slackbotRepo := repositories.NewKubernetesSlackBotRepository(proxyServer.GetPersistenceClient(), namespace)

	// Create and register SlackBot management handlers (no event reception - handled by Socket Mode)
	slackbotHandlers := slackbot.NewHandlers(slackbotRepo, proxyServer.GetSessionRouteRepository(), proxyServer.GetScheduleManager(), slackbot.Connection{Name: configData.KubernetesSession.SlackBotTokenSecretName, Key: configData.KubernetesSession.SlackBotTokenSecretKey}, newSlackTriggerSessionManager(configData), proxyServer.GetSessionProfileRepository(), proxyServer.GetSettingsRepository())
	proxyServer.AddCustomHandler(slackbotHandlers)

	log.Printf("[SLACKBOT_HANDLERS] SlackBot management handlers registered successfully")
}

// registerMCPHandler registers MCP HTTP handler
func registerMCPHandler(proxyServer *app.Server, port string) {
	log.Printf("[MCP_HANDLER] Registering MCP handler...")

	// Create and register MCP handler with server dependencies
	mcpHandler := mcpiface.NewMCPHandler(proxyServer)
	proxyServer.AddCustomHandler(mcpHandler)

	log.Printf("[MCP_HANDLER] MCP handler registered successfully at /mcp")
}
