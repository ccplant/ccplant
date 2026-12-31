package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/pkg/provisioner"
	"github.com/takutakahashi/agentapi-proxy/pkg/proxybinary"
)

// AgentProvisionerCmd is the "agent-provisioner" sub-command.
// It starts a local HTTP server (default :9001) for probes/status and pulls
// provision requests from the proxy internal API. The provisioner then:
//
//  1. Runs the full setup sequence (write-pem, clone-repo, compile, sync-extra)
//  2. Starts agentapi (or an ACP bridge) as a subprocess
//  3. Waits for agentapi to become ready
//  4. Sends the initial message (if any)
//
// On Pod restart, if --settings-file already exists (mounted from the K8s
// Secret), provisioning is triggered automatically as Pod restart recovery.
var AgentProvisionerCmd = &cobra.Command{
	Use:   "agent-provisioner",
	Short: "Pull-based provisioner for session Pods",
	Long: `Starts the session Pod provisioner.

Endpoints:
  GET  /livez     – liveness probe (always 200)
  GET  /healthz   – readiness probe (200 after startup prefetch)
  GET  /status    – current provisioning state as JSON

Provision requests are pulled from the proxy internal provisioner API.`,
	RunE: runAgentProvisioner,
}

func init() {
	AgentProvisionerCmd.Flags().Int("port", 9001,
		"TCP port for the provisioner HTTP server")
	AgentProvisionerCmd.Flags().String("host", "0.0.0.0",
		"IP address for the provisioner HTTP server to listen on")
	AgentProvisionerCmd.Flags().String("socket", "",
		"Unix socket path for the full provisioner HTTP server")
	AgentProvisionerCmd.Flags().String("lifecycle-host", "",
		"IP address for the restricted manager lifecycle listener")
	AgentProvisionerCmd.Flags().Int("lifecycle-port", 0,
		"TCP port for the restricted manager lifecycle listener (disabled when zero)")
	AgentProvisionerCmd.Flags().Bool("isolated-launch", false, "use inherited native launch fence")
	_ = AgentProvisionerCmd.Flags().MarkHidden("isolated-launch")
	AgentProvisionerCmd.Flags().String("settings-file",
		"/session-settings/settings.yaml",
		"Path to the session settings YAML file used for auto-provisioning on Pod restart")
	AgentProvisionerCmd.AddCommand(herdrNotificationBridgeCmd)
}

var herdrNotificationBridgeCmd = &cobra.Command{
	Use:    "hc-notification-bridge",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		agentType, err := cmd.Flags().GetString("agent-type")
		if err != nil {
			return err
		}
		agentSocket, err := cmd.Flags().GetString("agent-socket")
		if err != nil {
			return err
		}
		return provisioner.RunHerdrNotificationBridge(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), agentType, agentSocket)
	},
}

func init() {
	herdrNotificationBridgeCmd.Flags().String("agent-type", "", "session agent type")
	herdrNotificationBridgeCmd.Flags().String("agent-socket", "/tmp/ccplant/agent.sock", "local agent API Unix socket")
}

