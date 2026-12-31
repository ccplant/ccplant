package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/bridge"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

var (
	acpInitializeOnly     bool
	acpClientCapabilities string
	acpNegotiateProtocol  bool
	acpPort               string
	acpHost               string
	acpSocket             string
	acpCwd                string
	acpSessionID          string
	acpSessionFile        string
	acpOutputFile         string
	acpHistoryFile        string
	acpVerbose            bool
	acpRawJSONLog         bool
	acpAutoApprove        bool
	acpRequireResume      bool
	acpInstructionsFile   string
)

// AcpServerCmd starts an ACP agent over stdio and exposes it as an
// agentapi-compatible HTTP server.
var AcpServerCmd = &cobra.Command{
	Use:   "acp-server [flags] -- <agent-command> [agent-args...]",
	Short: "Run an ACP agent over stdio and expose it as an agentapi-compatible HTTP server",
	Long: `acp-server launches an ACP-compatible agent as a subprocess via stdio (stdin/stdout)
and exposes its interface as an agentapi-compatible HTTP API.

The HTTP interface is compatible with coder/agentapi.

Endpoints exposed:
  GET  /health    - health check
  GET  /status    - agent status (running|stable)
  GET  /messages  - conversation history (optional ?userPromptIndex=N for turn-based retrieval)
  GET  /session   - ACP session metadata and config options
  POST /rpc       - send ACP JSON-RPC requests (including text/image prompts and config changes)
  GET  /sse       - ACP JSON-RPC event stream (including text/image output)
  GET  /events    - SSE event stream (message_update, status_change, agent_error)

Example:
  agentapi-proxy acp-server --port 3284 -- my-acp-agent --model gpt-4`,
	Args: cobra.ArbitraryArgs,
	RunE: runAcpServer,
}

func init() {
	AcpServerCmd.Flags().BoolVar(&acpInitializeOnly, "initialize-only", false, "Negotiate ACP and print the initialize response, without opening a session")
	AcpServerCmd.Flags().StringVar(&acpClientCapabilities, "client-capabilities", "", "Comma-separated ACP v1 client capability allowlist")
	AcpServerCmd.Flags().BoolVar(&acpNegotiateProtocol, "negotiate-protocol", false, "Negotiate ACP before starting a session")
	AcpServerCmd.Flags().StringVarP(&acpPort, "port", "p", "3284", "HTTP port to listen on")
	AcpServerCmd.Flags().StringVar(&acpHost, "host", "0.0.0.0", "IP address for the HTTP server to listen on")
	AcpServerCmd.Flags().StringVar(&acpSocket, "socket", "", "Unix socket path for the HTTP server (disables TCP listener)")
	AcpServerCmd.Flags().StringVar(&acpCwd, "cwd", "", "Working directory for the ACP session (defaults to current directory)")
	AcpServerCmd.Flags().StringVar(&acpSessionID, "session-id", "", "Session ID to use (defaults to auto-generated)")
	AcpServerCmd.Flags().StringVar(&acpInstructionsFile, "instructions-file", "", "UTF-8 session instructions file (overrides Session Profile instructions)")
	AcpServerCmd.Flags().StringVar(&acpSessionFile, "session-file", "", "File to persist ACP session ID for reuse across restarts (defaults to {cwd}/.acp-session-id)")
	AcpServerCmd.Flags().StringVar(&acpOutputFile, "output-file", "", "File to append conversation history in acp-posts JSONL format (for Slack integration)")
	AcpServerCmd.Flags().StringVar(&acpHistoryFile, "history-file", "", "File to persist raw bridge message history across restarts")
	AcpServerCmd.Flags().BoolVarP(&acpVerbose, "verbose", "v", false, "Enable verbose logging")
	AcpServerCmd.Flags().BoolVar(&acpRawJSONLog, "raw-json-log", false, "Log raw ACP JSON-RPC messages sent to and received from the agent")
	AcpServerCmd.Flags().BoolVar(&acpRequireResume, "require-resume", false, "Fail instead of creating a new conversation when restoration is unavailable")
	AcpServerCmd.Flags().BoolVar(&acpAutoApprove, "auto-approve", false, "Automatically approve all permission requests without showing a UI modal")
}

