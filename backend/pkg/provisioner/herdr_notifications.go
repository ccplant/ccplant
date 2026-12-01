package provisioner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const herdrNotificationBridgeName = "ccplant-session-agent"
const herdrNotificationBridgeLabel = "ccplant.system=notification-bridge"
const localAgentRequestTimeout = 30 * time.Second
const herdrChildWaitTimeout = 60 * time.Second
const herdrChildWaitRetryDelay = time.Second

type herdrTerminal struct {
	Address string `json:"address"`
	State   string `json:"state"`
}

type herdrChildWaitResult struct {
	Children []herdrChildWaitChild `json:"children"`
}

type herdrChildWaitChild struct {
	Ended    bool   `json:"ended"`
	Status   string `json:"status"`
	Terminal string `json:"terminal"`
	Turn     uint64 `json:"turn"`
}

type herdrBridgeEvent struct {
	message string
	err     error
	done    bool
}

func ensureHerdrNotificationBridge(ctx context.Context, env []string, agentType, agentSocket string) (string, error) {
	if terminal, err := getHerdrNotificationBridge(ctx, env); err == nil {
		if terminal.State == "live" && strings.TrimSpace(terminal.Address) != "" {
			label := exec.CommandContext(ctx, "hc", "label", terminal.Address, herdrNotificationBridgeLabel)
			label.Env = env
			if output, err := label.CombinedOutput(); err != nil {
				return "", fmt.Errorf("label existing hc notification bridge: %w: %s", err, strings.TrimSpace(string(output)))
			}
			return terminal.Address, nil
		}
		// Finished terminals retain their names until removed. Clear a stale
		// bridge so the replacement can keep using the stable session name.
		rm := exec.CommandContext(ctx, "hc", "rm", herdrNotificationBridgeName)
		rm.Env = env
		if output, err := rm.CombinedOutput(); err != nil {
			return "", fmt.Errorf("remove stale hc notification bridge: %w: %s", err, strings.TrimSpace(string(output)))
		}
	}

	cmd := exec.CommandContext(ctx,
		"hc", "--json", "run", "--bg",
		"--name", herdrNotificationBridgeName,
		"--label", herdrNotificationBridgeLabel,
		"--no-notify",
		environmentValue(env, "CCPLANT_BINARY_PATH", "ccplant"),
		"agent-provisioner", "hc-notification-bridge",
		"--agent-type", agentType,
		"--agent-socket", agentSocket,
	)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("run hc notification bridge: %w: %s", err, strings.TrimSpace(string(output)))
	}
	var terminal herdrTerminal
	if err := json.Unmarshal(output, &terminal); err != nil {
		return "", fmt.Errorf("decode hc notification bridge: %w", err)
	}
	if strings.TrimSpace(terminal.Address) == "" {
		return "", fmt.Errorf("hc notification bridge returned no terminal address")
	}
	return terminal.Address, nil
}

func environmentValue(env []string, key, fallback string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			if value := strings.TrimSpace(strings.TrimPrefix(env[i], prefix)); value != "" {
				return value
			}
			return fallback
		}
	}
	return fallback
}

// RunHerdrNotificationBridge forwards hc parent notes directly to the local
// agent API, using ACP session/prompt for ACP-backed agents.
func RunHerdrNotificationBridge(ctx context.Context, input io.Reader, output io.Writer, agentType, agentSocket string) error {
	if _, err := fmt.Fprint(output, "\033]7501;state=working:app=ccplant-hc-bridge\033\\"); err != nil {
		return err
	}
	bridgeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan herdrBridgeEvent, 64)
	go scanHerdrParentNotes(bridgeCtx, input, events)
	if strings.TrimSpace(os.Getenv("HC_TERMINAL_ID")) != "" {
		go watchHerdrChildCompletions(bridgeCtx, runHerdrChildWait, events)
	}

	sequence := 0
	for {
		var event herdrBridgeEvent
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event = <-events:
		}
		if event.done {
			return event.err
		}
		if event.err != nil {
			_, _ = fmt.Fprintf(output, "hc completion watch failed: %v\n", event.err)
			continue
		}
		message := strings.TrimSpace(event.message)
		if message == "" {
			continue
		}
		sequence++
		payload, _ := json.Marshal(map[string]string{"content": message})
		commandCtx, cancel := context.WithTimeout(ctx, localAgentRequestTimeout)
		err := executeControlCommandAtBase(commandCtx, unixSocketHTTPClient(agentSocket), localAgentControlType(agentType), controlCommand{
			ID:      fmt.Sprintf("hc-notification-%d", sequence),
			Type:    "prompt",
			Payload: payload,
		}, "http://unix")
		cancel()
		if err != nil {
			_, _ = fmt.Fprintf(output, "hc notification delivery failed: %v\n", err)
		}
	}
}

