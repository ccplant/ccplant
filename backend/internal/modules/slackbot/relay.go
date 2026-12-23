package slackbot

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const relayFlushDelay = 900 * time.Millisecond

// WorkerRelay multiplexes canonical ACP JSON-RPC updates into Slack threads.
// One live stream is kept per assigned session. New sessions replay from the
// start until a cursor is available, and reconnects resume from that cursor.
type WorkerRelay struct {
	baseURL, token string
	client         *http.Client
	poster         SlackEventClient
	outbox         DeliveryOutbox
	mu             sync.Mutex
	running        map[string]relayRun
}

type relayRun struct {
	assignment RelayAssignment
	cancel     context.CancelFunc
}

type relayEvent struct {
	id, data string
	err      error
}

func NewWorkerRelay(baseURL, token string, poster SlackEventClient) *WorkerRelay {
	return &WorkerRelay{baseURL: strings.TrimRight(baseURL, "/"), token: token, client: &http.Client{}, poster: poster, running: make(map[string]relayRun)}
}

func (r *WorkerRelay) WithDeliveryOutbox(outbox DeliveryOutbox) *WorkerRelay {
	r.outbox = outbox
	return r
}

func (r *WorkerRelay) Ensure(parent context.Context, assignment RelayAssignment, botToken, initialEventID string) {
	if assignment.SessionID == "" || assignment.BotID == "" || assignment.Channel == "" || assignment.ThreadTS == "" || assignment.WorkspaceID == "" || assignment.MemberID == "" || botToken == "" || r.poster == nil {
		return
	}
	r.mu.Lock()
	if current, ok := r.running[assignment.SessionID]; ok {
		if current.assignment == assignment {
			r.mu.Unlock()
			return
		}
		current.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	r.running[assignment.SessionID] = relayRun{assignment: assignment, cancel: cancel}
	r.mu.Unlock()
	go r.run(ctx, assignment, botToken, initialEventID)
}

func (r *WorkerRelay) run(ctx context.Context, assignment RelayAssignment, botToken, initialEventID string) {
	defer func() {
		r.mu.Lock()
		if current, ok := r.running[assignment.SessionID]; ok && current.assignment == assignment {
			delete(r.running, assignment.SessionID)
		}
		r.mu.Unlock()
	}()
	lastID := initialEventID
	for ctx.Err() == nil {
		next, err := r.streamOnce(ctx, assignment, botToken, lastID)
		if next != "" {
			lastID = next
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("[SLACK_RELAY] stream dropped for session %s: %v", assignment.SessionID, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (r *WorkerRelay) streamOnce(ctx context.Context, assignment RelayAssignment, botToken, lastID string) (string, error) {
	query := url.Values{"slackbot_id": {assignment.BotID}, "channel": {assignment.Channel}, "thread_ts": {assignment.ThreadTS}, "workspace_id": {assignment.WorkspaceID}, "member_id": {assignment.MemberID}}
	endpoint := r.baseURL + "/internal/slack-worker/sessions/" + url.PathEscape(assignment.SessionID) + "/events?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return lastID, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return lastID, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return lastID, fmt.Errorf("relay API returned %d", resp.StatusCode)
	}

	var pending strings.Builder
	pendingLastID := ""
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		<-timer.C
	}
	defer timer.Stop()
	flush := func() error {
		text := pending.String()
		pending.Reset()
		if strings.TrimSpace(text) == "" {
			return nil
		}
		if r.outbox != nil && pendingLastID != "" {
			_, err := r.outbox.EnqueueSlackDelivery(ctx, assignment, pendingLastID, text, assignment.SessionID+":"+pendingLastID)
			if err != nil {
				pending.WriteString(text)
				return err
			}
		} else if err := r.poster.PostMessage(ctx, assignment.Channel, assignment.ThreadTS, text, botToken); err != nil {
			pending.WriteString(text)
			return err
		}
		if pendingLastID != "" {
			// A durable outbox enqueue is the relay handoff point. Delivery retries
			// and terminal poison-row handling must not stop this SSE reader or
			// prevent later agent chunks from being persisted independently.
			lastID = pendingLastID
			pendingLastID = ""
		}
		return nil
	}

	events := scanRelaySSE(ctx, resp.Body)
	for {
		select {
		case <-ctx.Done():
			return lastID, ctx.Err()
		case <-timer.C:
			if err := flush(); err != nil {
				return lastID, err
			}
		case event, ok := <-events:
			if !ok {
				return lastID, flush()
			}
			if event.err != nil {
				_ = flush()
				return lastID, event.err
			}
			if text := relayAgentText(event.data); text != "" {
				pending.WriteString(text)
				if event.id != "" {
					pendingLastID = event.id
				}
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(relayFlushDelay)
			} else if event.id != "" && pending.Len() == 0 {
				// Non-delivery frames can advance immediately. Agent chunks advance
				// only after their durable Slack delivery has been enqueued.
				lastID = event.id
			}
		}
	}
}

func scanRelaySSE(ctx context.Context, body io.Reader) <-chan relayEvent {
	events := make(chan relayEvent, 8)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
		var event relayEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "id: "):
				event.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				event.data = strings.TrimPrefix(line, "data: ")
			case line == "" && event.data != "":
				select {
				case events <- event:
				case <-ctx.Done():
					return
				}
				event = relayEvent{}
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case events <- relayEvent{err: err}:
			case <-ctx.Done():
			}
		}
	}()
	return events
}

func relayAgentText(data string) string {
	var frame struct {
		Method string `json:"method"`
		Params struct {
			Update struct {
				Kind    string                      `json:"sessionUpdate"`
				Content struct{ Type, Text string } `json:"content"`
			} `json:"update"`
		} `json:"params"`
	}
	if json.Unmarshal([]byte(data), &frame) != nil || frame.Method != "session/update" || frame.Params.Update.Kind != "agent_message_chunk" || frame.Params.Update.Content.Type != "text" {
		return ""
	}
	return frame.Params.Update.Content.Text
}