func runAcpServer(cmd *cobra.Command, args []string) error {
	if acpVerbose {
		log.SetFlags(log.LstdFlags | log.Lshortfile)
	}
	if acpRawJSONLog {
		if err := os.Setenv("AGENTAPI_ACP_RAW_LOG", "1"); err != nil {
			return fmt.Errorf("failed to enable ACP raw JSON logging: %w", err)
		}
	}

	// Parse agent command from args (everything after "--" separator or all args).
	agentArgs, err := parseACPAgentArgs(cmd, args)
	if err != nil {
		return err
	}
	if len(agentArgs) == 0 {
		return fmt.Errorf("no agent command specified; usage: acp-server [flags] -- <agent-command> [args...]")
	}

	// Resolve working directory.
	cwd := acpCwd
	if cwd == "" {
		cwd, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("failed to get current directory: %w", err)
		}
	}

	agentProfile := acp.AgentProfileForCommand(agentArgs[0], agentArgs[1:]...)
	var selected []string
	if cmd.Flags().Changed("client-capabilities") {
		selected = []string{}
		if acpClientCapabilities != "" {
			selected = strings.Split(acpClientCapabilities, ",")
		}
		if err := acp.ValidateCapabilitySelection(selected); err != nil {
			return err
		}
		if acpNegotiateProtocol || acpInitializeOnly {
			return errors.New("--client-capabilities requires an ACP v1 server session")
		}
	}
	capabilities := acp.SelectClientCapabilities(agentProfile, selected)
	// Set up root context that cancels on SIGINT/SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clientInfo := acp.AgentInfo{Name: "ccplant", Version: buildinfo.Version}
	if acpInitializeOnly {
		result, err := acp.NegotiateInitialize(ctx, agentProfile, clientInfo, acpInitializeExchange(cwd, agentArgs))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), string(result))
		return err
	}
	instructions, err := readACPInstructions(agentProfile, acpInstructionsFile)
	if err != nil {
		return err
	}

	sessionFile := acpSessionFile
	if sessionFile == "" {
		sessionFile = filepath.Join(cwd, ".acp-session-id")
	}
	if acpNegotiateProtocol && agentProfile != acp.AgentProfilePi {
		selected, err := runNegotiatedACP(ctx, agentArgs, agentProfile, clientInfo, cwd, sessionFile, instructions)
		if selected || err != nil {
			return err
		}
	}

	acpClient, procDoneCh, listenErrCh, err := startACPAdapter(ctx, ctx, agentArgs, agentProfile, capabilities)
	if agentProfile == acp.AgentProfilePi && procDoneCh != nil {
		defer func() {
			stop()
			if err := <-procDoneCh; err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("[acp-server] Pi adapter shutdown: %v", err)
			}
		}()
	}
	if err != nil {
		return err
	}

	cursorSupport := capabilities.Session != nil && capabilities.Session.Cursors != nil
	historyFile := acpHistoryFile
	statePath := historyFile
	if statePath == "" {
		statePath = sessionFile
	}
	cursorFile := ""
	if cursorSupport {
		cursorFile = statePath + ".cursors.json"
	}
	caps := acpClient.AgentCaps()
	restored, err := loadSavedACPSession(ctx, sessionFile, cwd, caps.LoadSession || (cursorSupport && caps.SessionCapabilities != nil && caps.SessionCapabilities.Supports("resume")), acpRequireResume, func(ctx context.Context, id, cwd string) error {
		return restoreACPConversation(ctx, acpClient, id, cwd, instructions, cursorFile)
	})
	if err != nil {
		return err
	}

	if !restored {
		// Create a fresh ACP session.
		if err := acpClient.NewSessionWithInstructions(ctx, cwd, nil, instructions); err != nil {
			return fmt.Errorf("ACP session creation failed: %w", err)
		}
		// Persist the new session ID so future restarts can attempt to restore it.
		if err := os.WriteFile(sessionFile, []byte(acpClient.SessionID()), 0600); err != nil {
			log.Printf("[acp-server] warning: failed to save session ID to %s: %v", sessionFile, err)
		} else {
			log.Printf("[acp-server] session ID saved to %s", sessionFile)
		}
	}

	log.Printf("[acp-server] ACP session ready (session=%s)", acpClient.SessionID())

	// Create the bridge and start its event loop.
	b := bridge.New(acpClient, acpClient.SessionID(), acpVerbose, acpOutputFile, acpAutoApprove)
	if err := b.SetHistoryFile(historyFile); err != nil {
		return fmt.Errorf("load ACP bridge history: %w", err)
	}
	if err := b.SetCursorFile(cursorFile); err != nil {
		return fmt.Errorf("initialize ACP cursor state: %w", err)
	}
	if volume := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH")); volume != "" && agentProfile == acp.AgentProfileCodex {
		if err := b.TrackUnprompted(sessionstate.UnpromptedCodexPath(volume), restored); err != nil {
			log.Printf("[acp-server] cannot record unprompted Codex thread: %v", err)
		}
	}
	go b.Run(ctx)
	<-b.Ready()

	// Start the HTTP server.
	srv := bridge.NewServer(b, acpVerbose)
	srv.SetNewConversation(!restored)
	if cursorSupport && caps.LoadSession {
		srv.EnableForks(statePath+".forks", func(requestCtx context.Context, id, history string) (*bridge.Bridge, error) {
			setupCtx, cancelSetup := context.WithTimeout(requestCtx, time.Minute)
			defer cancelSetup()
			childCtx, stopChild := context.WithCancel(ctx)
			client, procDone, listenDone, err := startACPAdapter(childCtx, setupCtx, agentArgs, agentProfile, capabilities)
			if err != nil {
				stopChild()
				return nil, err
			}
			go func() {
				var err error
				select {
				case err = <-procDone:
				case err = <-listenDone:
				}
				if err != nil && childCtx.Err() == nil {
					log.Printf("[acp-server] fork adapter stopped: %v", err)
				}
				stopChild()
			}()
			cursorPath := history + ".cursors.json"
			child := bridge.New(client, id, acpVerbose, "", acpAutoApprove)
			if err := child.SetHistoryFile(history); err != nil {
				stopChild()
				return nil, err
			}
			if err := restoreACPConversation(setupCtx, client, id, cwd, instructions, cursorPath); err != nil {
				stopChild()
				return nil, err
			}
			if err := child.SetCursorFile(cursorPath); err != nil {
				stopChild()
				return nil, err
			}
			go child.Run(childCtx)
			<-child.Ready()
			return child, nil
		})
	}
	return serveACP(ctx, srv.StartListener, listenErrCh, procDoneCh)
}

