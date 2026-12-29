package provisioner

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/pkg/heartbeat"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

type directRuntimeWorker struct {
	server         *Server
	heartbeat      heartbeat.Observer
	cfg            *sessionsettings.ParentRuntimeConfig
	client         *http.Client
	agentURL       string
	provisionerURL string
	instanceID     string
	active         sync.Map
}

var (
	errDirectRuntimeFenced       = errors.New("direct runtime generation fenced")
	errDirectRuntimeUnauthorized = errors.New("direct runtime credential rejected")
)

var directRuntimeReadyPollInterval = time.Second

const directRuntimeStatusRefreshInterval = 5 * time.Second

const directRuntimeAgentHost = "agent.local"
const directRuntimeProvisionerHost = "provisioner.local"

type directRuntimeTransport struct {
	upstream    http.RoundTripper
	agent       http.RoundTripper
	provisioner http.RoundTripper
}

func (t *directRuntimeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == directRuntimeAgentHost {
		return t.agent.RoundTrip(req)
	}
	if req.URL.Host == directRuntimeProvisionerHost && t.provisioner != nil {
		return t.provisioner.RoundTrip(req)
	}
	return t.upstream.RoundTrip(req)
}

func runDirectRuntimeClient(ctx context.Context, transport http.RoundTripper, cfg *sessionsettings.ParentRuntimeConfig, instanceID string, provisionerPort int, server *Server) {
	if cfg == nil || !cfg.Enabled || cfg.Endpoint == "" || cfg.SessionID == "" || cfg.Token == "" || cfg.Generation <= 0 {
		return
	}
	w := newDirectRuntimeWorker(transport, cfg, instanceID, provisionerPort)
	w.server = server
	go w.reportStatus(ctx)
	w.run(ctx)
}

func newDirectRuntimeWorker(transport http.RoundTripper, cfg *sessionsettings.ParentRuntimeConfig, instanceID string, provisionerPort int) *directRuntimeWorker {
	if transport == nil {
		transport = http.DefaultTransport
	}
	if provisionerPort <= 0 {
		provisionerPort = 9001
	}
	agentSocket := localAgentSocketPath()
	agentTransport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", agentSocket)
	}}
	provisionerURL := fmt.Sprintf("http://127.0.0.1:%d", provisionerPort)
	var provisionerTransport http.RoundTripper
	if provisionerSocket := strings.TrimSpace(os.Getenv("PROVISIONER_LOCAL_SOCKET")); provisionerSocket != "" {
		provisionerURL = "http://" + directRuntimeProvisionerHost
		provisionerTransport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", provisionerSocket)
		}}
	}
	return &directRuntimeWorker{
		cfg:            cfg,
		client:         &http.Client{Transport: &directRuntimeTransport{upstream: transport, agent: agentTransport, provisioner: provisionerTransport}},
		agentURL:       "http://" + directRuntimeAgentHost,
		provisionerURL: provisionerURL,
		instanceID:     instanceID,
	}
}

type directRuntimeStatus struct {
	Status         string `json:"status,omitempty"`
	InitialOutcome string `json:"initial_outcome,omitempty"`
}

// Only the status loop owns this state. A prompt may finish between two
// identical status samples, and agent restarts can erase an unacknowledged result.
type directRuntimeStatusProgress struct {
	previous     directRuntimeStatus
	lastPostedAt time.Time
	pending      string
	acknowledged bool
}

