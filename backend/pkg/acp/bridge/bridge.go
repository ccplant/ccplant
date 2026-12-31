// Package bridge provides a minimal HTTP transport layer for the Agent Client Protocol (ACP).
// Instead of translating ACP messages to a proprietary format, it relays JSON-RPC 2.0 messages
// directly over HTTP: POST /rpc (client→agent) and GET /sse (agent→client).
package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
)

// ----------------------------------------------------------------------------
// Wire types
// ----------------------------------------------------------------------------

// jsonRPCMsg is a JSON-RPC 2.0 message emitted to SSE subscribers.
type jsonRPCMsg struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  interface{}      `json:"params,omitempty"`
	Result  interface{}      `json:"result,omitempty"`
	Error   *rpcError        `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// sessionUpdateParams is the params envelope for a session/update notification.
type sessionUpdateParams struct {
	SessionId   string            `json:"sessionId"`
	Update      acp.SessionUpdate `json:"update"`
	Time        time.Time         `json:"time"`
	RewindStart *int              `json:"rewindStart,omitempty"`
	Replayed    bool              `json:"replayed,omitempty"`
}

// ----------------------------------------------------------------------------
// Subscriber
// ----------------------------------------------------------------------------

type subscriber struct {
	ch           chan json.RawMessage
	elicitations chan []elicitationView
	permissions  chan []jsonRPCMsg
}

// ----------------------------------------------------------------------------
// Bridge
// ----------------------------------------------------------------------------

type asyncTaskStopCompletion struct {
	id   string
	done chan struct{}
}

type promptCompletion struct {
	clientID json.RawMessage
	result   acp.PromptResult
	err      error
}

// Bridge connects an ACP client to HTTP SSE subscribers via raw JSON-RPC 2.0 messages.
// It does not translate ACP semantics – it reconstructs JSON-RPC envelopes from
// the parsed events that acp.Client exposes and broadcasts them to subscribers.
type Bridge struct {
	acp                 *acp.Client
	sessionId           string
	verbose             bool
	autoApprove         bool // when true, permission requests are auto-approved without broadcasting to the UI
	serverCtx           context.Context
	promptCompletions   chan promptCompletion
	taskStopCompletions chan asyncTaskStopCompletion
	runDone             chan struct{}
	outputFile          string       // path to append conversation history in acp-posts format
	historyFile         string       // raw JSON-RPC JSONL used to restore GET /messages
	operationMu         sync.RWMutex // excludes rewind and fork from other session operations
	updateMu            sync.Mutex   // serializes queued updates with rewind publication

	subsMu       sync.Mutex
	subs         []*subscriber
	gatewayMu    sync.Mutex
	gateway      gatewayChallenge
	elicitations map[string]*pendingElicitation // guarded by subsMu

	// Message history: every broadcast message is appended so that reconnecting
	// SSE clients can replay missed events via GET /messages.
	histMu                  sync.RWMutex
	history                 []json.RawMessage
	lastUserMessageIdx      int
	userMessageIndices      []int // history indices of each user_message_chunk
	lastHistoryWasUserChunk bool
	liveRewindStart         int                    // guarded by updateMu
	rewindPoints            map[string]rewindPoint // guarded by histMu
	rewindResult            *rewindRecord
	lastSuccessfulRewind    string
	rewindUncertain         bool
	restoredHistory         bool
	cursorMu                sync.RWMutex
	cursorFile              string
	cursors                 []Cursor
	ready                   chan struct{}
	restoredSubagentEvents  map[string]int
	subagentHistoryIndices  []int
	restoredCursors         map[string]struct{}
	restoredCompactions     map[string]struct{}

	// Agent-initiated RPCs (e.g. session/request_permission):
	// We assign local sequential ids, emit them via SSE, and await replies on POST /rpc.
	agentReqSeq        atomic.Int64
	pendingPermissions map[int64]pendingPermission // guarded by subsMu

	// Chunk buffer: accumulates consecutive chunk updates of the same kind and
	// emits them as a single batched session/update when the kind changes or the
	// agent turn ends.  This converts the per-chunk stream into a per-comment bulk
	// delivery so that consumers receive one complete message at a time.
	chunkMu   sync.Mutex
	chunkKind acp.SessionUpdateKind
	chunkText strings.Builder

	// Prompts, async tasks and native background children contribute to the
	// session activity used by the proxy for idle suspension.
	// Mirrors the agentapi status convention so the proxy can watch GET /events.
	statusMu            sync.RWMutex
	currentStatus       string
	activePrompts       int
	promptFailed        bool
	asyncTasks          map[string]asyncTask // active tasks only
	backgroundSubagents map[string]struct{}  // live native children, keyed by child session ID
	finishedTasks       map[string]struct{}
	taskHistory         map[[sha256.Size]byte]struct{}
	statusSubsMu        sync.Mutex
	statusSubs          []*statusSubscriber
	lifecycle           *lifecycleGuard
}

// SetHistoryFile restores prior raw bridge events and persists future events.
func (b *Bridge) SetHistoryFile(path string) error {
	b.historyFile = path
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var pending *rewindRecord
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || !json.Valid(line) {
			continue
		}
		raw := append(json.RawMessage(nil), line...)
		// Older runtimes persisted shutdown cancellation as an RPC error. Drop
		// that known-invalid terminal record when restoring history so sessions
		// suspended before the fix do not reopen in an error state.
		if isPromptContextCanceledErrorRaw(raw) {
			continue
		}
		var entry struct {
			Method string       `json:"method"`
			Params rewindRecord `json:"params"`
		}
		_ = json.Unmarshal(raw, &entry)
		if entry.Params.SessionID != b.sessionId &&
			(entry.Method == rewindPendingEvent || (entry.Method == rewindEvent && entry.Params.Result.Rewound)) {
			return errors.New("ACP rewind journal belongs to a different provider session")
		}
		if entry.Params.SessionID == b.sessionId {
			switch entry.Method {
			case rewindPendingEvent:
				pending = &entry.Params
			case rewindEvent:
				if entry.Params.Result.Rewound || entry.Params.Start != nil {
					if !entry.Params.Result.Rewound || entry.Params.Start == nil || pending == nil ||
						entry.Params.CheckpointID == "" || pending.CheckpointID != entry.Params.CheckpointID ||
						pending.CursorID != entry.Params.CursorID {
						return errors.New("ACP history contains a rewind without a verified workspace checkpoint")
					}
					if *entry.Params.Start < 0 || *entry.Params.Start >= len(b.history) {
						return errors.New("invalid ACP rewind history position")
					}
					b.discardHistoryLocked(*entry.Params.Start)
					b.clearHistoricalFileReportsLocked(*entry.Params.Start)
					b.lastSuccessfulRewind = entry.Params.CursorID
				}
				pending = nil
				b.rewindResult = &entry.Params
			}
		}
		b.history = append(b.history, raw)
	}
	if pending != nil {
		return errors.New("ACP history contains a rewind with an unknown outcome")
	}
	b.rebuildHistoryLocked()
	b.restoredHistory = len(b.history) > 0
	if b.promptFailed {
		b.currentStatus = "error"
	}
	return nil
}

func (b *Bridge) rebuildHistoryLocked() {
	b.userMessageIndices = nil
	b.subagentHistoryIndices = nil
	b.restoredSubagentEvents = nil
	b.lastUserMessageIdx = -1
	b.lastHistoryWasUserChunk = false
	b.promptFailed = false
	b.rewindPoints = make(map[string]rewindPoint)
	b.restoredCursors = make(map[string]struct{})
	b.restoredCompactions = make(map[string]struct{})
	b.lifecycle = newLifecycleGuard()
	clear(b.finishedTasks)
	clear(b.asyncTasks)
	clear(b.taskHistory)
	for index, raw := range b.history {
		isUser := isUserMessageRaw(raw)
		if isUser && !b.lastHistoryWasUserChunk {
			b.promptFailed = false
			b.lastUserMessageIdx = index
			b.userMessageIndices = append(b.userMessageIndices, index)
		}
		b.lastHistoryWasUserChunk = isUser
		var envelope struct {
			Params sessionUpdateParams `json:"params"`
			Result json.RawMessage     `json:"result"`
			Error  *rpcError           `json:"error"`
		}
		_ = json.Unmarshal(raw, &envelope)
		update := envelope.Params.Update
		if (update.Kind == acp.SessionUpdateKindCursorUpdate || update.Kind.IsAsyncTask()) && envelope.Params.SessionId != b.sessionId {
			b.history[index] = discardedEvent
			continue
		}
		var result acp.PromptResult
		if json.Unmarshal(envelope.Result, &result) == nil && result.StopReason != "" {
			b.promptFailed = acp.SessionFailureSeverity(result.Meta) == "error"
		} else if envelope.Error != nil {
			b.promptFailed = acp.SessionFailureSeverity(rpcErrorMeta(envelope.Error.Data)) == "error"
		}
		if event := envelope.Params.Update.Subagent; event != nil && envelope.Params.SessionId == b.sessionId {
			b.subagentHistoryIndices = append(b.subagentHistoryIndices, index)
			update, announcement := acp.SubagentHistoryEvent(event.Update)
			if announcement {
				// History can describe a prior connection's activity. Only a
				// new announcement can confirm capabilities on this connection.
				event.Update = update
				b.history[index], _ = json.Marshal(jsonRPCMsg{
					JSONRPC: "2.0", Method: "session/update", Params: envelope.Params,
				})
			} else {
				if b.restoredSubagentEvents == nil {
					b.restoredSubagentEvents = make(map[string]int)
				}
				b.restoredSubagentEvents[subagentHistoryKey(event)]++
			}
		}
		if envelope.Params.Update.Kind != "" {
			b.lifecycle.accept(envelope.Params.Update)
			if envelope.Params.SessionId == b.sessionId {
				update := envelope.Params.Update
				if update.Kind.IsAsyncTask() && update.AsyncTaskId != "" {
					b.taskHistory[asyncTaskFingerprint(update)] = struct{}{}
					if terminalAsyncState(update.AsyncState) {
						b.finishedTasks[update.AsyncTaskId] = struct{}{}
					}
					envelope.Params.Replayed = true
					if historical, err := json.Marshal(jsonRPCMsg{
						JSONRPC: "2.0", Method: "session/update", Params: envelope.Params,
					}); err == nil {
						b.history[index] = historical
					}
				}
				if update.Kind == acp.SessionUpdateKindCursorUpdate && update.CursorID != "" {
					b.restoredCursors[update.CursorID] = struct{}{}
					b.recordRewindPointLocked(envelope.Params, index)
				}
			}
			if id := envelope.Params.Update.CompactionID; id != "" {
				b.restoredCompactions[id] = struct{}{}
			}
		}
	}
}

func isPromptContextCanceledErrorRaw(raw json.RawMessage) bool {
	var msg struct {
		Error *rpcError `json:"error"`
	}
	return json.Unmarshal(raw, &msg) == nil && msg.Error != nil &&
		msg.Error.Code == -32000 && msg.Error.Message == "acp session/prompt: context canceled"
}

func isTranscriptKind(kind acp.SessionUpdateKind) bool {
	switch kind {
	case acp.SessionUpdateKindUserMessageChunk,
		acp.SessionUpdateKindAgentMessageChunk,
		acp.SessionUpdateKindAgentThoughtChunk,
		acp.SessionUpdateKindToolCall,
		acp.SessionUpdateKindToolCallUpdate,
		acp.SessionUpdateKindPlan,
		acp.SessionUpdateKindPlanUpdate,
		acp.SessionUpdateKindPlanRemoved,
		acp.SessionUpdateKindNotice:
		return true
	default:
		return false
	}
}

func isUserMessageRaw(raw json.RawMessage) bool {
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Update struct {
				SessionUpdate string `json:"sessionUpdate"`
			} `json:"update"`
		} `json:"params"`
	}
	return json.Unmarshal(raw, &msg) == nil && msg.Method == "session/update" && msg.Params.Update.SessionUpdate == "user_message_chunk"
}

type statusSubscriber struct {
	ch chan string
}

// New creates a Bridge backed by the given ACP client.
// sessionId must be the id returned by acp.Client.SessionID() after session/new.
// outputFile, when non-empty, is a path where completed agent messages are appended
// in acp-posts JSONL format for consumption by the acp-posts Slack integration.
// autoApprove, when true, automatically approves all permission requests without
// broadcasting them to the UI (equivalent to always selecting the first option).
func New(client *acp.Client, sessionId string, verbose bool, outputFile string, autoApprove bool) *Bridge {
	return &Bridge{
		acp:                 client,
		sessionId:           sessionId,
		verbose:             verbose,
		autoApprove:         autoApprove,
		outputFile:          outputFile,
		pendingPermissions:  make(map[int64]pendingPermission),
		elicitations:        make(map[string]*pendingElicitation),
		currentStatus:       "stable",
		ready:               make(chan struct{}),
		promptCompletions:   make(chan promptCompletion),
		taskStopCompletions: make(chan asyncTaskStopCompletion),
		runDone:             make(chan struct{}),
		asyncTasks:          make(map[string]asyncTask),
		backgroundSubagents: make(map[string]struct{}),
		finishedTasks:       make(map[string]struct{}),
		taskHistory:         make(map[[sha256.Size]byte]struct{}),
		lastUserMessageIdx:  -1,
		liveRewindStart:     -1,
		lifecycle:           newLifecycleGuard(),
	}
}

// acpPostsEnvelope is the JSONL envelope written to the output file for acp-posts.
type acpPostsEnvelope struct {
	Type      string          `json:"type"`
	Message   acpPostsMessage `json:"message"`
	SessionID string          `json:"sessionId"`
}

type acpPostsMessage struct {
	Content []acpPostsContent `json:"content"`
}

type acpPostsContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// appendToOutputFile writes a completed agent message to b.outputFile in acp-posts format.
func (b *Bridge) appendToOutputFile(text string) {
	if b.outputFile == "" || text == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(b.outputFile), 0o755); err != nil {
		log.Printf("[bridge] failed to create output dir for %s: %v", b.outputFile, err)
		return
	}
	envelope := acpPostsEnvelope{
		Type: "assistant",
		Message: acpPostsMessage{
			Content: []acpPostsContent{{Type: "text", Text: text}},
		},
		SessionID: b.sessionId,
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		log.Printf("[bridge] failed to marshal acp-posts envelope: %v", err)
		return
	}
	f, err := os.OpenFile(b.outputFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("[bridge] failed to open output file %s: %v", b.outputFile, err)
		return
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintf(f, "%s\n", data); err != nil {
		log.Printf("[bridge] failed to write to output file %s: %v", b.outputFile, err)
	}
}

// UserPromptInfo describes one user prompt turn for GET /messages metadata.
type UserPromptInfo struct {
	Index          int    `json:"index"`
	Preview        string `json:"preview,omitempty"`
	RewindCursorID string `json:"rewindCursorId,omitempty"`
}

// Messages returns a snapshot of broadcasted JSON-RPC messages from the last
// user message onward. This keeps GET /messages focused on the current turn,
// including large tool output produced after the user's most recent prompt.
func (b *Bridge) Messages() []json.RawMessage {
	b.histMu.RLock()
	defer b.histMu.RUnlock()
	return b.messagesFromIndexLocked(b.lastUserMessageIdx)
}

// MessagesSnapshot returns the current-turn messages together with the SSE ID
// of the last event included in the snapshot.
func (b *Bridge) MessagesSnapshot() ([]json.RawMessage, int) {
	b.histMu.RLock()
	defer b.histMu.RUnlock()
	return b.messagesSnapshotLocked(), len(b.history) - 1
}

func (b *Bridge) messagesSnapshotLocked() []json.RawMessage {
	start := max(b.lastUserMessageIdx, 0)
	// Announcements and child conversations can span several root turns.
	// Include their earlier history alongside the latest root turn.
	earlier, _ := slices.BinarySearch(b.subagentHistoryIndices, start)
	messages := make([]json.RawMessage, 0, earlier+len(b.history)-start)
	for _, index := range b.subagentHistoryIndices[:earlier] {
		messages = append(messages, b.history[index])
	}
	return append(messages, b.history[start:]...)
}

// UserPromptCount returns the number of user prompts recorded in history.
func (b *Bridge) UserPromptCount() int {
	b.histMu.RLock()
	defer b.histMu.RUnlock()
	return len(b.userMessageIndices)
}

// LatestUserPromptIndex returns the index of the most recent user prompt, or -1
// when no user prompt exists yet.
func (b *Bridge) LatestUserPromptIndex() int {
	b.histMu.RLock()
	defer b.histMu.RUnlock()
	return len(b.userMessageIndices) - 1
}

// MessagesForUserPromptIndex returns messages from the given user prompt index
// up to (but not including) the next user prompt, or the end of history when
// index is the latest prompt.
func (b *Bridge) MessagesForUserPromptIndex(index int) ([]json.RawMessage, bool) {
	b.histMu.RLock()
	defer b.histMu.RUnlock()
	start, end, ok := b.userPromptRangeLocked(index)
	if !ok {
		return nil, false
	}
	out := make([]json.RawMessage, end-start)
	copy(out, b.history[start:end])
	return out, true
}

// UserPromptInfos returns metadata for every user prompt in conversation order.
func (b *Bridge) UserPromptInfos() []UserPromptInfo {
	b.histMu.RLock()
	defer b.histMu.RUnlock()

	return b.userPromptInfosLocked()
}

func (b *Bridge) userPromptInfosLocked() []UserPromptInfo {
	infos := make([]UserPromptInfo, len(b.userMessageIndices))
	cursors := make(map[int]string, len(b.rewindPoints))
	if b.supportsRewind() {
		b.cursorMu.RLock()
		for _, cursor := range b.cursors {
			if point, ok := b.rewindPoints[cursor.ID]; ok && point.checkpointID == cursor.rewindCheckpoint {
				cursors[point.start] = cursor.ID
			}
		}
		b.cursorMu.RUnlock()
	}
	for i, histIdx := range b.userMessageIndices {
		infos[i] = UserPromptInfo{
			Index:          i,
			Preview:        userPromptPreviewFromRawLocked(b.history[histIdx]),
			RewindCursorID: cursors[histIdx],
		}
	}
	return infos
}

func (b *Bridge) messagesFromIndexLocked(start int) []json.RawMessage {
	if start < 0 {
		start = 0
	}
	if start >= len(b.history) {
		return []json.RawMessage{}
	}
	out := make([]json.RawMessage, len(b.history)-start)
	copy(out, b.history[start:])
	return out
}

func (b *Bridge) userPromptRangeLocked(index int) (start, end int, ok bool) {
	if index < 0 || index >= len(b.userMessageIndices) {
		return 0, 0, false
	}
	start = b.userMessageIndices[index]
	if index+1 < len(b.userMessageIndices) {
		end = b.userMessageIndices[index+1]
	} else {
		end = len(b.history)
	}
	return start, end, true
}

const userPromptPreviewMaxLen = 80

func userPromptPreviewFromRawLocked(raw json.RawMessage) string {
	var envelope struct {
		Params struct {
			Update struct {
				Content json.RawMessage `json:"content"`
			} `json:"update"`
		} `json:"params"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return ""
	}
	var content struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(envelope.Params.Update.Content, &content); err != nil {
		return ""
	}
	text := strings.TrimSpace(content.Text)
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= userPromptPreviewMaxLen {
		return text
	}
	return string(runes[:userPromptPreviewMaxLen]) + "…"
}