func runNegotiatedACP(ctx context.Context, args []string, profile acp.AgentProfile, info acp.AgentInfo, cwd, sessionFile, instructions string) (bool, error) {
	agent, err := startACPProcess(ctx, args)
	if err != nil {
		return false, err
	}
	defer agent.close()
	rpc := jsonrpc.New(agent.stdout, agent.stdin, acpVerbose)
	rpc.RequireValidEnvelopes()
	stateFile := sessionFile + ".v2.json"
	if acpHistoryFile != "" {
		stateFile = acpHistoryFile + ".v2.json"
	}
	absoluteCWD, err := filepath.Abs(cwd)
	if err != nil {
		return false, err
	}
	runtime := acp.NewV2Runtime(rpc, stateFile, absoluteCWD, instructions)
	defer runtime.Close()
	listenErrCh := agent.listen(rpc.Listen)
	initializeCtx, cancel := context.WithTimeout(agent.ctx, 30*time.Second)
	result, err := acp.ProbeInitializeV2(initializeCtx, profile, info, func(ctx context.Context, params any) (json.RawMessage, error) {
		return rpc.Call(ctx, "initialize", params)
	})
	cancel()
	if err != nil {
		select {
		case listenErr := <-listenErrCh:
			if ctx.Err() == nil {
				return false, fmt.Errorf("ACP protocol negotiation failed: %w", listenErr)
			}
		default:
		}
		return false, err
	}
	if result == nil {
		if _, err := os.Stat(stateFile); !os.IsNotExist(err) {
			return false, fmt.Errorf("cannot resume saved ACP v2 state using ACP v1 (journal %s)", stateFile)
		}
		return false, nil
	}
	if err := runtime.Start(agent.ctx, result, sessionFile, acpRequireResume); err != nil {
		return true, fmt.Errorf("start ACP v2 session: %w", err)
	}
	return true, serveACP(agent.ctx, runtime.StartListener, listenErrCh, agent.done)
}