func (w *directRuntimeWorker) reportStatus(ctx context.Context) {
	var progress directRuntimeStatusProgress
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := w.reportStatusOnce(ctx, &progress, time.Now()); err != nil {
			log.Printf("[DIRECT_RUNTIME] status push failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *directRuntimeWorker) reportStatusOnce(ctx context.Context, progress *directRuntimeStatusProgress, now time.Time) error {
	status := w.localRuntimeStatus(ctx)
	if w.server != nil && w.cfg != nil && w.cfg.SessionID != "" && status.InitialOutcome == "" {
		w.server.mu.RLock()
		failed := w.server.failedInitialSession == w.cfg.SessionID
		w.server.mu.RUnlock()
		if failed {
			status.InitialOutcome = "failed"
		}
	}
	// While the agent is unavailable, retry only the observed outcome. A
	// cached status could overwrite a more recent suspension on the parent.
	if status.Status == "" && progress.pending == "" && (status.InitialOutcome == "" || progress.acknowledged) {
		return nil
	}
	if !progress.acknowledged && progress.pending == "" {
		progress.pending = status.InitialOutcome
	}
	status.InitialOutcome = progress.pending
	// Refreshes heal coarser writes from manager heartbeats or proxied /status
	// reads. An older parent may accept status without acknowledging the outcome.
	// Retry it on the same refresh cadence, without generating extra traffic.
	changed := status.Status != "" && status.Status != progress.previous.Status
	if !changed && status.InitialOutcome == progress.previous.InitialOutcome && now.Sub(progress.lastPostedAt) < directRuntimeStatusRefreshInterval {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, directRuntimeStatusRefreshInterval)
	defer cancel()
	acked, err := w.postStatus(ctx, status)
	if err != nil && status.Status != "" {
		return err
	}
	// Old parents reject outcome-only retries. Rate-limit those failures too
	// until a fresh local status becomes available.
	if acked {
		progress.acknowledged = true
		progress.pending = ""
		status.InitialOutcome = ""
	}
	progress.previous = status
	progress.lastPostedAt = now
	return err
}

func (w *directRuntimeWorker) localStatus(ctx context.Context) string {
	return w.localRuntimeStatus(ctx).Status
}

func (w *directRuntimeWorker) localRuntimeStatus(ctx context.Context) directRuntimeStatus {
	provisionerStatus := w.readLocalStatus(ctx, w.provisionerURL+"/status", true).Status
	// Provisioner lifecycle states are internal vocabulary. The parent accepts
	// only public session states, so report both pre-start phases as starting
	// instead of repeatedly pushing values it must reject with HTTP 503.
	if provisionerStatus == string(StatusPending) || provisionerStatus == string(StatusProvisioning) {
		return directRuntimeStatus{Status: "starting"}
	}
	if provisionerStatus == "paused" || provisionerStatus == string(statusStopping) {
		return directRuntimeStatus{}
	}
	if provisionerStatus != string(StatusReady) {
		return directRuntimeStatus{Status: provisionerStatus}
	}

	// Once provisioning has completed, the provisioner remains "ready" for the
	// lifetime of the process. The user-visible session status must instead come
	// from agentapi, which changes between "running" and "stable" for each turn.
	// If agentapi is briefly unavailable, do not replace the last known runtime
	// status with the coarser provisioner state; the next one-second poll retries.
	status := w.readLocalStatus(ctx, w.agentURL+"/status?completion=1", false)
	if status.Status == "stable" && w.hasRunningHerdrTerminal(ctx) {
		status.Status = "running"
	}
	return status
}

// hasRunningHerdrTerminal keeps the public session busy while work delegated
// through hc is still in progress. terminal.list with all=false only returns
// live terminals. Plain programs do not publish an agent status, while coding
// agents explicitly report idle/done once their turn has finished.
func (w *directRuntimeWorker) hasRunningHerdrTerminal(ctx context.Context) bool {
	body := bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"terminal.list","params":{"all":false}}`)
	reqCtx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, w.provisionerURL+"/herdr/rpc", body)
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var result struct {
		Result struct {
			Terminals []struct {
				State  string            `json:"state"`
				Labels map[string]string `json:"labels"`
				Status *struct {
					State string `json:"state"`
				} `json:"status"`
			} `json:"terminals"`
		} `json:"result"`
	}
	if json.NewDecoder(resp.Body).Decode(&result) != nil {
		return false
	}
	for _, terminal := range result.Result.Terminals {
		if terminal.Labels["ccplant.system"] == "notification-bridge" {
			continue
		}
		if terminal.State != "" && terminal.State != "live" {
			continue
		}
		if terminal.Status == nil || terminal.Status.State == "working" || terminal.Status.State == "blocked" {
			return true
		}
	}
	return false
}

func (w *directRuntimeWorker) readLocalStatus(ctx context.Context, endpoint string, allowStructuredError bool) directRuntimeStatus {
	reqCtx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return directRuntimeStatus{}
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return directRuntimeStatus{}
	}
	defer func() { _ = resp.Body.Close() }()
	// The provisioner intentionally returns HTTP 500 together with a structured
	// StatusError response. Preserve that terminal state so the parent session
	// does not remain "starting" (or become "active" from pod readiness alone).
	if resp.StatusCode/100 != 2 && (!allowStructuredError || resp.StatusCode != http.StatusInternalServerError) {
		return directRuntimeStatus{}
	}
	var result struct {
		Status             string `json:"status"`
		InitialOutcome     string `json:"initial_outcome"`
		CompletionDelivery string `json:"completion_delivery"`
	}
	if json.NewDecoder(resp.Body).Decode(&result) != nil {
		return directRuntimeStatus{}
	}
	if resp.StatusCode == http.StatusInternalServerError && result.Status != string(StatusError) {
		return directRuntimeStatus{}
	}
	status := directRuntimeStatus{Status: result.Status}
	// Only a healthy agent response can establish support. Provisioner errors
	// and transient agent failures carry no information about the first prompt.
	if allowStructuredError || resp.StatusCode != http.StatusOK || result.Status == "" {
		return status
	}
	if result.CompletionDelivery != "v1" {
		if result.Status == "stable" || result.Status == "running" {
			status.InitialOutcome = "unsupported"
		}
	} else {
		switch result.InitialOutcome {
		case "completed", "failed", "cancelled", "interrupted":
			status.InitialOutcome = result.InitialOutcome
		}
	}
	return status
}

func (w *directRuntimeWorker) postStatus(ctx context.Context, status directRuntimeStatus) (bool, error) {
	raw, _ := json.Marshal(status)
	u := strings.TrimRight(w.cfg.Endpoint, "/") + "/internal/session-runtime/" + url.PathEscape(w.cfg.SessionID) + "/status?generation=" + fmt.Sprintf("%d", w.cfg.Generation)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	w.authorize(req)
	resp, err := w.client.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return false, fmt.Errorf("status push returned HTTP %d%s", resp.StatusCode, responseErrorDetail(resp.Body))
	}
	return status.InitialOutcome != "" && resp.Header.Get("X-CCPlant-Completion-Ack") == status.InitialOutcome, nil
}

// responseErrorDetail returns the parent's error message so a rejected push is
// diagnosable from the Session Pod log alone. Status codes such as 503 are used
// for several distinct failures on the parent side.
func responseErrorDetail(body io.Reader) string {
	raw, _ := io.ReadAll(io.LimitReader(body, 1024))
	detail := strings.TrimSpace(string(raw))
	var payload struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &payload) == nil {
		if payload.Message != "" {
			detail = payload.Message
		} else if payload.Error != "" {
			detail = payload.Error
		}
	}
	if detail == "" {
		return ""
	}
	return ": " + strconv.Quote(detail)
}

func (w *directRuntimeWorker) run(ctx context.Context) {
	cursorPath := filepath.Join(os.TempDir(), "agentapi-direct-runtime-cursor")
	data, _ := os.ReadFile(cursorPath)
	cursor := strings.TrimSpace(string(data))
	if cursor == "" {
		cursor = "0-0"
	}
	backoff := time.Second
	for ctx.Err() == nil {
		requests, next, err := w.poll(ctx, cursor)
		if err != nil {
			if errors.Is(err, errDirectRuntimeFenced) {
				log.Printf("[DIRECT_RUNTIME] stopping runtime worker: %v", err)
				return
			}
			// Authentication can fail briefly while the parent proxy is rolling out
			// and its route/settings repositories are not ready yet.  The runtime
			// token is still fenced by generation, so retrying a rejected credential
			// is safe; a genuinely stale runtime will eventually receive Conflict
			// once the authoritative route is available.
			w.sleepWithJitter(ctx, backoff)
			backoff = minDuration(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		for _, request := range requests {
			if request.CancelRequestID != "" {
				if value, ok := w.active.Load(request.CancelRequestID); ok {
					value.(context.CancelFunc)()
				}
				_ = w.postFrames(ctx, []core.ResponseFrame{{ID: uuid.NewString(), RequestID: request.ID, CommandStreamID: request.StreamID, Status: http.StatusNoContent, Done: true, CreatedAt: time.Now().UTC()}})
				continue
			}
			// A slow agent endpoint (for example a message request waiting on an
			// upstream model) must not block status, cancellation, or other HTTP
			// traffic for the session.
			go w.execute(ctx, request)
		}
		if next != "" {
			cursor = next
			if err := persistDirectRuntimeCursor(cursorPath, cursor); err != nil {
				log.Printf("[DIRECT_RUNTIME] persist cursor failed: %v", err)
			}
		}
	}
}

func (w *directRuntimeWorker) poll(ctx context.Context, cursor string) ([]core.Command, string, error) {
	started := time.Now()
	pollCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	query := url.Values{
		"after":       {cursor},
		"wait":        {"30s"},
		"count":       {"100"},
		"generation":  {strconv.FormatInt(w.cfg.Generation, 10)},
		"instance_id": {w.instanceID},
	}
	endpoint := strings.TrimRight(w.cfg.Endpoint, "/") + "/internal/session-runtime/" + url.PathEscape(w.cfg.SessionID) + "/requests?" + query.Encode()
	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, endpoint, nil)
	if err == nil {
		w.authorize(req)
	}
	var result struct {
		Requests   []core.Command `json:"requests"`
		NextCursor string         `json:"next_cursor"`
	}
	status, err := w.heartbeat.Send(ctx, w.client, req, err, heartbeat.RuntimePoll, w.cfg.SessionID, started, &result)
	switch status {
	case http.StatusNoContent:
		return nil, cursor, err
	case http.StatusConflict:
		return nil, cursor, errDirectRuntimeFenced
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, cursor, errDirectRuntimeUnauthorized
	}
	if err != nil {
		return nil, cursor, err
	}

	return result.Requests, result.NextCursor, nil
}

func (w *directRuntimeWorker) execute(ctx context.Context, command core.Command) {
	commandCtx, cancel := context.WithCancel(ctx)
	if !command.Deadline.IsZero() {
		commandCtx, cancel = context.WithDeadline(ctx, command.Deadline)
	}
	w.active.Store(command.ID, context.CancelFunc(cancel))
	defer func() {
		w.active.Delete(command.ID)
		cancel()
	}()
	commandCtx = telemetry.ExtractHTTP(commandCtx, http.Header(command.Headers))
	queueDelay := time.Since(command.CreatedAt)
	_ = telemetry.LoggedOperationErr(commandCtx, "provisioner.DirectRuntime.ExecuteCommand", func(operationCtx context.Context) error {
		w.executeRequest(operationCtx, command)
		return nil
	}, telemetry.String("session.id", command.SessionID), telemetry.String("session.command_id", command.ID),
		telemetry.String("session.command_path", command.Path), telemetry.Int64("session.queue_delay_ms", queueDelay.Milliseconds()))
}

func (w *directRuntimeWorker) executeRequest(commandCtx context.Context, command core.Command) {
	if command.Path == core.RuntimeLifecyclePath {
		code := w.lifecycle(commandCtx, command)
		_ = w.postFrames(commandCtx, []core.ResponseFrame{{ID: uuid.NewString(), RequestID: command.ID, CommandStreamID: command.StreamID, Status: code, Done: true, CreatedAt: time.Now().UTC()}})
		return
	}
	if command.Method == http.MethodPost && (command.Path == "/internal/session-prompt" || command.Path == "/internal/session-interrupt-prompt") {
		// Direct runtime sessions expose an ACP bridge. Force the ACP prompt path
		// here instead of guessing an HTTP endpoint from the configured agent name.
		if err := w.waitUntilAgentReady(commandCtx, command.ID); err != nil {
			log.Printf("[DIRECT_RUNTIME] prompt %s was not delivered because the agent did not become ready: %v", command.ID, err)
			return
		}
		if command.Path == "/internal/session-interrupt-prompt" {
			if err := telemetry.LoggedOperationErr(commandCtx, "provisioner.DirectRuntime.CancelAgent", func(operationCtx context.Context) error {
				return executeControlCommandAtBase(operationCtx, w.client, "acp", controlCommand{ID: command.ID + "-cancel", Type: "cancel"}, w.agentURL)
			}, telemetry.String("session.command_id", command.ID)); err != nil {
				w.postExecutionError(commandCtx, command, err)
				return
			}
		}
		err := telemetry.LoggedOperationErr(commandCtx, "provisioner.DirectRuntime.DeliverPrompt", func(operationCtx context.Context) error {
			return executeControlCommandAtBase(operationCtx, w.client, "acp", controlCommand{ID: command.ID, Type: "prompt", Payload: command.Body}, w.agentURL)
		}, telemetry.String("session.command_id", command.ID), telemetry.String("session.id", command.SessionID))
		if err != nil {
			w.postExecutionError(commandCtx, command, err)
			return
		}
		_ = w.postFrames(commandCtx, []core.ResponseFrame{{ID: uuid.NewString(), RequestID: command.ID, CommandStreamID: command.StreamID, Sequence: 0, Status: http.StatusNoContent, Done: true, CreatedAt: time.Now().UTC()}})
		return
	}
	if command.Method == http.MethodPost && command.Path == "/internal/checkpoint-session-state" {
		query, _ := url.ParseQuery(command.RawQuery)
		payload, _ := json.Marshal(map[string]interface{}{
			"snapshot_id": query.Get("snapshot_id"),
			"park_herdr":  query.Get("park_herdr") == "true",
		})
		err := executeControlCommand(commandCtx, w.client, w.checkpointAgentType(commandCtx), controlCommand{Type: "checkpoint_session_state", Payload: payload, runtime: w.cfg})
		if status := sessionSetupCheckpointStatus(err); status != 0 {
			_ = w.postFrames(commandCtx, []core.ResponseFrame{{ID: uuid.NewString(), RequestID: command.ID, CommandStreamID: command.StreamID, Sequence: 0, Status: status, Done: true, CreatedAt: time.Now().UTC()}})
			return
		}
		if err != nil {
			w.postExecutionError(commandCtx, command, err)
			return
		}
		_ = w.postFrames(commandCtx, []core.ResponseFrame{{ID: uuid.NewString(), RequestID: command.ID, CommandStreamID: command.StreamID, Sequence: 0, Status: http.StatusNoContent, Done: true, CreatedAt: time.Now().UTC()}})
		return
	}
	targetBase := w.agentURL
	if command.Path == "/herdr/rpc" || command.Path == "/herdr/events" {
		targetBase = w.provisionerURL
	}
	path := command.Path
	sandbox := path == core.SandboxDomainsPath
	if sandbox {
		if w.cfg == nil || w.cfg.SessionID == "" || command.SessionID != w.cfg.SessionID || command.ManagerID != command.SessionID || command.RemoteSessionID == "" || command.SandboxGeneration <= 0 || command.SandboxGeneration != w.cfg.Generation || command.Method != http.MethodGet || command.RawQuery != "" || len(command.Body) != 0 || os.Getenv("PROVISIONER_TOKEN") == "" {
			w.postExecutionError(commandCtx, command, errors.New("sandbox domain authorization rejected"))
			return
		}
		targetBase, path = w.provisionerURL, "/sandbox-domains"
	}
	target := targetBase + path
	if command.RawQuery != "" {
		target += "?" + command.RawQuery
	}
	req, err := http.NewRequestWithContext(commandCtx, command.Method, target, bytes.NewReader(command.Body))
	if err != nil {
		w.postExecutionError(commandCtx, command, err)
		return
	}
	client := w.client
	if sandbox {
		req.Header.Set("Authorization", "Bearer "+os.Getenv("PROVISIONER_TOKEN"))
		client = &http.Client{Transport: w.client.Transport, Timeout: w.client.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	} else {
		req.Header = http.Header(command.Headers).Clone()
	}
	telemetry.InjectHTTP(commandCtx, req)
	upstreamStartedAt := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		w.postExecutionError(commandCtx, command, err)
		return
	}
	upstreamRespondedAt := time.Now()
	defer func() { _ = resp.Body.Close() }()

	sequence := int64(0)
	start := core.ResponseFrame{ID: uuid.NewString(), RequestID: command.ID, Sequence: sequence, Status: resp.StatusCode, Headers: map[string][]string(resp.Header.Clone()), CreatedAt: time.Now().UTC()}
	isEventStream := acceptsRuntimeEventStream(command.Headers) || strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	if isEventStream {
		start.CommandStreamID = command.StreamID
	}
	frames := []core.ResponseFrame{start}
	batchBytes := 0
	if isEventStream {
		if err := w.postFrames(commandCtx, frames); err != nil {
			return
		}
		frames = nil
	}
	frameSize := 64 * 1024
	if !isEventStream {
		// Ordinary history responses benefit from fewer JSON/base64 frames and a
		// single batched Redis append on the parent.
		frameSize = 512 * 1024
	}
	buffer := make([]byte, frameSize)
	for {
		n, readErr := resp.Body.Read(buffer)
		if !isEventStream && readErr == nil && n < len(buffer) {
			additional, fillErr := io.ReadFull(resp.Body, buffer[n:])
			n += additional
			readErr = fillErr
			if errors.Is(readErr, io.ErrUnexpectedEOF) {
				readErr = io.EOF
			}
		}
		if n > 0 {
			sequence++
			frame := core.ResponseFrame{ID: uuid.NewString(), RequestID: command.ID, Sequence: sequence, Body: append([]byte(nil), buffer[:n]...), CreatedAt: time.Now().UTC()}
			frames = append(frames, frame)
			batchBytes += n
		}
		if readErr != nil {
			upstreamCompletedAt := time.Now()
			sequence++
			frame := core.ResponseFrame{ID: uuid.NewString(), RequestID: command.ID, CommandStreamID: command.StreamID, Sequence: sequence, Done: true, UpstreamTTFBMS: upstreamRespondedAt.Sub(upstreamStartedAt).Milliseconds(), UpstreamReadMS: upstreamCompletedAt.Sub(upstreamRespondedAt).Milliseconds(), CreatedAt: time.Now().UTC()}
			if readErr != io.EOF {
				frame.Error = readErr.Error()
			}
			frames = append(frames, frame)
			uploadCtx, uploadCancel := context.WithTimeout(context.WithoutCancel(commandCtx), 2*time.Minute)
			_ = w.postFrames(uploadCtx, frames)
			uploadCancel()
			return
		}
		// Ordinary JSON responses are normally one small read. Send their status,
		// body, and completion frames in one upstream request instead of paying
		// three outbound round trips. Bound batches for unusually large bodies.
		if isEventStream || batchBytes >= 512*1024 {
			if err := w.postFrames(commandCtx, frames); err != nil {
				return
			}
			frames = nil
			batchBytes = 0
		}
	}
}

func (w *directRuntimeWorker) waitUntilAgentReady(ctx context.Context, commandID string) error {
	ticker := time.NewTicker(directRuntimeReadyPollInterval)
	defer ticker.Stop()
	held := false
	for {
		if w.readLocalStatus(ctx, w.provisionerURL+"/status", true).Status == string(StatusReady) {
			return nil
		}
		if !held {
			held = true
			log.Printf("[DIRECT_RUNTIME] holding prompt %s until the agent is ready", commandID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (w *directRuntimeWorker) checkpointAgentType(ctx context.Context) string {
	if agentType := strings.TrimSpace(os.Getenv("AGENTAPI_AGENT_TYPE")); agentType != "" {
		return agentType
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.provisionerURL+"/status", nil)
	if err != nil {
		return ""
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var status struct {
		AgentType string `json:"agent_type"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&status) != nil {
		return ""
	}
	return status.AgentType
}