// SessionID returns the ACP session ID.
func (b *Bridge) SessionID() string { return b.sessionId }

// SessionRuntimeInfo returns the runtime information reported by the ACP agent.
func (b *Bridge) SessionRuntimeInfo() acp.SessionRuntimeInfo {
	return b.acp.SessionRuntimeInfo()
}

// Status returns the current agent status ("running" or "stable").
func (b *Bridge) Status() string {
	b.statusMu.RLock()
	defer b.statusMu.RUnlock()
	return b.currentStatus
}

// SubscribeStatus returns a channel that first receives the current status and
// then every subsequent status change, plus a cancel function that must be
// called on disconnect. Registering the subscriber and capturing the initial
// status are ordered against setStatus so a transition cannot fall into the
// gap between an initial Status read and the subscription.
func (b *Bridge) SubscribeStatus() (<-chan string, func()) {
	sub := &statusSubscriber{ch: make(chan string, 4)}
	b.statusMu.RLock()
	b.statusSubsMu.Lock()
	b.statusSubs = append(b.statusSubs, sub)
	b.statusSubsMu.Unlock()
	sub.ch <- b.currentStatus
	b.statusMu.RUnlock()

	cancel := func() {
		b.statusSubsMu.Lock()
		for i, s := range b.statusSubs {
			if s == sub {
				b.statusSubs = append(b.statusSubs[:i], b.statusSubs[i+1:]...)
				break
			}
		}
		b.statusSubsMu.Unlock()
		close(sub.ch)
	}
	return sub.ch, cancel
}

