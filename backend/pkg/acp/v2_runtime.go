package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

// V2Runtime owns one active conversation and its native ACP event stream.
type V2Runtime struct {
	rpc                     *jsonrpc.Client
	path, cwd, instructions string
	initialize              json.RawMessage
	lock                    *os.File
	ctx                     context.Context
	caps                    map[string]json.RawMessage

	operations sync.RWMutex
	mu         sync.Mutex
	journal    v2Journal
	subagents  v2Subagents
	browser    v2BrowserJournal
	pending    *[]v2Update
	changed    chan struct{}
	failed     chan struct{}
	err        error
}

type v2Journal struct {
	SessionID    string          `json:"sessionId"`
	Next         uint64          `json:"nextSequence"`
	Events       []v2Event       `json:"events"`
	Baseline     json.RawMessage `json:"baseline"`
	State        json.RawMessage `json:"state,omitempty"`
	Closed       bool            `json:"closed,omitempty"`
	BrowserStart uint64          `json:"browserStart,omitempty"`
	lastState    json.RawMessage
	work         V2Background
}

type v2Event struct {
	Sequence uint64                `json:"sequence"`
	Message  jsonrpc.Message       `json:"message"`
	Work     []BackgroundWorkEvent `json:"backgroundWork,omitempty"`
}

type v2Update struct {
	session string
	fields  SessionUpdateV2Fields
	state   json.RawMessage
	params  json.RawMessage
}

func NewV2Runtime(rpc *jsonrpc.Client, path, cwd, instructions string) *V2Runtime {
	r := &V2Runtime{rpc: rpc, path: path, cwd: cwd, instructions: instructions, changed: make(chan struct{}), failed: make(chan struct{})}
	rpc.RegisterNotificationHandler("session/update", r.receive)
	rpc.RegisterRequestHandler("session/request_permission", r.permission)
	return r
}

// The native runtime has no interactive permission responder. Apply the same
// policy to the root and its children and reject unrelated session IDs.
func (r *V2Runtime) permission(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsError("invalid permission request")
	}
	r.mu.Lock()
	owned := !r.journal.Closed && r.subagents.children.owns(r.journal.SessionID, params.SessionID)
	r.mu.Unlock()
	if !owned {
		return nil, invalidParamsError("permission request must name an owned session")
	}
	return RequestPermissionResult{Outcome: RequestPermissionOutcome{Outcome: "cancelled"}}, nil
}

