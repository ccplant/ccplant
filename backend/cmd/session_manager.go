package cmd

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/app"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	prommetrics "github.com/takutakahashi/agentapi-proxy/pkg/metrics"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

var (
	sessionManagerPort        string
	sessionManagerConfigPath  string
	sessionManagerVerbose     bool
	sessionManagerMetricsPort int
)

// SessionManagerCmd runs only the session-manager API and its upstream control loops.
var SessionManagerCmd = &cobra.Command{
	Use:   "session-manager",
	Short: "Start the AgentAPI session manager",
	Args:  cobra.NoArgs,
	RunE:  runSessionManager,
}

func init() {
	SessionManagerCmd.AddCommand(newSessionManagerInstallCommand())
	SessionManagerCmd.AddCommand(newSessionManagerValuesCommand())
	SessionManagerCmd.Flags().StringVarP(&sessionManagerPort, "port", "p", "8080", "Port to listen on")
	SessionManagerCmd.Flags().StringVarP(&sessionManagerConfigPath, "config", "c", "config.json", "Configuration file path")
	SessionManagerCmd.Flags().BoolVarP(&sessionManagerVerbose, "verbose", "v", false, "Enable verbose logging")
	SessionManagerCmd.Flags().IntVar(&sessionManagerMetricsPort, "metrics-port", 0, "Prometheus metrics port (disabled when 0)")
}

func runSessionManager(_ *cobra.Command, _ []string) error {
	shutdownTelemetry, err := telemetry.Setup(context.Background())
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTelemetry(shutdownCtx)
	}()

	cfg, err := loadRuntimeConfig(sessionManagerConfigPath)
	if err != nil {
		return err
	}
	setSessionManagerCurrentVersion(cfg)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	runtime, err := app.NewSessionManagerRuntime(ctx, cfg, sessionManagerVerbose)
	if err != nil {
		return err
	}
	startMetricsServer(ctx, sessionManagerMetricsPort, prommetrics.NewStatusCollector(
		"agentapi_session_manager_runners",
		"Current number of session-manager runners by status.",
		[]string{"idle", "running", "offline"},
		runtime.Manager().RunnerStatusCounts,
	), prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "agentapi_session_manager_heartbeat_last_progress_timestamp_seconds",
		Help: "Unix timestamp of the last heartbeat loop progress on this replica, or zero before leadership.",
	}, runtime.HeartbeatLastProgressTimestamp))
	go func() {
		if err := runtime.Echo().Start(":" + sessionManagerPort); err != nil && err != http.ErrServerClosed {
			log.Printf("Session manager failed: %v", err)
			cancel()
		}
	}()
	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()
	if err := runtime.Echo().Shutdown(shutdownCtx); err != nil {
		return err
	}
	return runtime.Shutdown(25 * time.Second)
}

func setSessionManagerCurrentVersion(cfg *config.Config) {
	if cfg != nil && cfg.SessionManager.CurrentVersion == "" {
		cfg.SessionManager.CurrentVersion = buildinfo.Version
	}
}