// setStatus updates the current status and notifies all subscribers.
func (b *Bridge) setStatus(status string) {
	b.statusMu.Lock()
	defer b.statusMu.Unlock()
	prev := b.currentStatus
	b.currentStatus = status
	b.notifyStatusChange(prev, status)
}

// startPrompt records a prompt before it is handed to the adapter and
// returns whether there were other prompts in flight.
func (b *Bridge) startPrompt() bool {
	b.statusMu.Lock()
	defer b.statusMu.Unlock()
	b.activePrompts++
	b.promptFailed = false
	b.updateActivityStatusLocked()
	return b.activePrompts > 1
}

func (b *Bridge) completePrompt(failed bool) {
	b.statusMu.Lock()
	defer b.statusMu.Unlock()
	if b.activePrompts > 0 {
		b.activePrompts--
	}
	b.promptFailed = failed
	b.updateActivityStatusLocked()
}

func (b *Bridge) updateActivityStatusLocked() {
	status := "stable"
	if b.activePrompts > 0 || len(b.asyncTasks) > 0 || len(b.backgroundSubagents) > 0 {
		status = "running"
	} else if b.promptFailed {
		status = "error"
	}
	prev := b.currentStatus
	b.currentStatus = status
	b.notifyStatusChange(prev, status)
}

