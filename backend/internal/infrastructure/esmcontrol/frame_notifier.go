package esmcontrol

import (
	"context"
	"log"
	"sync"

	"github.com/redis/go-redis/v9"
)

const (
	frameNotifyChannel   = "agentapi:esm:frames:notify"
	commandNotifyChannel = "agentapi:esm:commands:notify"
)

// frameNotifier multiplexes one Redis Pub/Sub subscription into per-request
// in-process wakeups. Stream entries remain the source of truth; notifications
// only avoid polling Redis while a response has no new frames.
type frameNotifier struct {
	client  *redis.Client
	channel string

	mu      sync.Mutex
	nextID  uint64
	waiters map[string]map[uint64]chan struct{}
	ready   chan struct{}
}

func newStreamNotifier(client *redis.Client, channel string) *frameNotifier {
	n := &frameNotifier{
		client:  client,
		channel: channel,
		waiters: make(map[string]map[uint64]chan struct{}),
		ready:   make(chan struct{}),
	}
	go n.run()
	return n
}

func (n *frameNotifier) run() {
	pubsub := n.client.Subscribe(context.Background(), n.channel)
	defer func() { _ = pubsub.Close() }()
	if _, err := pubsub.Receive(context.Background()); err != nil {
		close(n.ready)
		log.Printf("[ESM_CONTROL] Initial frame notification subscription failed; Redis client will retry: %v", err)
	} else {
		close(n.ready)
	}
	for message := range pubsub.Channel() {
		n.notifyLocal(message.Payload)
	}
}

func (n *frameNotifier) publish(ctx context.Context, requestID string) {
	// Wake same-process readers without waiting for the Redis round trip. The
	// Redis publication wakes readers attached to other API replicas.
	n.notifyLocal(requestID)
	if err := n.client.Publish(ctx, n.channel, requestID).Err(); err != nil {
		// The stream entry is durable, so a missed notification is recovered by
		// the bounded fallback read in ReadFrames.
		log.Printf("[ESM_CONTROL] Failed to publish frame notification request=%s: %v", requestID, err)
	}
}

func (n *frameNotifier) subscribe(requestID string) (<-chan struct{}, func()) {
	n.mu.Lock()
	id := n.nextID
	n.nextID++
	ch := make(chan struct{}, 1)
	if n.waiters[requestID] == nil {
		n.waiters[requestID] = make(map[uint64]chan struct{})
	}
	n.waiters[requestID][id] = ch
	n.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			n.mu.Lock()
			delete(n.waiters[requestID], id)
			if len(n.waiters[requestID]) == 0 {
				delete(n.waiters, requestID)
			}
			n.mu.Unlock()
		})
	}
}

func (n *frameNotifier) notifyLocal(requestID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, ch := range n.waiters[requestID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
