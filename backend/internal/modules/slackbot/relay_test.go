package slackbot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type relaySlackClient struct {
	mu       sync.Mutex
	messages []string
	err      error
}

type relayOutbox struct {
	mu          sync.Mutex
	assignments []RelayAssignment
	cursors     []string
	messages    []string
	keys        []string
	enqueueErr  error
}

func (*relayOutbox) EnqueueAgentDelivery(context.Context, RelayAssignment, string, string) (string, error) {
	return "", errors.New("unexpected agent delivery")
}

func (o *relayOutbox) EnqueueSlackDelivery(_ context.Context, assignment RelayAssignment, cursor, message, key string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.assignments = append(o.assignments, assignment)
	o.cursors = append(o.cursors, cursor)
	o.messages = append(o.messages, message)
	o.keys = append(o.keys, key)
	return "delivery-1", o.enqueueErr
}

func (*relaySlackClient) ResolveChannelName(context.Context, string, string) (string, error) {
	return "", nil
}
func (*relaySlackClient) GetBotToken(context.Context, string, string) (string, error) { return "", nil }
func (*relaySlackClient) FetchThreadReplies(context.Context, string, string, string) ([]SlackMessage, error) {
	return nil, nil
}
func (c *relaySlackClient) PostMessage(_ context.Context, _, _, message, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = append(c.messages, message)
	return c.err
}
func (c *relaySlackClient) PostMessageBlocks(context.Context, string, string, string, []SlackMessageBlock, string) error {
	return errors.New("unexpected block message")
}
func (c *relaySlackClient) PostEphemeral(context.Context, string, string, string, string, string) error {
	return nil
}

func TestWorkerRelayDoesNotAckBeforeSlackPost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "id: 8\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"retry me\"}}}}\n\n")
	}))
	defer server.Close()
	poster := &relaySlackClient{err: errors.New("Slack unavailable")}
	relay := NewWorkerRelay(server.URL, "token", poster)
	lastID, err := relay.streamOnce(context.Background(), RelayAssignment{SessionID: "s", BotID: "b", Channel: "C", ThreadTS: "1", WorkspaceID: "T", MemberID: "U"}, "xoxb", "7")
	require.Error(t, err)
	require.Equal(t, "7", lastID, "failed Slack delivery must be replayed after reconnect")
}

func TestWorkerRelayReadsCanonicalACPChunks(t *testing.T) {
	var gotAuth, gotBot, gotChannel, gotThread string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotBot, gotChannel, gotThread = r.URL.Query().Get("slackbot_id"), r.URL.Query().Get("channel"), r.URL.Query().Get("thread_ts")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "id: 41\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"hello \"}}}}\n\n")
		_, _ = fmt.Fprint(w, "id: 42\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"world\"}}}}\n\n")
	}))
	defer server.Close()

	poster := &relaySlackClient{}
	relay := NewWorkerRelay(server.URL, "scoped-token", poster)
	lastID, err := relay.streamOnce(context.Background(), RelayAssignment{SessionID: "session-1", BotID: "bot-1", Channel: "C1", ThreadTS: "1.2", WorkspaceID: "T1", MemberID: "U1"}, "xoxb-token", "")
	require.NoError(t, err)
	require.Equal(t, "42", lastID)
	require.Equal(t, "Bearer scoped-token", gotAuth)
	require.Equal(t, "bot-1", gotBot)
	require.Equal(t, "C1", gotChannel)
	require.Equal(t, "1.2", gotThread)
	require.Equal(t, []string{"hello world"}, poster.messages)
}

func TestWorkerRelayPersistsSlackDeliveryBeforeAdvancingCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "id: 42\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"persist me\"}}}}\n\n")
	}))
	defer server.Close()

	poster := &relaySlackClient{}
	outbox := &relayOutbox{}
	assignment := RelayAssignment{SessionID: "session-1", BotID: "bot-1", Channel: "C1", ThreadTS: "1.2", WorkspaceID: "T1", MemberID: "U1"}
	relay := NewWorkerRelay(server.URL, "scoped-token", poster).WithDeliveryOutbox(outbox)
	lastID, err := relay.streamOnce(context.Background(), assignment, "xoxb-token", "41")
	require.NoError(t, err)
	require.Equal(t, "42", lastID)
	require.Equal(t, []RelayAssignment{assignment}, outbox.assignments)
	require.Equal(t, []string{"42"}, outbox.cursors)
	require.Equal(t, []string{"persist me"}, outbox.messages)
	require.Equal(t, []string{"session-1:42"}, outbox.keys)
	require.Empty(t, poster.messages, "relay must not bypass the durable outbox")
}

func TestWorkerRelayDoesNotAdvanceCursorBeforeDurableEnqueue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "id: 42\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"persist me\"}}}}\n\n")
	}))
	defer server.Close()

	outbox := &relayOutbox{enqueueErr: errors.New("outbox unavailable")}
	relay := NewWorkerRelay(server.URL, "scoped-token", &relaySlackClient{}).WithDeliveryOutbox(outbox)
	lastID, err := relay.streamOnce(context.Background(), RelayAssignment{SessionID: "session-1", BotID: "bot-1", Channel: "C1", ThreadTS: "1.2", WorkspaceID: "T1", MemberID: "U1"}, "xoxb-token", "41")
	require.Error(t, err)
	require.Equal(t, "41", lastID)
}

func TestRelayAgentTextRejectsNonAgentFrames(t *testing.T) {
	require.Empty(t, relayAgentText(`{"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"secret"}}}}`))
	require.Empty(t, relayAgentText(`{"method":"other"}`))
}

func TestWorkerRelayKeepsInitialReplayCursorUntilReplyIsEnqueued(t *testing.T) {
	headers := make(chan string, 3)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Get("Last-Event-ID")
		switch attempts.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "id: 0\ndata: {\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"first reply\"}}}}\n\n")
		default:
			<-r.Context().Done()
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	outbox := &relayOutbox{}
	relay := NewWorkerRelay(server.URL, "token", &relaySlackClient{}).WithDeliveryOutbox(outbox)
	assignment := RelayAssignment{SessionID: "s", BotID: "b", Channel: "C", ThreadTS: "1", WorkspaceID: "T", MemberID: "U"}
	relay.Ensure(ctx, assignment, "xoxb", "-1")
	for _, want := range []string{"-1", "-1", "0"} {
		select {
		case cursor := <-headers:
			require.Equal(t, want, cursor)
		case <-ctx.Done():
			t.Fatal("timed out waiting for relay request")
		}
	}
	outbox.mu.Lock()
	defer outbox.mu.Unlock()
	require.Equal(t, []string{"first reply"}, outbox.messages)
}