type asyncTask struct {
	toolCallID string
	state      string
	canStop    bool
	stopping   bool
}

func asyncTaskFingerprint(update acp.SessionUpdate) [sha256.Size]byte {
	raw, _ := json.Marshal(update)
	return sha256.Sum256(raw)
}

func terminalAsyncState(state string) bool {
	switch state {
	case "completed", "failed", "stopped", "cancelled":
		return true
	default:
		return false
	}
}

// recordAsyncTask projects live events into session activity. Historical events
// remain in the transcript without acquiring or releasing live task ownership.
func (b *Bridge) recordAsyncTask(update acp.SessionUpdate) {
	id := update.AsyncTaskId
	task, active := b.asyncTasks[id]
	if update.Replayed {
		if !active && terminalAsyncState(update.AsyncState) {
			b.finishedTasks[id] = struct{}{}
		}
		return
	}
	if _, finished := b.finishedTasks[id]; finished {
		return
	}
	if terminalAsyncState(update.AsyncState) {
		b.finishedTasks[id] = struct{}{}
		delete(b.asyncTasks, id)
		return
	}
	switch update.AsyncState {
	case "running", "paused":
		task.state = update.AsyncState
	case "queued":
		if task.state == "" {
			task.state = "queued"
		}
	default:
		if !active && update.Kind != acp.SessionUpdateKindAsyncTaskSpawned &&
			update.Kind != acp.SessionUpdateKindAsyncTaskProgress {
			return
		}
		if task.state == "" {
			task.state = "running"
		}
	}
	if update.ToolCallId != "" {
		task.toolCallID = update.ToolCallId
	}
	if update.AsyncCanStop != nil {
		task.canStop = *update.AsyncCanStop
	}
	b.asyncTasks[id] = task
}

func (b *Bridge) finishAsyncTaskCancellationLocked(id string, task asyncTask) {
	delete(b.asyncTasks, id)
	b.finishedTasks[id] = struct{}{}
	b.broadcast(jsonRPCMsg{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params: sessionUpdateParams{
			SessionId: b.sessionId,
			Update: acp.SessionUpdate{
				Kind:        acp.SessionUpdateKindAsyncTaskStateUpdate,
				AsyncTaskId: id,
				ToolCallId:  task.toolCallID,
				AsyncState:  "cancelled",
			},
			Time: time.Now(),
		},
	})
}

// completeAsyncTaskStop lets the event loop publish any adapter updates sent
// before its stop response, then closes the task if the adapter left it active.
func (b *Bridge) completeAsyncTaskStop(id string) {
	stop := asyncTaskStopCompletion{id: id, done: make(chan struct{})}
	select {
	case b.taskStopCompletions <- stop:
		<-stop.done
	case <-b.runDone:
		b.finishAsyncTaskStop(id)
	}
}

func (b *Bridge) finishAsyncTaskStop(id string) {
	b.statusMu.Lock()
	defer b.statusMu.Unlock()
	if task, active := b.asyncTasks[id]; active {
		b.finishAsyncTaskCancellationLocked(id, task)
		b.updateActivityStatusLocked()
	}
}