func (r *V2Runtime) Start(ctx context.Context, result json.RawMessage, sessionFile string, required bool) error {
	var initialized struct {
		Capabilities struct {
			Session map[string]json.RawMessage `json:"session"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(result, &initialized); err != nil {
		return err
	}
	r.caps = initialized.Capabilities.Session
	if r.caps == nil {
		return errors.New("agent did not advertise ACP v2 session capabilities")
	}
	r.initialize = result
	r.ctx = ctx
	if err := r.lockJournal(); err != nil {
		return err
	}

	var saved v2Journal
	data, err := os.ReadFile(r.path)
	if err == nil {
		if err := json.Unmarshal(data, &saved); err != nil {
			return fmt.Errorf("read v2 journal: %w", err)
		}
		if err := saved.validate(); err != nil {
			return err
		}
		r.mu.Lock()
		r.journal = saved
		r.browser.reset(saved.SessionID, saved.BrowserStart)
		r.browser.project(saved.Events)
		r.mu.Unlock()
		_, err = r.open(ctx, "session/resume", saved.SessionID, nil, false)
		// A durable v2 conversation is authoritative even on an ordinary start.
		return err
	}
	if !os.IsNotExist(err) {
		return err
	}
	legacy, err := os.ReadFile(sessionFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if id := strings.TrimSpace(string(legacy)); id != "" {
		_, err = r.open(ctx, "session/resume", id, nil, true)
		return err
	}
	if required {
		return errors.New("required conversation could not be restored: no saved session")
	}
	_, err = r.open(ctx, "session/new", "", nil, false)
	return err
}

func (r *V2Runtime) lockJournal() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(r.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return fmt.Errorf("lock ACP v2 journal: %w", err)
	}
	r.lock = lock
	return nil
}

func (r *V2Runtime) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail(context.Canceled)
	if r.lock != nil {
		_ = r.lock.Close()
		r.lock = nil
	}
}

func (j v2Journal) validate() error {
	if j.SessionID == "" || len(j.Events) == 0 || j.Events[0].Message.Method != "session/baseline" {
		return errors.New("invalid ACP v2 journal baseline")
	}
	last := j.Events[0].Sequence
	for _, event := range j.Events[1:] {
		if event.Sequence != last+1 {
			return errors.New("invalid ACP v2 journal sequence")
		}
		last = event.Sequence
	}
	if j.Events[0].Sequence == 0 || j.Next == 0 || j.Next != last+1 {
		return errors.New("invalid ACP v2 journal cursor")
	}
	return nil
}

func (r *V2Runtime) supports(capability string) bool {
	value := r.caps[capability]
	return len(value) != 0 && value[0] == '{'
}

func (r *V2Runtime) open(ctx context.Context, method, source string, cursor json.RawMessage, replay bool) (json.RawMessage, error) {
	params := map[string]any{"cwd": r.cwd}
	if source != "" {
		params["sessionId"] = source
	}
	if len(cursor) != 0 {
		params["cursorId"] = cursor
	}
	if replay {
		params["replayFrom"] = map[string]string{"type": "start"}
	}
	if r.instructions != "" {
		if !r.supports("systemPrompt") {
			return nil, errors.New("agent does not support ACP v2 system prompts")
		}
		params["systemPrompt"] = map[string]any{
			"mode":    "append",
			"content": []map[string]string{{"type": "text", "text": r.instructions}},
		}
	}

	// Notifications may precede the lifecycle response, including those for
	// a new ID. Stage them until that response identifies the session.
	var pending []v2Update
	r.mu.Lock()
	r.pending = &pending
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var lifecycleErr error
	result, err := r.rpc.CallWithResponseHook(ctx, method, params, true, func(response *jsonrpc.Message) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.pending != &pending {
			return
		}
		r.pending = nil
		if response.Error != nil {
			if !replay {
				for _, update := range pending {
					r.record(update)
				}
			}
			return
		}
		lifecycleErr = r.completeOpen(method, source, response.Result, replay, pending)
		if lifecycleErr != nil {
			r.fail(lifecycleErr)
		}
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == &pending {
		r.pending = nil
		if err != nil {
			// An unanswered lifecycle request may already have changed the
			// agent. Restart from the last committed journal before retrying.
			r.fail(err)
		}
	}
	if err != nil {
		return nil, err
	}
	return result, lifecycleErr
}

func (r *V2Runtime) completeOpen(method, source string, result json.RawMessage, replay bool, pending []v2Update) error {
	var reply struct {
		SessionID string `json:"sessionId"`
	}
	if len(result) == 0 || result[0] != '{' || json.Unmarshal(result, &reply) != nil {
		return errors.New("invalid ACP v2 lifecycle response")
	}
	id := reply.SessionID
	if method == "session/resume" {
		if id != "" && id != source {
			return errors.New("ACP v2 resume returned a different session ID")
		}
		id = source
	}
	if id == "" || (method == "session/fork" && id == source) {
		return errors.New("ACP v2 lifecycle response did not return a new session ID")
	}

	next := r.journal
	reset := replay || next.SessionID != id
	if reset {
		next.Events = nil
		next.BrowserStart = r.browser.cursor
	}
	next.SessionID = id
	next.work = V2Background{SessionID: id}
	next.State = nil
	next.lastState = nil
	next.Closed = false
	next.Baseline = result
	baseline, err := json.Marshal(struct {
		SessionID string          `json:"sessionId"`
		Reset     bool            `json:"reset"`
		Replay    bool            `json:"replay"`
		Result    json.RawMessage `json:"result"`
	}{id, reset, replay, result})
	if err != nil {
		return err
	}
	next.append("session/baseline", baseline)
	if !reset {
		next.Events[len(next.Events)-1].Work = next.work.Suspend()
	}
	children := v2Subagents{replaying: replay}
	replaying := replay
	for _, update := range pending {
		if !children.accept(id, update.session, update.fields.Kind, update.state) {
			continue
		}
		if update.session == id && update.fields.Kind == "replay_complete" {
			if !replaying {
				continue
			}
			replaying = false
		}
		next.apply(update, replaying)
		if update.session == id && update.fields.Kind == "replay_complete" {
			next.Events[len(next.Events)-1].Work = next.work.Suspend()
		}
	}
	if replaying {
		return errors.New("ACP v2 replay ended without replay_complete")
	}
	if err := r.commit(next); err != nil {
		return err
	}
	r.subagents = children
	return nil
}

func (r *V2Runtime) receive(params json.RawMessage) {
	var notification SessionUpdateV2Params
	if err := json.Unmarshal(params, &notification); err != nil || notification.SessionID == "" {
		return
	}
	var kind struct {
		Name string `json:"sessionUpdate"`
	}
	if err := json.Unmarshal(notification.Update.data, &kind); err != nil || kind.Name == "" {
		return
	}
	fields := SessionUpdateV2Fields{Kind: kind.Name}
	if kind.Name == "state_update" {
		state, err := notification.Update.Decode()
		if err == nil {
			fields = state
		}
	}
	update := v2Update{session: notification.SessionID, fields: fields, state: notification.Update.data, params: params}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending != nil {
		*r.pending = append(*r.pending, update)
		return
	}
	r.record(update)
}

func (r *V2Runtime) record(update v2Update) {
	if r.err != nil || r.journal.Closed {
		return
	}
	children := r.subagents
	switch update.fields.Kind {
	case "subagent_update":
		children.children = maps.Clone(children.children)
		children.live = maps.Clone(children.live)
	case "state_update":
		if update.session != r.journal.SessionID {
			children.children = maps.Clone(children.children)
		}
	case "replay_complete":
		children.live = maps.Clone(children.live)
	}
	if !children.accept(r.journal.SessionID, update.session, update.fields.Kind, update.state) {
		return
	}
	next := r.journal
	next.work = next.work.Clone()
	if !next.apply(update, false) {
		return
	}
	if err := r.commit(next); err != nil {
		log.Printf("[acp-server] ACP v2 journal: %v", err)
		return
	}
	r.subagents = children
}

func (j *v2Journal) append(method string, params json.RawMessage) {
	if j.Next == 0 {
		j.Next = 1
	}
	j.Events = append(j.Events, v2Event{Sequence: j.Next, Message: jsonrpc.Message{JSONRPC: "2.0", Method: method, Params: params}})
	j.Next++
}

func (j *v2Journal) apply(update v2Update, replaying bool) bool {
	if update.session == j.SessionID && update.fields.Kind == "state_update" && update.fields.State != "" && !replaying {
		// State reports are complete snapshots. Compare JSON values so a
		// retransmission with different object key order is still idempotent.
		if equalV2JSON(j.lastState, update.params) {
			return false
		}
		j.State = update.state
		j.lastState = update.params
	}
	j.append("session/update", update.params)
	j.Events[len(j.Events)-1].Work = j.work.Observe(SessionUpdateV2Params{
		SessionID: update.session,
		Update:    WireV2[SessionUpdateV2Fields]{data: update.state},
	})
	return true
}

func equalV2JSON(a, b json.RawMessage) bool {
	// Canonicalize objects without coercing JSON numbers to float64.
	canonical := func(raw json.RawMessage) string {
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		var value any
		if decoder.Decode(&value) != nil {
			return ""
		}
		result, _ := json.Marshal(value)
		return string(result)
	}
	return canonical(a) == canonical(b)
}

func (r *V2Runtime) commit(next v2Journal) error {
	if r.err != nil {
		return r.err
	}
	data, err := json.Marshal(next)
	if err == nil {
		err = writeV2Journal(r.path, data)
	}
	if err != nil {
		r.fail(fmt.Errorf("persist v2 session: %w", err))
		return r.err
	}
	previousNext := r.journal.Next
	if r.browser.terminal == nil || next.Events[0].Sequence >= previousNext {
		r.browser.reset(next.SessionID, next.BrowserStart)
		previousNext = next.Events[0].Sequence
	}
	r.browser.project(next.Events[previousNext-next.Events[0].Sequence:])
	r.journal = next
	close(r.changed)
	r.changed = make(chan struct{})
	return nil
}

func (r *V2Runtime) fail(err error) {
	if r.err == nil {
		r.err = err
		close(r.failed)
	}
}

func writeV2Journal(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".acp-v2-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) //nolint:errcheck
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close() //nolint:errcheck
	return parent.Sync()
}
