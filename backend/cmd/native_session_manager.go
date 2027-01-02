package cmd

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	infrasessioncontrol "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessioncontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/sessionmanager"
	"github.com/takutakahashi/agentapi-proxy/pkg/nativeisolation"
)

var NativeSessionManagerCmd = &cobra.Command{
	Use:   "native-session-manager",
	Short: "Run an External Session Manager using native host processes",
	RunE:  runNativeSessionManager,
}

var nativeSessionManagerOptions nativeDaemonOptions

type nativeDaemonOptions struct {
	allowUnisolated                                                                                      bool
	listen, upstreamURL, connectionToken, upstreamAuthToken, stateDir, binaryPath, managerID, configPath string
	filesystemSandbox                                                                                    bool
	inheritRuntimeProfile                                                                                bool
	isolationHelper                                                                                      string
	isolationHosts                                                                                       []string
}

type nativeFilesystemSandboxConfig struct {
	Enabled bool `json:"enabled"`
}

type nativeDaemonConfig struct {
	IsolationHelper       string                        `json:"isolation_helper,omitempty"`
	IsolationHosts        []string                      `json:"isolation_https_hosts,omitempty"`
	Listen                string                        `json:"listen"`
	UpstreamURL           string                        `json:"upstream_url"`
	ConnectionToken       string                        `json:"connection_token"`
	CredentialsPath       string                        `json:"credentials_path,omitempty"`
	UpstreamAuthToken     string                        `json:"upstream_auth_token,omitempty"`
	StateDir              string                        `json:"state_dir"`
	BinaryPath            string                        `json:"binary_path,omitempty"`
	ManagerID             string                        `json:"manager_id,omitempty"`
	Name                  string                        `json:"name,omitempty"`
	InstanceID            string                        `json:"instance_id,omitempty"`
	Scope                 string                        `json:"scope,omitempty"`
	TeamID                string                        `json:"team_id,omitempty"`
	Labels                map[string]string             `json:"labels,omitempty"`
	ManagerEnvironment    map[string]string             `json:"manager_environment,omitempty"`
	Version               string                        `json:"version,omitempty"`
	FilesystemSandbox     nativeFilesystemSandboxConfig `json:"filesystem_sandbox,omitempty"`
	InheritRuntimeProfile bool                          `json:"inherit_runtime_profile,omitempty"`
}

func init() {
	f := NativeSessionManagerCmd.Flags()
	NativeSessionManagerCmd.AddCommand(&cobra.Command{Use: "init-isolated", Hidden: true, Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error { return nativeisolation.Init() }})
	f.StringVar(&nativeSessionManagerOptions.isolationHelper, "isolation-helper", defaultNativeHelper(runtime.GOOS), "Linux or macOS isolated launcher socket (required for shared hosts)")
	f.BoolVar(&nativeSessionManagerOptions.allowUnisolated, "allow-unisolated", false, "Linux only: run without isolation on a dedicated trusted host")
	f.StringArrayVar(&nativeSessionManagerOptions.isolationHosts, "isolation-https-host", nil, "Linux only: allow isolated HTTPS to this public hostname")
	f.StringVar(&nativeSessionManagerOptions.listen, "listen", ":8080", "HTTP listen address")
	f.StringVar(&nativeSessionManagerOptions.upstreamURL, "upstream-url", "", "parent agentapi-proxy URL")
	f.StringVar(&nativeSessionManagerOptions.connectionToken, "connection-token", "", "ESM connection/HMAC token")
	f.StringVar(&nativeSessionManagerOptions.upstreamAuthToken, "upstream-auth-token", "", "optional parent proxy authentication token")
	f.StringVar(&nativeSessionManagerOptions.stateDir, "state-dir", "./native-sessions", "native session state directory")
	f.StringVar(&nativeSessionManagerOptions.binaryPath, "binary", "", "agentapi-proxy binary used for provisioners")
	f.StringVar(&nativeSessionManagerOptions.managerID, "manager-id", "", "registered external session manager ID")
	f.StringVar(&nativeSessionManagerOptions.configPath, "config", "", "JSON daemon configuration file")
	f.BoolVar(&nativeSessionManagerOptions.filesystemSandbox, "filesystem-sandbox", false, "sandbox native session filesystem access on macOS")
	f.BoolVar(&nativeSessionManagerOptions.inheritRuntimeProfile, "inherit-runtime-profile", false, "apply runtime profile received from the parent proxy")
}