// cancelOutstandingLifecycle closes bridge-side async task and tool records that
// an ACP adapter may leave open after acknowledging session/cancel. Codex may
// expose a terminal as an async task or only as a running tool call, depending
// on the adapter version. Neither lifecycle may outlive the execution fence.
func (b *Bridge) cancelOutstandingLifecycle() {
	// Claude reports native child outcomes after session/cancel. Keep those
	// children active until their terminal events reach the bridge.
	b.statusMu.Lock()
	for id, task := range b.asyncTasks {
		b.finishAsyncTaskCancellationLocked(id, task)
	}
	b.updateActivityStatusLocked()
	b.statusMu.Unlock()
	for _, toolCallID := range b.lifecycle.runningToolCallIDs() {
		b.emitUpdate(acp.SessionUpdate{
			Kind:       acp.SessionUpdateKindToolCallUpdate,
			ToolCallId: toolCallID,
			Status:     acp.ToolCallStatusCancelled,
		})
	}
}

// notifyStatusChange is called with statusMu held so concurrent transitions
// reach subscribers in the same order as currentStatus changes.
func (b *Bridge) notifyStatusChange(prev, status string) {
	if prev == status {
		return
	}
	if b.verbose {
		log.Printf("[bridge] status: %s → %s (session=%s)", prev, status, b.sessionId)
	}
	b.statusSubsMu.Lock()
	defer b.statusSubsMu.Unlock()
	for _, sub := range b.statusSubs {
		select {
		case sub.ch <- status:
		default:
		}
	}
}

// ----------------------------------------------------------------------------
// Event loop
// ----------------------------------------------------------------------------

// Run starts the event loop. It blocks until ctx is cancelled.
// Call this in a goroutine before starting the HTTP server.
func (b *Bridge) Run(ctx context.Context) {
	b.serverCtx = ctx
	defer close(b.runDone)
	defer b.cancelElicitations()
	defer b.cancelPermissions()
	perms := b.acp.PermissionRequests()
	for _, update := range b.acp.TakeUpdates() {
		b.emitUpdate(update)
	}
	b.flushChunkBuffer()
	close(b.ready)

	for {
		select {
		case <-ctx.Done():
			return

		case _, ok := <-b.acp.UpdatesReady():
			b.updateMu.Lock()
			b.drainUpdatesLocked()
			b.statusMu.RLock()
			promptRunning := b.activePrompts > 0
			b.statusMu.RUnlock()
			if !promptRunning || !ok {
				b.flushChunkBuffer()
			}
			b.updateMu.Unlock()
			if !ok {
				b.flushChunkBuffer()
				return
			}

		case completion := <-b.promptCompletions:
			// The RPC reader queues notifications before handing back the
			// prompt response. Publish those updates in transcript order.
			b.drainUpdates()
			b.finishPrompt(completion.clientID, completion.result, completion.err)

		case stop := <-b.taskStopCompletions:
			b.drainUpdates()
			b.finishAsyncTaskStop(stop.id)
			close(stop.done)

		case req := <-b.acp.ElicitationRequests():
			b.addElicitation(req)
		case id := <-b.acp.ElicitationCompletions():
			b.completeElicitation(id)
		case req, ok := <-perms:
			if !ok {
				return
			}
			b.handlePermissionRequest(req)
		}
	}
}

// isChunkKind reports whether kind is a streaming chunk that should be buffered.
func isChunkKind(kind acp.SessionUpdateKind) bool {
	return kind == acp.SessionUpdateKindAgentMessageChunk ||
		kind == acp.SessionUpdateKindUserMessageChunk ||
		kind == acp.SessionUpdateKindAgentThoughtChunk
}

// emitUpdate buffers consecutive chunk updates of the same kind and broadcasts
// them as a single batched session/update when the kind changes or a non-chunk
// event arrives.  Non-chunk events (tool_call, plan, …) are broadcast immediately
// after the pending chunk buffer is flushed.
func (b *Bridge) drainUpdates() {
	b.updateMu.Lock()
	defer b.updateMu.Unlock()
	b.drainUpdatesLocked()
}

func (b *Bridge) drainUpdatesLocked() {
	for _, update := range b.acp.TakeUpdates() {
		b.emitUpdateLocked(update)
	}
}

func (b *Bridge) emitUpdate(update acp.SessionUpdate) {
	b.updateMu.Lock()
	defer b.updateMu.Unlock()
	b.emitUpdateLocked(update)
}