type acpProcess struct {
	ctx    context.Context
	cancel context.CancelFunc
	stdin  io.WriteCloser
	stdout io.ReadCloser
	done   chan error
	reaped chan struct{}
}

func startACPProcess(ctx context.Context, args []string) (*acpProcess, error) {
	ctx, cancel := context.WithCancel(ctx)
	agent := &acpProcess{ctx: ctx, cancel: cancel, done: make(chan error, 1), reaped: make(chan struct{})}
	proc := exec.CommandContext(ctx, args[0], args[1:]...)
	proc.Stderr = os.Stderr
	var err error
	agent.stdin, err = proc.StdinPipe()
	if err == nil {
		agent.stdout, err = proc.StdoutPipe()
	}
	if err == nil {
		err = proc.Start()
	}
	if err != nil {
		cancel()
		if agent.stdin != nil {
			_ = agent.stdin.Close()
		}
		if agent.stdout != nil {
			_ = agent.stdout.Close()
		}
		return nil, fmt.Errorf("start ACP agent %q: %w", args[0], err)
	}
	go func() {
		defer close(agent.reaped)
		agent.done <- proc.Wait()
	}()
	return agent, nil
}

func (p *acpProcess) close() {
	p.cancel()
	<-p.reaped
}

func (p *acpProcess) listen(listen func(context.Context) error) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- listen(p.ctx)
		p.cancel()
	}()
	return done
}

func serveACP(ctx context.Context, serve func(context.Context, net.Listener) error, listenErrCh, procDoneCh <-chan error) error {
	var err error
	var listener net.Listener
	if acpSocket != "" {
		if !filepath.IsAbs(acpSocket) {
			return fmt.Errorf("ACP server socket path must be absolute")
		}
		if err := os.MkdirAll(filepath.Dir(acpSocket), 0o700); err != nil {
			return fmt.Errorf("create ACP server socket directory: %w", err)
		}
		if info, statErr := os.Lstat(acpSocket); statErr == nil {
			if info.Mode()&os.ModeSocket == 0 {
				return fmt.Errorf("refusing to replace non-socket ACP server path %s", acpSocket)
			}
			if err := os.Remove(acpSocket); err != nil {
				return fmt.Errorf("remove stale ACP server socket: %w", err)
			}
		} else if !os.IsNotExist(statErr) {
			return fmt.Errorf("inspect ACP server socket: %w", statErr)
		}
		listener, err = net.Listen("unix", acpSocket)
		if err != nil {
			return fmt.Errorf("listen on ACP server socket: %w", err)
		}
		defer func() {
			_ = listener.Close()
			_ = os.Remove(acpSocket)
		}()
		if err := os.Chmod(acpSocket, 0o600); err != nil {
			return fmt.Errorf("restrict ACP server socket: %w", err)
		}
		log.Printf("[acp-server] HTTP server listening on unix:%s", acpSocket)
	} else {
		addr := net.JoinHostPort(acpHost, acpPort)
		listener, err = net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen on ACP HTTP server: %w", err)
		}
		defer listener.Close() //nolint:errcheck
		log.Printf("[acp-server] HTTP server listening on %s", addr)
	}

	httpErrCh := make(chan error, 1)
	go func() {
		httpErrCh <- serve(ctx, listener)
	}()

	select {
	case <-ctx.Done():
		log.Printf("[acp-server] shutting down")
		return nil

	case err := <-httpErrCh:
		if err != nil {
			return fmt.Errorf("HTTP server error: %w", err)
		}
		return nil

	case err := <-listenErrCh:
		if err != nil && ctx.Err() == nil {
			log.Printf("[acp-server] JSON-RPC listener closed: %v", err)
		}
		return nil

	case err := <-procDoneCh:
		if err != nil && ctx.Err() == nil {
			return fmt.Errorf("agent process exited unexpectedly: %w", err)
		}
		return nil
	}
}

// parseACPAgentArgs extracts the agent command from cobra args.
// Cobra collects everything after "--" in ArgsLenAtDash() and args slice.
func parseACPAgentArgs(cmd *cobra.Command, args []string) ([]string, error) {
	dashIdx := cmd.ArgsLenAtDash()
	if dashIdx >= 0 {
		// User used "--" separator; everything after is the agent command.
		return args[dashIdx:], nil
	}
	// No "--": all positional args are the agent command.
	return args, nil
}

