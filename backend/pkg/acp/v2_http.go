package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

func (r *V2Runtime) StartListener(ctx context.Context, listener net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeV2JSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /session", r.session)
	mux.HandleFunc("GET /status", r.status)
	mux.HandleFunc("GET /messages", r.messages)
	mux.HandleFunc("GET /sse", r.stream)
	mux.HandleFunc("GET /events", r.statusStream)
	mux.HandleFunc("POST /rpc", r.handleRPC)
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-r.failed:
		cancel()
		_ = server.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.err
	case <-ctx.Done():
		cancel()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		return server.Shutdown(shutdown)
	}
}

func (r *V2Runtime) session(w http.ResponseWriter, _ *http.Request) {
	r.mu.Lock()
	id, state, closed := r.journal.SessionID, r.journal.State, r.journal.Closed
	baseline := r.journal.Baseline
	subagents := r.subagents.snapshot()
	sequence := r.journal.Next - 1
	busy := r.journal.work.Busy()
	r.mu.Unlock()
	writeV2JSON(w, map[string]any{
		"protocolVersion": ProtocolVersionV2, "sessionId": id,
		"initialize": r.initialize, "baseline": baseline, "state": state, "closed": closed, "sequence": sequence,
		"busy": busy, "subagents": subagents,
	})
}

func (r *V2Runtime) status(w http.ResponseWriter, _ *http.Request) {
	r.mu.Lock()
	state := r.journal.State
	r.mu.Unlock()
	var fields SessionUpdateV2Fields
	_ = json.Unmarshal(state, &fields)
	status := fields.State
	if status == "" {
		status = "unknown"
	}
	writeV2JSON(w, map[string]string{"status": status})
}

type v2ViewMessage struct {
	jsonrpc.Message
	BackgroundWork []BackgroundWorkEvent `json:"backgroundWork,omitempty"`
}

func (event v2Event) view() v2ViewMessage {
	return v2ViewMessage{Message: event.Message, BackgroundWork: event.Work}
}

func (r *V2Runtime) messages(w http.ResponseWriter, req *http.Request) {
	browser := req.URL.Query().Get("view") == "browser"
	r.mu.Lock()
	events := r.journal.Events
	cursor := r.journal.Next - 1
	if browser {
		events, cursor = r.browser.events, r.browser.cursor
	}
	r.mu.Unlock()
	messages := make([]v2ViewMessage, 0, len(events))
	for _, event := range events {
		messages = append(messages, event.view())
	}
	if browser || req.URL.Query().Get("format") == "history" {
		writeV2JSON(w, map[string]any{"messages": messages, "lastEventId": cursor})
		return
	}
	writeV2JSON(w, messages)
}

func (r *V2Runtime) stream(w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	browser := query.Get("view") == "browser"
	raw := req.Header.Get("Last-Event-ID")
	if raw == "" {
		// A newly constructed EventSource sends its saved cursor in the URL.
		raw = query.Get("lastEventId")
	}
	var cursor uint64
	if raw != "" {
		var err error
		cursor, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			http.Error(w, "invalid Last-Event-ID", http.StatusBadRequest)
			return
		}
	}
	r.mu.Lock()
	future := cursor >= r.journal.Next
	if browser {
		future = cursor > r.browser.cursor
	}
	r.mu.Unlock()
	if future {
		http.Error(w, "Last-Event-ID is ahead of the journal", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	stream := http.NewResponseController(w)
	if stream.Flush() != nil {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		r.mu.Lock()
		events := r.journal.Events
		if browser {
			events = r.browser.events
		}
		index := sort.Search(len(events), func(i int) bool { return events[i].Sequence > cursor })
		changed := r.changed
		r.mu.Unlock()
		for _, event := range events[index:] {
			data, err := json.Marshal(event.view())
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.Sequence, data); err != nil || stream.Flush() != nil {
				return
			}
			cursor = event.Sequence
		}
		select {
		case <-req.Context().Done():
			return
		case <-changed:
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil || stream.Flush() != nil {
				return
			}
		}
	}
}

// statusStream provides the agentapi status stream used by the session UI.
func (r *V2Runtime) statusStream(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	stream := http.NewResponseController(w)
	previous := ""
	for {
		r.mu.Lock()
		state, changed := r.journal.State, r.changed
		r.mu.Unlock()
		var fields SessionUpdateV2Fields
		_ = json.Unmarshal(state, &fields)
		status := "stable"
		if fields.State == "running" {
			status = "running"
		}
		if status != previous {
			if _, err := fmt.Fprintf(w, "event: status_change\ndata: {\"status\":%q}\n\n", status); err != nil || stream.Flush() != nil {
				return
			}
			previous = status
		}
		select {
		case <-req.Context().Done():
			return
		case <-changed:
		}
	}
}