func runAgentProvisioner(cmd *cobra.Command, args []string) error {
	isolated, err := cmd.Flags().GetBool("isolated-launch")
	if err != nil {
		return err
	}
	if err := installAgentInstructions(isolated); err != nil {
		return err
	}
	port, err := cmd.Flags().GetInt("port")
	if err != nil {
		return err
	}
	host, err := cmd.Flags().GetString("host")
	if err != nil {
		return err
	}
	settingsFile, err := cmd.Flags().GetString("settings-file")
	if err != nil {
		return err
	}
	socketPath, err := cmd.Flags().GetString("socket")
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var srv *provisioner.Server
	if socketPath != "" {
		srv = provisioner.NewWithSocket(socketPath, settingsFile)
		lifecycleHost, flagErr := cmd.Flags().GetString("lifecycle-host")
		if flagErr != nil {
			return flagErr
		}
		lifecyclePort, flagErr := cmd.Flags().GetInt("lifecycle-port")
		if flagErr != nil {
			return flagErr
		}
		srv.ConfigureLifecycleListener(lifecycleHost, lifecyclePort)
	} else {
		srv = provisioner.NewWithHost(host, port, settingsFile)
	}
	if isolated {
		if runtime.GOOS == "darwin" {
			if socketPath == "" || socketPath != os.Getenv("PROVISIONER_LOCAL_SOCKET") || cmd.Flags().Changed("lifecycle-port") {
				return errors.New("isolated Darwin provisioner requires private sockets")
			}
			srv.ConfigureNativeControlSocket(filepath.Join(filepath.Dir(socketPath), "control.sock"))
		}
		syscall.CloseOnExec(3)
		srv.SetNativeLaunchFence(os.NewFile(3, "launch"))
	}
	brokerURL := os.Getenv("PROVISIONER_PROXY_URL")
	if brokerURL == "" {
		brokerURL = os.Getenv("PROVISIONER_LOCAL_PROXY_URL")
	}
	srv.ConfigureCLIBroker(brokerURL, os.Getenv("AGENTAPI_SESSION_ID"))
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	autosaveCtx, stopAutosave := context.WithCancel(ctx)
	defer stopAutosave()
	if path := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH")); path != "" {
		go runVolumeAutosave(autosaveCtx, path, srv.ReadyAgent)
	}
	go func() {
		sig := <-sigCh
		stopAutosave()
		log.Printf("[PROVISIONER] Received signal %s; preparing persistent session for termination", sig)
		if strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH")) != "" {
			terminationCtx, terminationCancel := context.WithTimeout(context.Background(), 25*time.Second)
			err := preparePersistentSessionForTermination(
				terminationCtx,
				srv,
				runTerminationStateBackup,
				notifyTerminationSuspend,
			)
			terminationCancel()
			if err != nil {
				log.Printf("[PROVISIONER] Persistent session termination preparation failed: %v", err)
			}
		}
		cancel()
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Start(ctx)
	}()

	pullErrCh := make(chan error, 1)
	go func() {
		pullErrCh <- provisioner.RunPullClient(ctx, srv, provisioner.PullClientConfig{
			ProxyURL:            os.Getenv("PROVISIONER_PROXY_URL"),
			LocalProxyURL:       os.Getenv("PROVISIONER_LOCAL_PROXY_URL"),
			Token:               os.Getenv("PROVISIONER_TOKEN"),
			SessionControlToken: os.Getenv("SESSION_CONTROL_TOKEN"),
			UpstreamAuthToken:   os.Getenv("PROVISIONER_UPSTREAM_AUTH_TOKEN"),
			SessionID:           os.Getenv("AGENTAPI_SESSION_ID"),
			PodName:             os.Getenv("POD_NAME"),
			Namespace:           os.Getenv("POD_NAMESPACE"),
			CAFile:              os.Getenv("NODE_EXTRA_CA_CERTS"),
			RunnerPool:          os.Getenv("AGENTAPI_SESSION_RUNNER_POOL"),
			RunnerID:            os.Getenv("AGENTAPI_SESSION_RUNNER_ID"),
			RunnerToken:         os.Getenv("AGENTAPI_SESSION_RUNNER_TOKEN"),
		})
	}()

	select {
	case err := <-errCh:
		return err
	case err := <-pullErrCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type terminationPreparer interface {
	PrepareForTermination(context.Context) error
}

func preparePersistentSessionForTermination(
	ctx context.Context,
	preparer terminationPreparer,
	backup func(context.Context) error,
	suspend func(context.Context) error,
) error {
	var errs []error
	if err := preparer.PrepareForTermination(ctx); err != nil {
		errs = append(errs, fmt.Errorf("stop agent: %w", err))
	}
	if err := backup(ctx); err != nil {
		errs = append(errs, fmt.Errorf("backup session state: %w", err))
		if !sessionStateArchiveExists() {
			return errors.Join(errs...)
		}
	}
	if err := suspend(ctx); err != nil {
		errs = append(errs, fmt.Errorf("suspend terminating session: %w", err))
	}
	return errors.Join(errs...)
}

func sessionStateArchiveExists() bool {
	path := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH"))
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func runTerminationStateBackup(ctx context.Context) error {
	binary := proxybinary.Resolve(os.Getenv(proxybinary.EnvName))
	output, err := exec.CommandContext(ctx, binary, "client", "backup-session-state").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func notifyTerminationSuspend(ctx context.Context) error {
	proxy := strings.TrimRight(os.Getenv("PROVISIONER_LOCAL_PROXY_URL"), "/")
	if proxy == "" {
		proxy = strings.TrimRight(os.Getenv("PROVISIONER_PROXY_URL"), "/")
	}
	token := os.Getenv("SESSION_CONTROL_TOKEN")
	sessionID := terminationSessionID()
	if proxy == "" || token == "" || sessionID == "" {
		return fmt.Errorf("session control proxy URL, token and session ID are required")
	}
	req, err := internalRequest(http.MethodPost, proxy+"/internal/session-state/"+url.PathEscape(sessionID)+"/terminate", token, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{}).Do(req.WithContext(ctx))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("termination suspend failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

func terminationSessionID() string {
	if allocatedID := os.Getenv("AGENTAPI_ALLOCATED_SESSION_ID"); allocatedID != "" {
		return allocatedID
	}
	return os.Getenv("AGENTAPI_SESSION_ID")
}

func installAgentInstructions(isolated bool) error {
	// Isolated sessions receive instructions through their provision settings.
	if isolated {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory for agent instructions: %w", err)
	}
	files := [][2]string{
		{"/tmp/config/CLAUDE.md", filepath.Join(home, ".claude", "CLAUDE.md")},
		{"/tmp/config/AGENTS.md", filepath.Join(home, ".codex", "AGENTS.md")},
	}
	for _, file := range files {
		data, err := os.ReadFile(file[0])
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read agent instructions %s: %w", file[0], err)
		}
		if err := os.MkdirAll(filepath.Dir(file[1]), 0o755); err != nil {
			return fmt.Errorf("create agent instructions directory: %w", err)
		}
		if err := os.WriteFile(file[1], data, 0o644); err != nil {
			return fmt.Errorf("write agent instructions %s: %w", file[1], err)
		}
	}
	return nil
}
