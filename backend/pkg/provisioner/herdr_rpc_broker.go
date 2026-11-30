package provisioner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strconv"
	"sync"
)

type herdrRPCCall struct {
	originalID json.RawMessage
	response   chan herdrRPCResult
}

type herdrRPCResult struct {
	body []byte
	err  error
}

// herdrRPCBroker multiplexes all HTTP RPC calls over one long-lived hc
// connection. IDs are rewritten at the boundary because separate browser
// clients are allowed to reuse the same JSON-RPC id.
type herdrRPCBroker struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	pending map[string]*herdrRPCCall
	nextID  uint64
	closed  bool
}

func (s *Server) herdrRPCBroker() *herdrRPCBroker {
	s.herdrRPCMu.Lock()
	defer s.herdrRPCMu.Unlock()
	if s.herdrRPC == nil {
		s.herdrRPC = &herdrRPCBroker{pending: make(map[string]*herdrRPCCall)}
	}
	return s.herdrRPC
}

func (s *Server) closeHerdrRPC() {
	s.herdrRPCMu.Lock()
	broker := s.herdrRPC
	s.herdrRPC = nil
	s.herdrRPCMu.Unlock()
	if broker != nil {
		broker.Close()
	}
}

func (b *herdrRPCBroker) Call(ctx context.Context, body []byte) ([]byte, error) {
	var request map[string]json.RawMessage
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	originalID := append(json.RawMessage(nil), request["id"]...)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errors.New("herdr RPC broker is closed")
	}
	if err := b.startLocked(); err != nil {
		b.mu.Unlock()
		return nil, err
	}
	b.nextID++
	internalID := strconv.FormatUint(b.nextID, 10)
	request["id"], _ = json.Marshal("ccplant-" + internalID)
	forwarded, err := json.Marshal(request)
	if err != nil {
		b.mu.Unlock()
		return nil, err
	}
	call := &herdrRPCCall{originalID: originalID, response: make(chan herdrRPCResult, 1)}
	b.pending[internalID] = call
	_, err = b.stdin.Write(append(forwarded, '\n'))
	if err != nil {
		delete(b.pending, internalID)
		b.stopLocked(fmt.Errorf("write hc connect: %w", err))
		b.mu.Unlock()
		return nil, err
	}
	b.mu.Unlock()

	select {
	case result := <-call.response:
		return result.body, result.err
	case <-ctx.Done():
		b.mu.Lock()
		delete(b.pending, internalID)
		b.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (b *herdrRPCBroker) startLocked() error {
	if b.cmd != nil {
		return nil
	}
	cmd := exec.Command("hc", "connect")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start hc connect: %w", err)
	}
	b.cmd = cmd
	b.stdin = stdin
	go b.readResponses(cmd, stdout)
	return nil
}

func (b *herdrRPCBroker) readResponses(cmd *exec.Cmd, stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 8<<20)
	for scanner.Scan() {
		b.dispatchResponse(cmd, scanner.Bytes())
	}
	err := scanner.Err()
	if waitErr := cmd.Wait(); err == nil {
		err = waitErr
	}
	if err == nil {
		err = io.EOF
	}
	b.mu.Lock()
	if b.cmd == cmd {
		b.stopLocked(fmt.Errorf("hc connect ended: %w", err))
	}
	b.mu.Unlock()
}

func (b *herdrRPCBroker) dispatchResponse(cmd *exec.Cmd, line []byte) {
	var response map[string]json.RawMessage
	if err := json.Unmarshal(line, &response); err != nil {
		log.Printf("[PROVISIONER] Ignoring invalid hc connect response: %v", err)
		return
	}
	var wireID string
	if err := json.Unmarshal(response["id"], &wireID); err != nil {
		// Notifications do not belong to an HTTP request.
		return
	}
	const prefix = "ccplant-"
	if len(wireID) <= len(prefix) || wireID[:len(prefix)] != prefix {
		return
	}
	internalID := wireID[len(prefix):]

	b.mu.Lock()
	if b.cmd != cmd {
		b.mu.Unlock()
		return
	}
	call := b.pending[internalID]
	delete(b.pending, internalID)
	b.mu.Unlock()
	if call == nil {
		return
	}
	response["id"] = call.originalID
	body, err := json.Marshal(response)
	call.response <- herdrRPCResult{body: body, err: err}
}

func (b *herdrRPCBroker) stopLocked(err error) {
	if b.stdin != nil {
		_ = b.stdin.Close()
	}
	if b.cmd != nil && b.cmd.Process != nil {
		_ = b.cmd.Process.Kill()
	}
	b.cmd = nil
	b.stdin = nil
	for id, call := range b.pending {
		delete(b.pending, id)
		call.response <- herdrRPCResult{err: err}
	}
}

func (b *herdrRPCBroker) Close() {
	b.mu.Lock()
	b.closed = true
	b.stopLocked(errors.New("herdr RPC broker closed"))
	b.mu.Unlock()
}