func runNativeSessionManager(command *cobra.Command, _ []string) error {
	o := nativeSessionManagerOptions
	if o.allowUnisolated {
		if runtime.GOOS != "linux" || command.Flags().Changed("isolation-helper") {
			return fmt.Errorf("--allow-unisolated requires Linux without --isolation-helper")
		}
		o.isolationHelper = ""
	}
	if o.configPath != "" {
		cfg, err := readNativeConfig(o.configPath)
		if err != nil {
			return fmt.Errorf("read native daemon config: %w", err)
		}
		if err := cfg.validateIsolation(runtime.GOOS); err != nil {
			return err
		}
		if o.allowUnisolated && cfg.IsolationHelper != "" {
			return fmt.Errorf("cannot disable configured isolation")
		}
		if cfg.IsolationHelper == "" && o.isolationHelper != "" {
			return fmt.Errorf("helper requires matching configured isolation policy; drain legacy sessions and re-enroll with native install")
		}
		if cfg.IsolationHelper != "" {
			if command.Flags().Changed("isolation-helper") && o.isolationHelper != cfg.IsolationHelper {
				return fmt.Errorf("cannot override configured isolation helper")
			}
			o.isolationHelper = cfg.IsolationHelper
		}
		if !command.Flags().Changed("isolation-https-host") {
			o.isolationHosts = cfg.IsolationHosts
		}
		if !command.Flags().Changed("listen") {
			o.listen = cfg.Listen
		}
		if !command.Flags().Changed("upstream-url") {
			o.upstreamURL = cfg.UpstreamURL
		}
		if !command.Flags().Changed("connection-token") {
			o.connectionToken = cfg.ConnectionToken
		}
		if !command.Flags().Changed("upstream-auth-token") {
			o.upstreamAuthToken = cfg.UpstreamAuthToken
		}
		if !command.Flags().Changed("state-dir") {
			o.stateDir = cfg.StateDir
		}
		if !command.Flags().Changed("binary") {
			o.binaryPath = cfg.BinaryPath
		}
		if !command.Flags().Changed("manager-id") {
			o.managerID = cfg.ManagerID
		}
		if !command.Flags().Changed("filesystem-sandbox") {
			o.filesystemSandbox = cfg.FilesystemSandbox.Enabled
		}
		if !command.Flags().Changed("inherit-runtime-profile") {
			o.inheritRuntimeProfile = cfg.InheritRuntimeProfile
		}
	}
	if err := validateNativeHelper(runtime.GOOS, o.isolationHelper, o.isolationHosts, o.filesystemSandbox); err != nil {
		return err
	}
	if o.upstreamURL == "" || o.connectionToken == "" {
		return fmt.Errorf("--upstream-url and --connection-token are required")
	}
	localURL, err := nativeSessionManagerLocalURL(o.listen)
	if err != nil {
		return err
	}
	e := echo.New()
	callbacks := e
	var isolation *services.NativeIsolation
	if o.isolationHelper != "" {
		callbacks = echo.New()
		egress, err := nativeisolation.NewEgressHandler(o.isolationHosts)
		if err != nil {
			return err
		}
		isolation = &services.NativeIsolation{Helper: o.isolationHelper, Upstream: o.upstreamURL, ManagerID: o.managerID, Callbacks: callbacks, Egress: egress}
	} else if len(o.isolationHosts) != 0 || command.Flags().Changed("isolation-helper") {
		return fmt.Errorf("nonempty isolation helper required")
	}
	manager, err := services.NewNativeSessionManager(o.stateDir, localURL, o.connectionToken, o.upstreamAuthToken, o.binaryPath, o.filesystemSandbox, isolation)
	if err != nil {
		return err
	}

	if isolation != nil {
		defer func() { _ = manager.Shutdown(20 * time.Second) }()
	}
	e.HideBanner = true
	provisionerController := controllers.NewProvisionerController(manager, nil, nil, nil)
	callbacks.POST("/internal/session-provisioners/connect", provisionerController.Connect)
	callbacks.GET("/internal/session-provisioners/:sessionId/provision-requests", provisionerController.GetProvisionRequest)
	callbacks.POST("/internal/session-provisioners/:sessionId/provision-requests/:requestId/status", provisionerController.UpdateProvisionRequestStatus)

	handlers := sessionmanager.NewHandlers(manager, o.connectionToken)
	if err := handlers.RegisterRoutes(e); err != nil {
		return err
	}
	e.GET("/healthz", func(c echo.Context) error { return c.JSON(http.StatusOK, map[string]string{"status": "ok"}) })
	registerNativeManagementRoutes(e, o, manager, []byte(o.connectionToken))
	registerNativeSessionControlRoutes(callbacks, manager)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var worker *sessionmanager.RunnerWorker
	if isolation != nil {
		worker = sessionmanager.NewIsolatedRunnerWorker(manager, o.upstreamURL, o.managerID, o.connectionToken, core.NativeIsolationForOS(runtime.GOOS))
	} else {
		worker = sessionmanager.NewRunnerWorker(manager, o.upstreamURL, o.managerID, o.connectionToken)
	}
	if err := worker.RestoreIdleRunners(o.stateDir, o.filesystemSandbox); err != nil {
		return fmt.Errorf("restore native runners: %w", err)
	}
	go worker.Start(ctx)
	controlWorker := sessionmanager.NewControlWorker(o.upstreamURL, o.connectionToken, o.upstreamAuthToken, localURL, o.managerID, o.connectionToken)
	go controlWorker.Start(ctx)
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer shutdownCancel()
		_ = e.Shutdown(shutdownCtx)
	}()
	log.Printf("[NATIVE_ESM] listening on %s, upstream=%s, transport=outbound-control", o.listen, o.upstreamURL)
	if err := e.Start(o.listen); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func nativeSessionManagerLocalURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("invalid native session manager listen address %q: %w", listen, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

func nativeBuildVersion() string {
	return buildinfo.Version
}

func registerNativeSessionControlRoutes(e *echo.Echo, manager *services.NativeSessionManager) {
	control := controllers.NewSessionControlController(infrasessioncontrol.NewMemoryStore(), manager)
	e.GET("/internal/session-control/:sessionId/commands", control.WaitCommands)
	e.POST("/internal/session-control/:sessionId/events", control.AppendEvents)
}

func defaultNativeHelper(goos string) string {
	if goos == "linux" {
		return "/run/ccplant-native/helper.sock"
	}
	return ""
}

func validateNativeHelper(goos, helper string, hosts []string, sandbox bool) error {
	if helper == "" {
		if len(hosts) > 0 {
			return fmt.Errorf("nonempty isolation helper required")
		}
		return nil
	}
	if core.NativeIsolationForOS(goos) == "" || !filepath.IsAbs(helper) || sandbox {
		return fmt.Errorf("isolation requires an absolute Linux or macOS helper socket without filesystem sandbox")
	}
	if goos == "darwin" && len(hosts) > 0 {
		return fmt.Errorf("isolation HTTPS egress requires Linux")
	}
	return nil
}

func (cfg nativeDaemonConfig) validateIsolation(goos string) error {
	policy, pinned := cfg.Labels[core.NativeIsolationLabel]
	if !core.ValidNativeIsolationLabels(cfg.Labels) || pinned != (cfg.IsolationHelper != "") || pinned && policy != core.NativeIsolationForOS(goos) {
		return fmt.Errorf("native isolation registration requires a matching helper and OS policy")
	}
	return validateNativeHelper(goos, cfg.IsolationHelper, cfg.IsolationHosts, cfg.FilesystemSandbox.Enabled)
}