func (r *V2Runtime) handleRPC(w http.ResponseWriter, req *http.Request) {
	body := http.MaxBytesReader(w, req.Body, 16<<20)
	var call jsonrpc.Message
	if err := json.NewDecoder(body).Decode(&call); err != nil || call.JSONRPC != "2.0" || call.Method == "" || call.Error != nil || call.Result != nil {
		writeV2JSON(w, jsonrpc.Message{JSONRPC: "2.0", Error: &jsonrpc.RPCError{Code: -32600, Message: "invalid JSON-RPC request"}})
		return
	}
	result, err := r.dispatch(req.Context(), call)
	if call.ID == nil && err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	reply := jsonrpc.Message{JSONRPC: "2.0", ID: call.ID, Result: result}
	if err != nil {
		if !errors.As(err, &reply.Error) {
			reply.Error = &jsonrpc.RPCError{Code: -32000, Message: err.Error()}
		}
	}
	writeV2JSON(w, reply)
}

func (r *V2Runtime) dispatch(ctx context.Context, request jsonrpc.Message) (json.RawMessage, error) {
	method := request.Method
	switch method {
	case "session/load", "session/resume", "session/fork", "session/close":
		r.operations.Lock()
		defer r.operations.Unlock()
	default:
		r.operations.RLock()
		defer r.operations.RUnlock()
	}
	if method != "session/cancel" && request.ID == nil {
		return nil, &jsonrpc.RPCError{Code: -32600, Message: "request requires an ID"}
	}
	if method == "session/list" {
		// The runtime is scoped to one conversation. Do not expose the
		// adapter's unrelated sessions on a shared host.
		r.mu.Lock()
		id := r.journal.SessionID
		r.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": []map[string]string{{"sessionId": id, "cwd": r.cwd}}})
	}
	var params struct {
		SessionID  string          `json:"sessionId"`
		WorkType   string          `json:"workType"`
		TaskID     string          `json:"asyncTaskId"`
		CursorID   json.RawMessage `json:"cursorId"`
		ReplayFrom *struct {
			Type string `json:"type"`
		} `json:"replayFrom"`
	}
	if err := json.Unmarshal(request.Params, &params); err != nil {
		return nil, invalidParamsError("sessionId must identify the current conversation")
	}
	r.mu.Lock()
	id, closed := r.journal.SessionID, r.journal.Closed
	childCancel := !closed && method == "session/cancel" && r.subagents.children.canCancel(params.SessionID)
	r.mu.Unlock()
	if params.SessionID != id && childCancel {
		return json.RawMessage("{}"), r.rpc.Notify(method, request.Params)
	}
	if params.SessionID == "" || params.SessionID != id {
		return nil, &jsonrpc.RPCError{Code: -32602, Message: "sessionId must identify the current conversation"}
	}
	if closed && method != "session/resume" && method != "session/load" && method != "session/close" {
		return nil, &jsonrpc.RPCError{Code: -32002, Message: "session is closed"}
	}
	switch method {
	case "session/cancel":
		return json.RawMessage("{}"), r.rpc.Notify(method, request.Params)
	case "_session/async_task/stop":
		r.mu.Lock()
		call, finish, err := r.journal.work.PrepareCancel(params.WorkType, params.TaskID)
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		result, err := call.Send(ctx, r.rpc)
		r.mu.Lock()
		defer r.mu.Unlock()
		next := r.journal
		next.work = next.work.Clone()
		if events := finish(&next.work, err == nil); len(events) > 0 {
			next.append("_ccplant/background_work", nil)
			next.Events[len(next.Events)-1].Work = events
			if commitErr := r.commit(next); commitErr != nil {
				return nil, commitErr
			}
		} else {
			r.journal.work = next.work
		}
		return result, err
	case "session/prompt", "session/set_config_option", "session/status", "session/options":
		return r.rpc.Call(ctx, method, request.Params)
	case "session/load", "session/resume":
		if params.ReplayFrom != nil && params.ReplayFrom.Type != "start" {
			return nil, &jsonrpc.RPCError{Code: -32602, Message: "only replayFrom type start is supported"}
		}
		return r.open(r.ctx, "session/resume", id, nil, method == "session/load" || params.ReplayFrom != nil)
	case "session/fork":
		if !r.supports("fork") {
			return nil, &jsonrpc.RPCError{Code: -32601, Message: "agent does not advertise session/fork"}
		}
		return r.open(r.ctx, method, id, params.CursorID, false)
	case "session/close":
		if closed {
			return json.RawMessage("{}"), nil
		}
		closeCtx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		defer cancel()
		var commitErr error
		result, err := r.rpc.CallWithResponseHook(closeCtx, method, request.Params, false, func(response *jsonrpc.Message) {
			if response.Error != nil && response.Error.Code != -32002 {
				return
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			next := r.journal
			next.Closed = true
			next.State = nil
			next.append("session/closed", request.Params)
			next.Events[len(next.Events)-1].Work = next.work.Suspend()
			commitErr = r.commit(next)
			if commitErr == nil {
				r.subagents = v2Subagents{}
			}
		})
		var rpcErr *jsonrpc.RPCError
		if err != nil {
			if errors.As(err, &rpcErr) {
				if rpcErr.Code != -32002 {
					return nil, err
				}
				result = json.RawMessage("{}")
			} else {
				r.mu.Lock()
				r.fail(err)
				r.mu.Unlock()
				return nil, err
			}
		}
		if commitErr != nil {
			return nil, commitErr
		}
		return result, nil
	default:
		return nil, &jsonrpc.RPCError{Code: -32601, Message: "unsupported ACP v2 runtime method"}
	}
}

func writeV2JSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