func (b *Bridge) emitUpdateLocked(update acp.SessionUpdate) {
	if update.SourceSessionId != "" && update.SourceSessionId != b.sessionId {
		if b.verbose {
			log.Printf("[bridge] rejected update owned by a foreign session kind=%s", update.Kind)
		}
		return
	}
	if event := update.Subagent; event != nil {
		if update.Replayed && len(b.restoredSubagentEvents) > 0 {
			key := subagentHistoryKey(event)
			if count := b.restoredSubagentEvents[key]; count > 0 {
				if count == 1 {
					delete(b.restoredSubagentEvents, key)
				} else {
					b.restoredSubagentEvents[key] = count - 1
				}
				return
			}
		}
		var child struct {
			Kind  string `json:"sessionUpdate"`
			ID    string `json:"sessionId"`
			State struct {
				Status string `json:"state"`
			} `json:"state"`
		}
		if json.Unmarshal(event.Update, &child) == nil && child.Kind == "subagent_update" &&
			child.ID != "" && !update.Replayed {
			ended := child.State.Status == "idle" || child.State.Status == "unknown"
			if ended {
				b.cancelPermissionsFor(child.ID)
				b.cancelElicitationsFor(child.ID)
			}
			if update.BackgroundSubagent {
				b.statusMu.Lock()
				defer b.statusMu.Unlock()
				defer b.updateActivityStatusLocked()
				if ended {
					delete(b.backgroundSubagents, child.ID)
				} else if child.State.Status == "running" {
					b.backgroundSubagents[child.ID] = struct{}{}
				}
			}
		}
	}
	if update.Kind == acp.SessionUpdateKindCursorUpdate {
		if update.SourceSessionId != b.sessionId || update.CursorID == "" {
			return
		}
		b.cursorMu.Lock()
		next := slices.DeleteFunc(slices.Clone(b.cursors), func(cursor Cursor) bool { return cursor.ID == update.CursorID })
		next = append(next, Cursor{
			ID: update.CursorID, Fork: update.CursorCapabilities["fork"] != nil,
			rewindCheckpoint: update.WorkspaceRewindCheckpoint(),
		})
		if err := b.persistCursors(next); err != nil {
			log.Printf("[bridge] failed to persist ACP cursors: %v", err)
		}
		b.cursors = next
		b.cursorMu.Unlock()
		_, restored := b.restoredCursors[update.CursorID]
		if update.Replayed && restored {
			b.histMu.RLock()
			point, active := b.rewindPoints[update.CursorID]
			b.histMu.RUnlock()
			if !active || point.checkpointID == update.WorkspaceRewindCheckpoint() {
				return
			}
		}
	}

	if update.Replayed && b.restoredHistory {
		// Older history files stored compaction updates without IDs. Accept
		// agent replay for those compactions so their state can be recovered.
		_, restoredCompaction := b.restoredCompactions[update.CompactionID]
		if restoredCompaction || isTranscriptKind(update.Kind) {
			return
		}
	}
	if !b.lifecycle.acceptUpdate(&update) {
		if b.verbose {
			log.Printf("[bridge] rejected non-monotonic or unowned update kind=%s toolCallId=%s", update.Kind, update.ToolCallId)
		}
		return
	}
	if update.Kind.IsAsyncTask() {
		if update.AsyncTaskId == "" {
			return
		}
		b.flushChunkBuffer()
		b.statusMu.Lock()
		defer b.statusMu.Unlock()
		if update.Replayed {
			fingerprint := asyncTaskFingerprint(update)
			if _, known := b.taskHistory[fingerprint]; known {
				return
			}
			b.taskHistory[fingerprint] = struct{}{}
		}
		b.recordAsyncTask(update)
		b.broadcast(jsonRPCMsg{
			JSONRPC: "2.0",
			Method:  "session/update",
			Params:  sessionUpdateParams{SessionId: b.sessionId, Update: update, Time: time.Now(), Replayed: update.Replayed},
		})
		b.updateActivityStatusLocked()
		return
	}
	if isChunkKind(update.Kind) {
		// Text chunks are coalesced to reduce UI churn. Binary content blocks
		// (notably image output) must be relayed intact instead of disappearing
		// into the text-only buffer.
		text := acp.ExtractTextContent(update.Content)
		if text == "" {
			b.flushChunkBuffer()
			b.broadcast(jsonRPCMsg{
				JSONRPC: "2.0",
				Method:  "session/update",
				Params: sessionUpdateParams{
					SessionId: b.sessionId,
					Update:    update,
					Time:      time.Now(),
				},
			})
			return
		}
		b.chunkMu.Lock()
		if b.chunkKind != "" && b.chunkKind != update.Kind {
			// Kind changed – flush the previous buffer before accumulating.
			b.flushChunkBufferLocked()
		}
		b.chunkKind = update.Kind
		b.chunkText.WriteString(text)
		b.chunkMu.Unlock()
		return
	}

	// Non-chunk event: flush pending chunks first, then broadcast immediately.
	b.flushChunkBuffer()

	msg := jsonRPCMsg{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params: sessionUpdateParams{
			SessionId:   b.sessionId,
			Update:      update,
			Time:        time.Now(),
			RewindStart: b.rewindStart(update),
		},
	}
	b.broadcast(msg)
}

func subagentHistoryKey(event *acp.SubagentEvent) string {
	return event.SessionID + "\x00" + string(event.Update)
}

// flushChunkBuffer flushes the accumulated chunk buffer as a single session/update.
// Safe to call from any goroutine.
func (b *Bridge) flushChunkBuffer() {
	b.chunkMu.Lock()
	defer b.chunkMu.Unlock()
	b.flushChunkBufferLocked()
}

// flushChunkBufferLocked flushes the buffer. Must be called with b.chunkMu held.
func (b *Bridge) flushChunkBufferLocked() {
	if b.chunkKind == "" || b.chunkText.Len() == 0 {
		return
	}
	text := b.chunkText.String()
	kind := b.chunkKind
	b.chunkKind = ""
	b.chunkText.Reset()

	contentRaw, _ := json.Marshal(acp.ContentBlockText{Type: "text", Text: text})
	now := time.Now()
	msg := jsonRPCMsg{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params: sessionUpdateParams{
			SessionId: b.sessionId,
			Update: acp.SessionUpdate{
				Kind:    kind,
				Content: json.RawMessage(contentRaw),
			},
			Time: now,
		},
	}
	// broadcast without holding chunkMu to avoid lock-order inversion.
	b.chunkMu.Unlock()
	b.broadcast(msg)
	// Persist completed agent messages to the output file for acp-posts consumption.
	if kind == acp.SessionUpdateKindAgentMessageChunk {
		b.appendToOutputFile(text)
	}
	b.chunkMu.Lock()
}

// handlePermissionRequest emits a session/request_permission request via SSE
// and waits for the HTTP client to reply via POST /rpc.
// When autoApprove is set, the first available option is selected immediately
// without broadcasting to the UI.
func (b *Bridge) handlePermissionRequest(req acp.PermissionRequest) {
	// The child may have ended while this request was queued.
	if b.acp != nil && !b.acp.CanInteractWithSession(req.Params.SessionId) {
		_ = req.Reply("")
		return
	}
	if b.autoApprove {
		if len(req.Params.Options) > 0 {
			log.Printf("[bridge] auto-approving permission request (option=%s)", req.Params.Options[0].OptionId)
			_ = req.Reply(req.Params.Options[0].OptionId)
		} else {
			_ = req.Reply("")
		}
		return
	}

	id := b.agentReqSeq.Add(1)
	idRaw, _ := json.Marshal(id)
	idRawMsg := json.RawMessage(idRaw)

	replyCh := make(chan json.RawMessage, 1)

	b.subsMu.Lock()
	b.pendingPermissions[id] = pendingPermission{
		message: jsonRPCMsg{JSONRPC: "2.0", ID: &idRawMsg, Method: "session/request_permission", Params: req.Params},
		reply:   replyCh,
	}
	b.publishPermissionsLocked()
	b.subsMu.Unlock()

	go func() {
		defer b.removePermission(id)

		select {
		case <-b.serverCtx.Done():
			_ = req.Reply("")
		case <-req.Context.Done():
		case raw := <-replyCh:
			var result acp.RequestPermissionResult
			if err := json.Unmarshal(raw, &result); err == nil {
				_ = req.Reply(result.Outcome.OptionId)
			} else {
				_ = req.Reply("")
			}
		}
	}()
}

// ----------------------------------------------------------------------------
// Public API (called by the HTTP server)
// ----------------------------------------------------------------------------

