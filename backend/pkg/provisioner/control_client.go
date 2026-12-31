package provisioner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/pkg/proxybinary"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

var (
	errSessionSetupInProgress = errors.New("session state checkpoint rejected: session setup has not completed")
	errSessionSetupFailed     = errors.New("session state checkpoint rejected: session setup failed before session state was restored")
	errSessionNotIdle         = errors.New("session suspension rejected: runtime is busy or idle status is unavailable")
)

func herdrParkMarkerPath() string {
	return filepath.Join(os.TempDir(), "agentapi-herdr-parked")
}

func sessionSetupCheckpointError(sessionID string) error {
	if sessionID == "" {
		return nil
	}
	if _, err := os.Stat(sessionRestoreMarkerPath(sessionID)); !os.IsNotExist(err) {
		return nil
	}
	// Direct allocation uses the allocated runtime ID in AGENTAPI_SESSION_ID,
	// while provisioning deliberately keys its marker by the public proxy ID.
	// A workload Pod owns one provisioner, so its single completion marker is
	// the authoritative setup fence even when those IDs differ.
	if matches, err := filepath.Glob(filepath.Join(os.TempDir(), sessionRestoreMarkerPrefix+"*")); err == nil && len(matches) == 1 {
		return nil
	}
	if _, err := os.Stat(sessionProvisionAbortedMarkerPath(sessionID)); err == nil {
		return errSessionSetupFailed
	}
	if matches, err := filepath.Glob(filepath.Join(os.TempDir(), sessionProvisionAbortedMarkerPrefix+"*")); err == nil && len(matches) == 1 {
		return errSessionSetupFailed
	}
	return errSessionSetupInProgress
}

func sessionSetupCheckpointReason(err error) string {
	switch {
	case errors.Is(err, errSessionSetupInProgress):
		return "setup_in_progress"
	case errors.Is(err, errSessionSetupFailed):
		return "setup_failed"
	}
	return ""
}

type controlCommand struct {
	runtime     *sessionsettings.ParentRuntimeConfig
	confirmIdle func(context.Context) bool
	ID          string          `json:"id"`
	StreamID    string          `json:"stream_id"`
	Type        string          `json:"type"`
	Payload     json.RawMessage `json:"payload"`
}

type controlCommandResponse struct {
	Commands   []controlCommand `json:"commands"`
	NextCursor string           `json:"next_cursor"`
}