// loadSavedACPSession makes required restoration fail closed for missing state,
// unsupported adapters and agent errors. Only ordinary new launches may fall back.
func loadSavedACPSession(ctx context.Context, path, cwd string, supported, required bool, load func(context.Context, string, string) error) (bool, error) {
	fail := func(err error) (bool, error) {
		if required {
			return false, fmt.Errorf("required conversation could not be restored: %w", err)
		}
		return false, nil
	}
	if !supported {
		return fail(fmt.Errorf("agent does not support session/load"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fail(err)
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return fail(fmt.Errorf("saved session ID is empty"))
	}
	if err := load(ctx, id, cwd); err != nil {
		return fail(err)
	}
	return true, nil
}

func startACPAdapter(ctx, setupCtx context.Context, agentArgs []string, agentProfile acp.AgentProfile, capabilities acp.ClientCapabilities) (*acp.Client, <-chan error, <-chan error, error) {
	log.Printf("[acp-server] starting agent: %v", agentArgs)

	// Launch the ACP agent subprocess.
	proc := exec.CommandContext(ctx, agentArgs[0], agentArgs[1:]...)
	proc.Stderr = os.Stderr

	agentStdin, err := proc.StdinPipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to create stdin pipe: %w", err)
	}
	agentStdout, err := proc.StdoutPipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to create stdout pipe: %w", err)
	}

	// Pi uses EOF to shut down the Pi RPC subprocess before forced termination.
	if agentProfile == acp.AgentProfilePi {
		proc.Cancel = agentStdin.Close
		proc.WaitDelay = 5 * time.Second
	}

	if err := proc.Start(); err != nil {
		return nil, nil, nil, fmt.Errorf("failed to start agent %q: %w", agentArgs[0], err)
	}
	log.Printf("[acp-server] agent started (pid=%d)", proc.Process.Pid)
	procDoneCh := make(chan error, 1)
	go func() {
		defer close(procDoneCh)
		procDoneCh <- proc.Wait()
	}()

	// Create ACP client and wire it to the subprocess pipes.
	log.Printf("[acp-server] using capability profile %q", agentProfile)
	acpClient := acp.NewClientWithCapabilities(agentStdout, agentStdin, acpVerbose, agentProfile, capabilities)

	// Start the JSON-RPC read loop.
	listenErrCh := make(chan error, 1)
	go func() {
		listenErrCh <- acpClient.Listen(ctx)
	}()

	// Perform the ACP handshake.
	if err := acpClient.Initialize(setupCtx); err != nil {
		return nil, procDoneCh, nil, fmt.Errorf("ACP initialization failed: %w", err)
	}

	return acpClient, procDoneCh, listenErrCh, nil
}

func restoreACPConversation(ctx context.Context, client *acp.Client, id, cwd, instructions, cursorFile string) error {
	method := "session/load"
	if !client.AgentCaps().LoadSession {
		method = "session/resume"
	}
	cursor := bridge.SavedCursor(cursorFile, id)
	err := client.RestoreSession(ctx, method, id, cwd, nil, instructions, cursor)
	var rpcErr *jsonrpc.RPCError
	if cursor != "" && errors.As(err, &rpcErr) && rpcErr.Code == -32602 {
		// A stale cursor must never cause a new conversation or truncate replay.
		return client.RestoreSession(ctx, method, id, cwd, nil, instructions, "")
	}
	return err
}

func readACPInstructions(profile acp.AgentProfile, override string) (string, error) {
	if profile != acp.AgentProfileCodex && profile != acp.AgentProfileClaude {
		return "", nil
	}
	path := override
	if path == "" {
		path = acp.ProfileInstructionsPath
	}
	file, err := os.Open(path)
	if override == "" && os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("open ACP instructions: %w", err)
	}
	defer func() { _ = file.Close() }()
	text, err := io.ReadAll(io.LimitReader(file, acp.MaxCustomInstructionsBytes+1))
	if err != nil {
		return "", fmt.Errorf("read ACP instructions: %w", err)
	}
	if len(text) > acp.MaxCustomInstructionsBytes {
		return "", fmt.Errorf("ACP instructions exceed %d bytes", acp.MaxCustomInstructionsBytes)
	}
	return string(text), nil
}