// SendPrompt sends a session/prompt request to the ACP agent.
// clientID is the raw JSON-RPC id from the HTTP client; the result (or error)
// is emitted via SSE with that same id so the client can correlate the response.
func (b *Bridge) SendPrompt(clientID json.RawMessage, prompt []acp.ContentBlock) error {
	if !b.operationMu.TryRLock() {
		return errors.New("session rewind or prompt submission in progress")
	}
	defer b.operationMu.RUnlock()
	if b.rewindUncertain {
		return errors.New("session rewind outcome is unknown")
	}
	b.gatewayMu.Lock()
	defer b.gatewayMu.Unlock()
	if b.gateway.Status == "submitting" {
		return fmt.Errorf("gateway authentication is in progress")
	}
	b.updateMu.Lock()
	defer b.updateMu.Unlock()
	promptCtx := b.serverCtx
	bridgeRunning := promptCtx != nil
	if !bridgeRunning {
		promptCtx = context.Background()
	}

	log.Printf("[bridge] SendPrompt (session=%s, clientID=%s, blocks=%d)", b.sessionId, clientID, len(prompt))

	b.histMu.RLock()
	start := len(b.history)
	b.histMu.RUnlock()
	overlap := b.startPrompt()
	b.liveRewindStart = -1
	if !overlap {
		b.liveRewindStart = start
	}

	// Broadcast the user's prompt blocks as synthetic session/update notifications.
	// The ACP server does not echo user messages, so we emit it here to ensure
	// it appears in both the SSE live stream and GET /messages history.
	for _, block := range prompt {
		userContentRaw, err := json.Marshal(block)
		if err != nil {
			b.completePrompt(true)
			return fmt.Errorf("marshal prompt content block: %w", err)
		}
		b.broadcast(jsonRPCMsg{
			JSONRPC: "2.0",
			Method:  "session/update",
			Params: sessionUpdateParams{
				SessionId: b.sessionId,
				Update: acp.SessionUpdate{
					Kind:    acp.SessionUpdateKindUserMessageChunk,
					Content: json.RawMessage(userContentRaw),
				},
				Time: time.Now(),
			},
		})
	}

	go func() {
		result, err := b.acp.PromptWithResult(promptCtx, prompt)
		if !bridgeRunning {
			b.finishPrompt(clientID, result, err)
			return
		}
		select {
		case b.promptCompletions <- promptCompletion{clientID, result, err}:
		case <-b.runDone:
			b.finishPrompt(clientID, result, err)
		case <-promptCtx.Done():
			b.finishPrompt(clientID, result, err)
		}
	}()

	return nil
}

func (b *Bridge) finishPrompt(clientID json.RawMessage, result acp.PromptResult, err error) {
	// Flush any chunk that was still buffered when the agent turn ended.
	b.flushChunkBuffer()
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		result.Meta = rpcErrorMeta(rpcErr.Data)
	}
	severity := acp.SessionFailureSeverity(result.Meta)
	if severity != "" {
		b.emitUpdate(acp.SessionUpdate{Kind: acp.SessionUpdateKindSessionInfoUpdate, Meta: result.Meta})
	}
	defer b.completePrompt(severity == "error")

	if err != nil {
		// A client cancellation or server shutdown interrupts the in-flight ACP
		// request with context.Canceled. This is a normal cancelled turn, not an
		// agent failure. Persisting it as a JSON-RPC error makes a suspended
		// session reopen in an error state after its history is restored.
		if errors.Is(err, context.Canceled) {
			result.StopReason = acp.StopReasonCancelled
			log.Printf("[bridge] Prompt cancelled (session=%s)", b.sessionId)
		} else {
			if severity == "error" && rpcErr != nil {
				b.broadcast(jsonRPCMsg{
					JSONRPC: "2.0",
					ID:      &clientID,
					Error:   &rpcError{Code: rpcErr.Code, Message: rpcErr.Message, Data: rpcErr.Data},
				})
				return
			}
			log.Printf("[bridge] Prompt error (session=%s): %v", b.sessionId, err)
			b.broadcast(jsonRPCMsg{
				JSONRPC: "2.0",
				ID:      &clientID,
				Error:   &rpcError{Code: -32000, Message: err.Error()},
			})
			return
		}
	}

	log.Printf("[bridge] Prompt done (session=%s, stopReason=%s)", b.sessionId, result.StopReason)
	b.broadcast(jsonRPCMsg{
		JSONRPC: "2.0",
		ID:      &clientID,
		Result:  result,
	})
}