func scanHerdrParentNotes(ctx context.Context, input io.Reader, events chan<- herdrBridgeEvent) {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		select {
		case events <- herdrBridgeEvent{message: scanner.Text()}:
		case <-ctx.Done():
			return
		}
	}
	select {
	case events <- herdrBridgeEvent{err: scanner.Err(), done: true}:
	case <-ctx.Done():
	}
}

func runHerdrChildWait(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "hc", "--json", "wait", "--children", "any", "--timeout", fmt.Sprint(int(herdrChildWaitTimeout.Seconds())))
	return cmd.CombinedOutput()
}

func watchHerdrChildCompletions(
	ctx context.Context,
	wait func(context.Context) ([]byte, error),
	events chan<- herdrBridgeEvent,
) {
	notified := make(map[string]uint64)
	for {
		output, err := wait(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			select {
			case events <- herdrBridgeEvent{err: fmt.Errorf("hc wait: %w: %s", err, strings.TrimSpace(string(output)))}:
			case <-ctx.Done():
				return
			}
			if !waitHerdrChildRetry(ctx) {
				return
			}
			continue
		}
		messages, err := herdrCompletionMessages(output, notified)
		if err != nil {
			select {
			case events <- herdrBridgeEvent{err: err}:
			case <-ctx.Done():
				return
			}
			if !waitHerdrChildRetry(ctx) {
				return
			}
			continue
		}
		for _, message := range messages {
			select {
			case events <- herdrBridgeEvent{message: message}:
			case <-ctx.Done():
				return
			}
		}
		if len(messages) == 0 && !waitHerdrChildRetry(ctx) {
			return
		}
	}
}

func waitHerdrChildRetry(ctx context.Context) bool {
	timer := time.NewTimer(herdrChildWaitRetryDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func herdrCompletionMessages(output []byte, notified map[string]uint64) ([]string, error) {
	var result herdrChildWaitResult
	if err := json.Unmarshal(output, &result); err != nil {
		return nil, fmt.Errorf("decode hc child wait: %w", err)
	}
	messages := make([]string, 0, len(result.Children))
	for _, child := range result.Children {
		if !child.Ended || child.Turn == 0 || strings.TrimSpace(child.Terminal) == "" {
			continue
		}
		if child.Status != "done" && child.Status != "idle" {
			continue
		}
		if child.Turn <= notified[child.Terminal] {
			continue
		}
		notified[child.Terminal] = child.Turn
		messages = append(messages, fmt.Sprintf(
			"<hc from=\"%s\">Child task completed (turn %d, status %s). Read the result with: hc read %s --lines 120</hc>",
			child.Terminal, child.Turn, child.Status, child.Terminal,
		))
	}
	return messages, nil
}

func localAgentControlType(agentType string) string {
	switch agentType {
	case "pi", "cursor":
		return agentType + "-acp"
	default:
		return agentType
	}
}

func getHerdrNotificationBridge(ctx context.Context, env []string) (herdrTerminal, error) {
	cmd := exec.CommandContext(ctx, "hc", "--json", "get", herdrNotificationBridgeName)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		return herdrTerminal{}, err
	}
	var terminal herdrTerminal
	if err := json.Unmarshal(output, &terminal); err != nil {
		return herdrTerminal{}, err
	}
	return terminal, nil
}