func sessionSetupCheckpointStatus(err error) int {
	switch sessionSetupCheckpointReason(err) {
	case "setup_in_progress":
		return http.StatusTooEarly
	case "setup_failed":
		return http.StatusFailedDependency
	}
	return 0
}

func (w *directRuntimeWorker) postExecutionError(ctx context.Context, command core.Command, err error) {
	log.Printf("[DIRECT_RUNTIME] command %s %s failed for session %s: %v", command.Method, command.Path, command.SessionID, err)
	_ = w.postFrames(ctx, []core.ResponseFrame{{ID: uuid.NewString(), RequestID: command.ID, CommandStreamID: command.StreamID, Sequence: 0, Status: http.StatusBadGateway, Error: err.Error(), Done: true, CreatedAt: time.Now().UTC()}})
}

func (w *directRuntimeWorker) postFrames(ctx context.Context, frames []core.ResponseFrame) error {
	body, err := json.Marshal(map[string]interface{}{"frames": frames})
	if err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimRight(w.cfg.Endpoint, "/") + "/internal/session-runtime/" + url.PathEscape(w.cfg.SessionID) + "/frames")
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("generation", fmt.Sprintf("%d", w.cfg.Generation))
	q.Set("instance_id", w.instanceID)
	u.RawQuery = q.Encode()
	compressed := false
	if len(body) >= 64*1024 {
		var encoded bytes.Buffer
		writer := gzip.NewWriter(&encoded)
		if _, writeErr := writer.Write(body); writeErr == nil {
			if closeErr := writer.Close(); closeErr == nil && encoded.Len() < len(body) {
				body = encoded.Bytes()
				compressed = true
			}
		} else {
			_ = writer.Close()
		}
	}
	backoff := time.Second
	for ctx.Err() == nil {
		attemptCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		req, reqErr := http.NewRequestWithContext(attemptCtx, http.MethodPost, u.String(), bytes.NewReader(body))
		if reqErr != nil {
			cancel()
			return reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		if compressed {
			req.Header.Set("Content-Encoding", "gzip")
		}
		w.authorize(req)
		telemetry.InjectHTTP(ctx, req)
		resp, doErr := w.client.Do(req)
		if doErr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				cancel()
				return nil
			}
			// During a rolling upgrade an old parent may not understand gzip yet.
			// Re-encode once without compression; frame IDs make retries idempotent.
			if compressed && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnsupportedMediaType) {
				uncompressed, marshalErr := json.Marshal(map[string]interface{}{"frames": frames})
				if marshalErr != nil {
					cancel()
					return marshalErr
				}
				body = uncompressed
				compressed = false
				cancel()
				continue
			}
			doErr = fmt.Errorf("frame upload returned HTTP %d", resp.StatusCode)
		}
		cancel()
		log.Printf("[DIRECT_RUNTIME] frame upload failed: %v", doErr)
		w.sleepWithJitter(ctx, backoff)
		backoff = minDuration(backoff*2, 30*time.Second)
	}
	return ctx.Err()
}

func (w *directRuntimeWorker) authorize(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+w.cfg.Token)
}

func (w *directRuntimeWorker) sleepWithJitter(ctx context.Context, max time.Duration) {
	if max <= 0 {
		return
	}
	delay := time.Duration(rand.Int63n(int64(max)))
	sleepOrDone(ctx, delay)
}

func persistDirectRuntimeCursor(path, cursor string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(cursor+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func acceptsRuntimeEventStream(headers map[string][]string) bool {
	for key, values := range headers {
		if !strings.EqualFold(key, "Accept") {
			continue
		}
		for _, value := range values {
			if strings.Contains(strings.ToLower(value), "text/event-stream") {
				return true
			}
		}
	}
	return false
}

func minDuration(left, right time.Duration) time.Duration {
	if left < right {
		return left
	}
	return right
}

func confirmRuntimeStart(ctx context.Context, cfg *sessionsettings.ParentRuntimeConfig) error {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	client, err := newPullHTTPClient(ctx, os.Getenv("NODE_EXTRA_CA_CERTS"))
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	worker := &directRuntimeWorker{cfg: cfg, client: client}
	_, err = worker.postStatus(requestCtx, directRuntimeStatus{Status: "starting"})
	return err
}