func rpcErrorMeta(data json.RawMessage) json.RawMessage {
	var wire struct {
		Meta json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(data, &wire)
	return wire.Meta
}

// HandleReply routes a JSON-RPC result from the HTTP client to a pending
// agent-initiated request (e.g. session/request_permission).
// id is the integer id the bridge assigned when it emitted the agent request.
func (b *Bridge) HandleReply(id int64, result json.RawMessage) error {
	b.subsMu.Lock()
	defer b.subsMu.Unlock()

	pending, ok := b.pendingPermissions[id]
	if !ok {
		return fmt.Errorf("no pending agent request for id %d", id)
	}
	delete(b.pendingPermissions, id)
	b.publishPermissionsLocked()
	pending.reply <- result
	return nil
}

// SetSessionConfigOption forwards a session/set_config_option request to the ACP agent.
// The result is also emitted as a config_option_update notification so live UI clients
// observe the same configuration state that the HTTP caller receives.
func (b *Bridge) SetSessionConfigOption(ctx context.Context, params acp.SessionSetConfigOptionParams) (acp.SessionSetConfigOptionResult, error) {
	if !b.operationMu.TryRLock() {
		return acp.SessionSetConfigOptionResult{}, errors.New("session operation in progress")
	}
	defer b.operationMu.RUnlock()
	result, err := b.acp.SetSessionConfigOption(ctx, params)
	if err != nil {
		return acp.SessionSetConfigOptionResult{}, err
	}

	b.broadcast(jsonRPCMsg{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params: sessionUpdateParams{
			SessionId: b.sessionId,
			Update: acp.SessionUpdate{
				Kind:          acp.SessionUpdateKindConfigOptionUpdate,
				ConfigOptions: result.ConfigOptions,
			},
			Time: time.Now(),
		},
	})

	return result, nil
}

// Cancel cancels the current agent turn.
func (b *Bridge) Cancel(ctx context.Context) error {
	if !b.operationMu.TryRLock() {
		return errors.New("session operation in progress")
	}
	defer b.operationMu.RUnlock()
	b.cancelElicitationsFor(b.sessionId)
	b.cancelPermissionsFor(b.sessionId)
	var agentErr error
	if b.acp != nil {
		agentErr = b.acp.Cancel(ctx)
	}
	if strings.TrimSpace(os.Getenv("CCPLANT_EXECUTOR_REQUIRED")) != "1" {
		b.cancelOutstandingLifecycle()
		return agentErr
	}
	socket := strings.TrimSpace(os.Getenv("CCPLANT_EXECUTOR_SOCKET"))
	if socket == "" {
		socket = "/run/ccplant-executor/executor.sock"
	}
	// Codex normally tears down the shell client after turn/interrupt. Explicitly
	// cancel executor-owned bash groups as well so a blocked or TERM-ignoring tool
	// cannot outlive session/cancel while the adapter is still unwinding the turn.
	// The execution-plane fence must outlive the inbound HTTP request. A client
	// may close the notification request as soon as ACP acknowledges cancellation,
	// which otherwise prevents dialing the executor and leaves background tools
	// alive.
	executorCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	executorErr := executorproxy.CancelAll(executorCtx, socket)
	b.cancelOutstandingLifecycle()
	return errors.Join(agentErr, executorErr)
}

// SubscribeFromCurrent is a sentinel value for SubscribeFrom that means
// "subscribe from the current position without replaying any history".
// Use this when the caller obtains history separately (e.g. GET /messages).
const SubscribeFromCurrent = -2

// SubscribeFrom subscribes to new messages and atomically returns a snapshot of
// history starting from lastEventID+1. This prevents race conditions where messages
// could be missed between fetching history and subscribing to the live channel.
//
// Pass SubscribeFromCurrent as lastEventID to subscribe from the current position
// without replaying any history (useful when history is fetched via GET /messages).
//
// Callers must invoke the returned cancel function when done.
// The returned nextIdx is the history index that the first channel message will have.
func (b *Bridge) SubscribeFrom(lastEventID int) (<-chan json.RawMessage, <-chan []elicitationView, <-chan []jsonRPCMsg, []json.RawMessage, int, func()) {
	// Hold subsMu first to block concurrent broadcasts while we snapshot history
	// and add the subscriber atomically. broadcast() must also acquire subsMu first.
	b.subsMu.Lock()

	b.histMu.RLock()
	histLen := len(b.history)
	var start int
	if lastEventID == SubscribeFromCurrent {
		start = histLen // no replay: subscribe from current position
	} else {
		start = lastEventID + 1
		if start < 0 {
			start = 0
		}
		if start > histLen {
			start = histLen
		}
	}
	history := make([]json.RawMessage, histLen-start)
	copy(history, b.history[start:])
	b.histMu.RUnlock()

	sub := &subscriber{ch: make(chan json.RawMessage, 128), elicitations: make(chan []elicitationView, 1), permissions: make(chan []jsonRPCMsg, 1)}
	sub.elicitations <- b.elicitationViewsLocked()
	sub.permissions <- b.permissionViewsLocked()
	b.subs = append(b.subs, sub)
	count := len(b.subs)
	b.subsMu.Unlock()

	log.Printf("[bridge] SSE subscriber connected (session=%s, total=%d, lastEventID=%d, histLen=%d)", b.sessionId, count, lastEventID, histLen)

	cancel := func() {
		b.subsMu.Lock()
		for i, s := range b.subs {
			if s == sub {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				close(sub.ch)
				break
			}
		}
		remaining := len(b.subs)
		b.subsMu.Unlock()
		log.Printf("[bridge] SSE subscriber disconnected (session=%s, remaining=%d)", b.sessionId, remaining)
	}
	return sub.ch, sub.elicitations, sub.permissions, history, histLen, cancel
}

// ----------------------------------------------------------------------------
// Internal helpers
// ----------------------------------------------------------------------------

func (b *Bridge) broadcast(msg jsonRPCMsg) {
	raw, err := json.Marshal(msg)
	if err != nil {
		if b.verbose {
			log.Printf("[bridge] marshal error: %v", err)
		}
		return
	}
	if b.verbose {
		log.Printf("[bridge] broadcast: %s", raw)
	}

	// Acquire subsMu FIRST (same order as SubscribeFrom) to ensure that when a
	// new subscriber is being added concurrently, the boundary between history
	// and live channel messages is consistent with no gaps or duplicates.
	b.subsMu.Lock()
	defer b.subsMu.Unlock()

	// Persist to history inside subsMu so SubscribeFrom sees a consistent snapshot.
	b.histMu.Lock()
	isUserChunk := isUserMessageUpdate(msg)
	if isUserChunk && !b.lastHistoryWasUserChunk {
		b.lastUserMessageIdx = len(b.history)
		b.userMessageIndices = append(b.userMessageIndices, len(b.history))
	}
	b.lastHistoryWasUserChunk = isUserChunk
	if params, ok := msg.Params.(sessionUpdateParams); ok {
		if params.Update.Kind == acp.SessionUpdateKindCursorUpdate {
			b.recordRewindPointLocked(params, len(b.history))
		}
		if params.Update.Subagent != nil {
			b.subagentHistoryIndices = append(b.subagentHistoryIndices, len(b.history))
		}
	}
	b.history = append(b.history, raw)
	if b.historyFile != "" {
		if err := os.MkdirAll(filepath.Dir(b.historyFile), 0o700); err == nil {
			if f, openErr := os.OpenFile(b.historyFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); openErr == nil {
				_, _ = f.Write(append(append([]byte(nil), raw...), '\n'))
				_ = f.Close()
			}
		}
	}
	b.histMu.Unlock()

	for i := len(b.subs) - 1; i >= 0; i-- {
		sub := b.subs[i]
		select {
		case sub.ch <- raw:
		default:
			// Reconnect from the last delivered history index on overflow.
			close(sub.ch)
			b.subs = append(b.subs[:i], b.subs[i+1:]...)
		}
	}
}

func isUserMessageUpdate(msg jsonRPCMsg) bool {
	if msg.Method != "session/update" {
		return false
	}
	switch params := msg.Params.(type) {
	case sessionUpdateParams:
		return params.Update.Kind == acp.SessionUpdateKindUserMessageChunk
	case *sessionUpdateParams:
		return params != nil && params.Update.Kind == acp.SessionUpdateKindUserMessageChunk
	default:
		return false
	}
}
