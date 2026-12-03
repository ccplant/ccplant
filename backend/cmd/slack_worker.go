package cmd

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/controlapi"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

var slackWorkerConfigPath string
var slackWorkerVerbose bool

var SlackWorkerCmd = &cobra.Command{Use: "slack-worker", Short: "Start the restricted Slack socket and relay worker", Args: cobra.NoArgs, RunE: runSlackWorker}

func init() {
	SlackWorkerCmd.Flags().StringVarP(&slackWorkerConfigPath, "config", "c", "config.json", "Configuration file path")
	SlackWorkerCmd.Flags().BoolVarP(&slackWorkerVerbose, "verbose", "v", false, "Enable verbose logging")
}

func runSlackWorker(_ *cobra.Command, _ []string) error {
	shutdownTelemetry, err := telemetry.Setup(context.Background())
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTelemetry(ctx)
	}()
	cfg, err := loadRuntimeConfig(slackWorkerConfigPath)
	if err != nil {
		return err
	}
	if slackWorkerVerbose {
		log.SetFlags(log.LstdFlags | log.Lshortfile)
	}
	controlURL := cfg.Worker.ControlAPIURL
	if controlURL == "" {
		controlURL = cfg.KubernetesSession.ProvisionerProxyURL
	}
	if controlURL == "" || cfg.Worker.SlackAPIToken == "" {
		return errors.New("slack worker API URL and Slack worker token are required")
	}
	cfg.Worker.ControlAPIURL = controlURL
	if cfg.Worker.SessionAPIURL == "" {
		cfg.Worker.SessionAPIURL = controlURL
	}
	if err := configureWorkerSlackCredential(cfg); err != nil {
		return err
	}
	remote := controlapi.NewSessionManager(controlURL, cfg.Worker.SlackAPIToken).
		WithControlPath("/internal/slack-worker").
		WithSessionAPIURL(cfg.Worker.SessionAPIURL)
	repo := controlapi.NewSlackBotRepository(remote)
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 15*time.Second)
	_, err = repo.ListAll(startupCtx)
	cancelStartup()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	namespace := resolveKubernetesNamespace(cfg.ScheduleWorker.Namespace, cfg.KubernetesSession.Namespace)
	newRemoteSlackSocketManager(cfg, namespace, remote, repo, remote).Run(ctx)
	return nil
}
