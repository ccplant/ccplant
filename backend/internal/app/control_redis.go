package app

import (
	"context"
	"errors"
	"log"
	"math/rand/v2"
	"net"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/takutakahashi/agentapi-proxy/pkg/metrics"
)

// Retry connection establishment only. Replaying a pipeline after losing its
// reply could append a command twice. Pub/Sub owns its own resubscriptions.
func newControlRedisClient(opts *redis.Options, path string) *redis.Client {
	opts.MaxRetries = -1
	opts.DialerRetries = 1
	opts.ContextTimeoutEnabled = true
	client := redis.NewClient(opts)
	client.AddHook(&controlRedisHealth{path: path})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// The hook reports probe failures. Keep the pool for subsequent requests.
	_ = client.Ping(ctx).Err()
	return client
}

type controlRedisHealth struct {
	path     string
	failures atomic.Uint32
	episode  metrics.Episode
}

// Both the ordinary pool and the dedicated Pub/Sub pool use this hook.
// Back off across reconnect attempts, even when different requests initiate them.
func (h *controlRedisHealth) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if failures := h.failures.Load(); failures > 0 {
			base := 25 * time.Millisecond << min(failures-1, 5)
			delay := base + rand.N(base)
			if deadline, ok := ctx.Deadline(); ok {
				delay = min(delay, time.Until(deadline)/2)
			}
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		conn, err := next(ctx, network, addr)
		if err == nil {
			h.failures.Store(0)
		} else if ctx.Err() == nil {
			h.failures.Add(1)
			h.observe(err)
		}
		return conn, err
	}
}

func (h *controlRedisHealth) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		h.observe(err)
		return err
	}
}

func (h *controlRedisHealth) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		err := next(ctx, cmds)
		h.observe(err)
		return err
	}
}

func (h *controlRedisHealth) observe(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if err == nil || errors.Is(err, redis.Nil) {
		if h.episode.Redis(true) {
			log.Printf("[%s] Redis recovered", h.path)
		}
		return
	}
	// Script cache misses are expected after a restart.
	if !redis.HasErrorPrefix(err, "NOSCRIPT") && h.episode.Redis(false) {
		log.Printf("[%s] Redis degraded: %v", h.path, err)
	}
}
