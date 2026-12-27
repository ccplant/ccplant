// Package jsonrpc implements a JSON-RPC 2.0 client over an io.ReadWriter (e.g. stdio).
// It supports bidirectional RPC: both the caller and the remote peer can initiate requests,
// and either side may send notifications (messages without an id).
package jsonrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
)

// ----------------------------------------------------------------------------
// Wire types
// ----------------------------------------------------------------------------

// Message is the union type for all JSON-RPC 2.0 messages.
type Message struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *RPCError        `json:"error,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
}

// ----------------------------------------------------------------------------
// Handler types
// ----------------------------------------------------------------------------

// RequestHandler handles an inbound request from the remote peer.
// It must return a result (to be serialised) or an error.
type RequestHandler func(ctx context.Context, params json.RawMessage) (interface{}, error)

// NotificationHandler handles an inbound notification (no response expected).
type NotificationHandler func(params json.RawMessage)

// ----------------------------------------------------------------------------
// Client
// ----------------------------------------------------------------------------

type pendingCall struct {
	reply      chan *Message
	onResponse func(*Message)
}

// Client is a bidirectional JSON-RPC 2.0 client that communicates over a
// pair of io.Reader/io.Writer (typically stdin/stdout of a subprocess).
type Client struct {
	encoder *json.Encoder
	decoder *json.Decoder

	mu     sync.Mutex // guards encoder
	nextID atomic.Int64

	pendingMu    sync.Mutex
	pending      map[string]pendingCall // id → response channel
	privateCalls map[string]bool

	reqHandlers   map[string]RequestHandler
	notifHandlers map[string]NotificationHandler

	verbose bool
	rawLog  bool
	strict  bool
}

// New creates a new Client.
func New(r io.Reader, w io.Writer, verbose bool) *Client {
	return &Client{
		encoder:       json.NewEncoder(w),
		decoder:       json.NewDecoder(r),
		pending:       make(map[string]pendingCall),
		privateCalls:  make(map[string]bool),
		reqHandlers:   make(map[string]RequestHandler),
		notifHandlers: make(map[string]NotificationHandler),
		verbose:       verbose,
		rawLog:        verbose || envBool("AGENTAPI_ACP_RAW_LOG"),
	}
}

// RequireValidEnvelopes enables envelope validation before Listen starts.
func (c *Client) RequireValidEnvelopes() {
	c.strict = true
}

func envBool(name string) bool {
	switch os.Getenv(name) {
	case "1", "true", "TRUE", "True", "yes", "YES", "on", "ON":
		return true
	default:
		return false
	}
}

// RegisterRequestHandler registers a handler for inbound requests from the
// remote peer (bidirectional RPC – the peer initiates the call).
func (c *Client) RegisterRequestHandler(method string, h RequestHandler) {
	c.reqHandlers[method] = h
}

// RegisterNotificationHandler registers a handler for inbound notifications.
func (c *Client) RegisterNotificationHandler(method string, h NotificationHandler) {
	c.notifHandlers[method] = h
}

// Call sends a JSON-RPC request and waits for the response.
func (c *Client) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	return c.CallWithResponseHook(ctx, method, params, false, nil)
}

// CallPrivate sends a JSON-RPC request without logging its payload or response.
func (c *Client) CallPrivate(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	return c.CallWithResponseHook(ctx, method, params, true, nil)
}

// CallWithResponseHook invokes the hook on the reader before dispatching later messages.
func (c *Client) CallWithResponseHook(ctx context.Context, method string, params interface{}, private bool, hook func(*Message)) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	idStr := fmt.Sprintf("%d", id)
	idRaw, _ := json.Marshal(idStr)

	paramBytes, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("jsonrpc: marshal params: %w", err)
	}

	msg := Message{
		JSONRPC: "2.0",
		ID:      (*json.RawMessage)(&idRaw),
		Method:  method,
		Params:  paramBytes,
	}

	replyCh := make(chan *Message, 1)
	c.pendingMu.Lock()
	c.pending[idStr] = pendingCall{reply: replyCh, onResponse: hook}
	if private {
		c.privateCalls[idStr] = true
	}
	c.pendingMu.Unlock()

	if err := c.sendMessage(msg, private); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, idStr)
		delete(c.privateCalls, idStr)
		c.pendingMu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, idStr)
		c.pendingMu.Unlock()
		return nil, ctx.Err()
	case reply := <-replyCh:
		if reply.Error != nil {
			return nil, reply.Error
		}
		return reply.Result, nil
	}
}

// Notify sends a JSON-RPC notification (no id, no response expected).
func (c *Client) Notify(method string, params interface{}) error {
	paramBytes, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal params: %w", err)
	}
	msg := Message{
		JSONRPC: "2.0",
		Method:  method,
		Params:  paramBytes,
	}
	return c.send(msg)
}

// Respond sends a JSON-RPC response to a remote request.
func (c *Client) Respond(id json.RawMessage, result interface{}, rpcErr *RPCError) error {
	return c.respond(id, result, rpcErr, false)
}

func (c *Client) respond(id json.RawMessage, result interface{}, rpcErr *RPCError, private bool) error {
	msg := Message{
		JSONRPC: "2.0",
		ID:      (*json.RawMessage)(&id),
	}
	if rpcErr != nil {
		msg.Error = rpcErr
	} else {
		b, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("jsonrpc: marshal result: %w", err)
		}
		msg.Result = b
	}
	return c.sendMessage(msg, private)
}

func (c *Client) send(msg Message) error {
	return c.sendMessage(msg, false)
}

func (c *Client) sendMessage(msg Message, private bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rawLog && !private {
		raw, _ := json.Marshal(msg)
		log.Printf("[acp-raw-json] --> %s", raw)
	}
	return c.encoder.Encode(msg)
}

// Listen starts the receive loop. It blocks until the context is cancelled or
// the underlying reader returns an error (e.g. EOF on process exit).
// Call this in a goroutine.
func (c *Client) Listen(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		var raw json.RawMessage
		if err := c.decoder.Decode(&raw); err != nil {
			if err == io.EOF {
				return fmt.Errorf("jsonrpc: connection closed")
			}
			return fmt.Errorf("jsonrpc: decode: %w", err)
		}

		var msg Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			return fmt.Errorf("jsonrpc: unmarshal: %w", err)
		}

		if c.strict && !msg.validEnvelope() {
			return errors.New("invalid ACP JSON-RPC envelope")
		}

		if private := c.privateResponse(&msg); c.rawLog && msg.Method != "elicitation/create" && !private {
			log.Printf("[acp-raw-json] <-- %s", raw)
		}
		c.dispatch(ctx, &msg)
	}
}

func (m *Message) validEnvelope() bool {
	if m.JSONRPC != "2.0" {
		return false
	}
	if m.Method != "" {
		return m.Result == nil && m.Error == nil
	}
	return m.ID != nil && (m.Result == nil) != (m.Error == nil)
}

// A late response can echo request data even after the call was cancelled.
func (c *Client) privateResponse(msg *Message) bool {
	if msg.ID == nil || msg.Method != "" {
		return false
	}
	var id string
	_ = json.Unmarshal(*msg.ID, &id)
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	private := c.privateCalls[id]
	delete(c.privateCalls, id)
	return private
}

func (c *Client) dispatch(ctx context.Context, msg *Message) {
	switch {
	// Response to one of our outgoing calls
	case msg.ID != nil && msg.Method == "":
		idStr := ""
		_ = json.Unmarshal(*msg.ID, &idStr)
		c.pendingMu.Lock()
		call, ok := c.pending[idStr]
		if ok {
			delete(c.pending, idStr)
			if call.onResponse != nil {
				call.onResponse(msg)
			}
			call.reply <- msg
		}
		c.pendingMu.Unlock()

	// Inbound request from the remote peer (bidirectional RPC)
	case msg.ID != nil && msg.Method != "":
		id := *msg.ID
		h, ok := c.reqHandlers[msg.Method]
		if !ok {
			_ = c.Respond(id, nil, &RPCError{
				Code:    -32601,
				Message: "Method not found: " + msg.Method,
			})
			return
		}
		go func() {
			result, err := h(ctx, msg.Params)
			if err != nil {
				var rpcErr *RPCError
				if !errors.As(err, &rpcErr) {
					rpcErr = &RPCError{Code: -32000, Message: err.Error()}
				}
				_ = c.Respond(id, nil, rpcErr)
				return
			}
			_ = c.respond(id, result, nil, msg.Method == "elicitation/create")
		}()

	// Notification (no id)
	// NOTE: handlers are called synchronously (no goroutine) to preserve the
	// order in which notifications arrive.  Notification handlers must not
	// block; use a non-blocking channel send or similar.
	case msg.ID == nil && msg.Method != "":
		if h, ok := c.notifHandlers[msg.Method]; ok {
			h(msg.Params)
		}
	}
}