type controlEvent struct {
	ID              string      `json:"id"`
	Type            string      `json:"type"`
	CommandID       string      `json:"command_id,omitempty"`
	CommandStreamID string      `json:"command_stream_id,omitempty"`
	Payload         interface{} `json:"payload,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
}

func runSessionControlClient(ctx context.Context, client *http.Client, cfg PullClientConfig, agentType func() string) {
	localClient := unixSocketHTTPClient(localAgentSocketPath())
	cursorPath := os.Getenv("SESSION_CONTROL_CURSOR_FILE")
	if cursorPath == "" {
		cursorPath = isolatedRuntimePath(".agentapi-session-control-cursor", "/workspace/.agentapi-session-control-cursor")
	}
	cursorBytes, _ := os.ReadFile(cursorPath)
	cursor := strings.TrimSpace(string(cursorBytes))
	if cursor == "" {
		cursor = "0-0"
	}
	go forwardRuntimeEvents(ctx, client, localClient, cfg)

	for ctx.Err() == nil {
		commands, err := pollControlCommands(ctx, client, cfg, cursor)
		if err != nil {
			log.Printf("[SESSION_CONTROL] Command poll failed: %v", err)
			sleepOrDone(ctx, 5*time.Second)
			continue
		}
		for _, command := range commands {
			err := executeControlCommand(ctx, localClient, agentType(), command)
			eventType := "command_completed"
			payload := map[string]string{}
			if err != nil {
				eventType = "command_failed"
				payload["error"] = err.Error()
				if reason := sessionSetupCheckpointReason(err); reason != "" {
					payload["reason"] = reason
				}
			}
			cursor = command.StreamID
			if err := persistControlCursor(cursorPath, cursor); err != nil {
				log.Printf("[SESSION_CONTROL] Failed to persist cursor: %v", err)
			}
			result := controlEvent{ID: uuid.NewString(), Type: eventType, CommandID: command.ID, CommandStreamID: command.StreamID, Payload: payload, CreatedAt: time.Now().UTC()}
			for ctx.Err() == nil {
				if postErr := postControlEvents(ctx, client, cfg, []controlEvent{result}); postErr == nil {
					break
				} else {
					log.Printf("[SESSION_CONTROL] Failed to report command %s result: %v", command.ID, postErr)
					sleepOrDone(ctx, 5*time.Second)
				}
			}
		}
	}
}

func pollControlCommands(ctx context.Context, client *http.Client, cfg PullClientConfig, cursor string) ([]controlCommand, error) {
	u, err := url.Parse(cfg.ProxyURL + "/internal/session-control/" + url.PathEscape(cfg.SessionID) + "/commands")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("after", cursor)
	q.Set("wait", "30s")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	authorizeControlRequest(req, cfg)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("command poll returned HTTP %d", resp.StatusCode)
	}
	var body controlCommandResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return body.Commands, nil
}

func executeControlCommand(ctx context.Context, client *http.Client, agentType string, command controlCommand) error {
	return executeControlCommandAtBase(ctx, client, agentType, command, "http://unix")
}

func executeControlCommandAtBase(ctx context.Context, client *http.Client, agentType string, command controlCommand, localBase string) error {
	var endpoint string
	var payload interface{}
	switch command.Type {
	case "prompt":
		var prompt struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(command.Payload, &prompt); err != nil {
			return err
		}
		if strings.Contains(agentType, "acp") {
			sessionID, err := localACPSessionID(ctx, client, localBase)
			if err != nil {
				return err
			}
			endpoint = localBase + "/rpc"
			payload = map[string]interface{}{"jsonrpc": "2.0", "id": command.ID, "method": "session/prompt", "params": map[string]interface{}{"sessionId": sessionID, "prompt": []map[string]string{{"type": "text", "text": prompt.Content}}}}
		} else {
			endpoint = localBase + "/message"
			payload = map[string]string{"content": prompt.Content, "type": "user"}
		}
	case "cancel":
		endpoint = localBase + "/action"
		payload = map[string]string{"action": "stop_agent"}
		if strings.Contains(agentType, "acp") {
			sessionID, err := localACPSessionID(ctx, client, localBase)
			if err != nil {
				return err
			}
			endpoint = localBase + "/rpc"
			payload = map[string]interface{}{"jsonrpc": "2.0", "id": command.ID, "method": "session/cancel", "params": map[string]string{"sessionId": sessionID}}
		}
	case "checkpoint_session_state":
		binary := proxybinary.Resolve(os.Getenv(proxybinary.EnvName))
		cmd := exec.CommandContext(ctx, binary, "client", "backup-session-state")
		cmd.Env = append(os.Environ(), "AGENTAPI_REQUIRE_SESSION_STATE_BACKUP=1", "AGENTAPI_AGENT_TYPE="+agentType)
		var checkpoint struct {
			SnapshotID string `json:"snapshot_id"`
			ParkHerdr  bool   `json:"park_herdr"`
		}
		_ = json.Unmarshal(command.Payload, &checkpoint)
		if err := sessionSetupCheckpointError(os.Getenv("AGENTAPI_SESSION_ID")); err != nil {
			return err
		}
		if checkpoint.ParkHerdr && command.confirmIdle != nil && !command.confirmIdle(ctx) {
			return errSessionNotIdle
		}
		if checkpoint.SnapshotID != "" {
			cmd.Env = append(cmd.Env, "AGENTAPI_SESSION_TEMPLATE_SNAPSHOT_ID="+checkpoint.SnapshotID)
			if command.runtime != nil && command.runtime.Enabled {
				data, err := json.Marshal(command.runtime)
				if err != nil {
					return err
				}
				cmd.Stdin = bytes.NewReader(data)
				cmd.Env = append(cmd.Env, "CCPLANT_RUNTIME_FROM_STDIN=1")
			}
		}
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("backup session state: %w: %s", err, strings.TrimSpace(string(output)))
		}
		if checkpoint.ParkHerdr {
			// A new turn or terminal may have started during the backup. The
			// park marker itself disables the local terminal list endpoint.
			if command.confirmIdle != nil && !command.confirmIdle(ctx) {
				return errSessionNotIdle
			}
			marker := herdrParkMarkerPath()
			if err := os.WriteFile(marker, []byte("parked\n"), 0o600); err != nil {
				return fmt.Errorf("mark herdr terminals parked: %w", err)
			}
			list := exec.CommandContext(ctx, "hc", "ls")
			output, err := list.Output()
			if err != nil {
				_ = os.Remove(marker)
				return fmt.Errorf("list herdr terminals before parking: %w", err)
			}
			var terminals struct {
				Terminals []struct {
					Address string `json:"address"`
				} `json:"terminals"`
			}
			if err := json.Unmarshal(output, &terminals); err != nil {
				_ = os.Remove(marker)
				return fmt.Errorf("decode herdr terminals before parking: %w", err)
			}
			for _, terminal := range terminals.Terminals {
				if terminal.Address == "" {
					continue
				}
				keep := exec.CommandContext(ctx, "hc", "keep", terminal.Address)
				if output, err := keep.CombinedOutput(); err != nil {
					_ = os.Remove(marker)
					return fmt.Errorf("keep herdr terminal %s before parking: %w: %s", terminal.Address, err, strings.TrimSpace(string(output)))
				}
			}
			park := exec.CommandContext(ctx, "hc", "server", "stop")
			if output, err := park.CombinedOutput(); err != nil {
				_ = os.Remove(marker)
				return fmt.Errorf("park herdr terminals: %w: %s", err, strings.TrimSpace(string(output)))
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported command type %q", command.Type)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	telemetry.InjectHTTP(ctx, req)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("local command returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func localACPSessionID(ctx context.Context, client *http.Client, base string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/session", nil)
	if err != nil {
		return "", err
	}
	telemetry.InjectHTTP(ctx, req)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck
	var body struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	if body.SessionID == "" {
		return "", fmt.Errorf("local ACP session ID is empty")
	}
	return body.SessionID, nil
}

func postControlEvents(ctx context.Context, client *http.Client, cfg PullClientConfig, events []controlEvent) error {
	data, err := json.Marshal(map[string]interface{}{"events": events})
	if err != nil {
		return err
	}
	path := "/internal/session-control/" + url.PathEscape(cfg.SessionID) + "/events"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.ProxyURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	authorizeControlRequest(req, cfg)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("event upload returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func authorizeControlRequest(req *http.Request, cfg PullClientConfig) {
	req.Header.Set("Authorization", "Bearer "+cfg.SessionControlToken)
}

func forwardRuntimeEvents(ctx context.Context, client, localClient *http.Client, cfg PullClientConfig) {
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/events", nil)
		if err == nil {
			req.Header.Set("Accept", "text/event-stream")
			resp, requestErr := localClient.Do(req)
			if requestErr == nil && resp.StatusCode == http.StatusOK {
				scanRuntimeEventStream(ctx, resp.Body, client, cfg)
				_ = resp.Body.Close()
			} else if resp != nil {
				_ = resp.Body.Close()
			}
		}
		sleepOrDone(ctx, 2*time.Second)
	}
}

func scanRuntimeEventStream(ctx context.Context, body io.Reader, client *http.Client, cfg PullClientConfig) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if raw == "" {
			continue
		}
		if err := postControlEvents(ctx, client, cfg, []controlEvent{{ID: uuid.NewString(), Type: "runtime_event", Payload: map[string]string{"data": raw}, CreatedAt: time.Now().UTC()}}); err != nil {
			return
		}
	}
}

func persistControlCursor(path, cursor string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(cursor+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
