package esmcontrol

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

const (
	maxLen = int64(10000)
	// A direct-runtime request may legitimately run without producing frames
	// for longer than the manager heartbeat window. Keep its command, response,
	// and ownership records long enough to survive Cloud Run SSE reconnects and
	// long-running tools. The bounded streams and TTL still provide cleanup.
	streamTTL     = 24 * time.Hour
	connectionTTL = 75 * time.Second
	pollInterval  = 250 * time.Millisecond
)

type RedisStore struct {
	client          *redis.Client
	frameNotifier   *frameNotifier
	commandNotifier *frameNotifier
}

func NewRedisStore(client *redis.Client) *RedisStore {
	return &RedisStore{
		client:          client,
		frameNotifier:   newStreamNotifier(client, frameNotifyChannel),
		commandNotifier: newStreamNotifier(client, commandNotifyChannel),
	}
}

func (s *RedisStore) Close() error { return s.client.Close() }

func commandKey(managerID string) string {
	return "agentapi:esm:{" + managerID + "}:commands"
}
func connectionKey(managerID string) string {
	return "agentapi:esm:{" + managerID + "}:control-connection"
}
func commandAckKey(managerID string) string {
	return "agentapi:esm:{" + managerID + "}:command-ack"
}
func responseKey(requestID string) string {
	return "agentapi:esm-request:{" + requestID + "}:responses"
}
func requestOwnerKey(requestID string) string {
	return "agentapi:esm-request:{" + requestID + "}:manager"
}
func frameDedupKey(requestID, frameID string) string {
	return "agentapi:esm-request:{" + requestID + "}:frame:" + frameID
}

const appendFrameScriptSource = `
if redis.call('SET', KEYS[2], '1', 'NX', 'EX', ARGV[3]) then
  local id = redis.call('XADD', KEYS[1], 'MAXLEN', '~', ARGV[2], '*', 'frame', ARGV[1])
  redis.call('EXPIRE', KEYS[1], ARGV[3])
  return id
end
return ''
`

var refreshOwnerScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  redis.call('EXPIRE', KEYS[1], ARGV[2])
  return 1
end
return 0
`)

var ackCommandScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
local function before(left, right)
  local left_ms, left_seq = string.match(left, '^(%d+)%-(%d+)$')
  local right_ms, right_seq = string.match(right, '^(%d+)%-(%d+)$')
  if not left_ms or not right_ms then return left < right end
  left_ms, left_seq = tonumber(left_ms), tonumber(left_seq)
  right_ms, right_seq = tonumber(right_ms), tonumber(right_seq)
  return left_ms < right_ms or (left_ms == right_ms and left_seq < right_seq)
end
if not current or before(current, ARGV[1]) then
  redis.call('SET', KEYS[1], ARGV[1], 'EX', ARGV[2])
end
return 1
`)

func (s *RedisStore) TouchManager(ctx context.Context, managerID, instanceID string) error {
	if managerID == "" {
		return fmt.Errorf("manager id is required")
	}
	if err := s.client.Set(ctx, connectionKey(managerID), instanceID, connectionTTL).Err(); err != nil {
		return fmt.Errorf("touch ESM connection: %w", err)
	}
	return nil
}

// Read readiness and expiry atomically from the same lease.
func (s *RedisStore) IsManagerReady(ctx context.Context, id string) (bool, error) {
	value, err := s.client.Get(ctx, connectionKey(id)).Result()
	if err == redis.Nil {
		return false, nil
	}
	return err == nil && value != sessionrunner.UnreadyRunnerInstance, err
}

func (s *RedisStore) IsManagerConnected(ctx context.Context, managerID string) (bool, error) {
	n, err := s.client.Exists(ctx, connectionKey(managerID)).Result()
	if err != nil {
		return false, fmt.Errorf("check ESM connection: %w", err)
	}
	return n > 0, nil
}

func (s *RedisStore) EnqueueCommand(ctx context.Context, managerID string, command core.Command) (string, error) {
	payload, err := json.Marshal(command)
	if err != nil {
		return "", err
	}
	key := commandKey(managerID)
	pipe := s.client.Pipeline()
	idCommand := pipe.XAdd(ctx, &redis.XAddArgs{Stream: key, MaxLen: maxLen, Approx: true, Values: map[string]interface{}{"command": payload}})
	pipe.Expire(ctx, key, streamTTL)
	pipe.Set(ctx, requestOwnerKey(command.ID), managerID, streamTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return "", fmt.Errorf("append ESM command: %w", err)
	}
	s.commandNotifier.publish(ctx, managerID)
	return idCommand.Val(), nil
}

func (s *RedisStore) ReadCommands(ctx context.Context, managerID, after string, wait time.Duration, count int64) ([]core.Command, error) {
	ack, err := s.client.Get(ctx, commandAckKey(managerID)).Result()
	if err != nil && err != redis.Nil {
		return nil, fmt.Errorf("read ESM command ack: %w", err)
	}
	if streamIDLess(after, ack) {
		after = ack
	}
	msgs, err := s.readNotified(ctx, commandKey(managerID), managerID, after, wait, count, s.commandNotifier)
	if err != nil {
		return nil, err
	}
	result := make([]core.Command, 0, len(msgs))
	for _, msg := range msgs {
		var command core.Command
		if err := decode(msg, "command", &command); err != nil {
			return nil, err
		}
		command.StreamID = msg.ID
		result = append(result, command)
	}
	return result, nil
}

func (s *RedisStore) readNotified(ctx context.Context, key, notifyKey, after string, wait time.Duration, count int64, notifier *frameNotifier) ([]redis.XMessage, error) {
	msgs, err := s.read(ctx, key, after, 0, count)
	if err != nil || len(msgs) > 0 || wait <= 0 {
		return msgs, err
	}
	notified, unsubscribe := notifier.subscribe(notifyKey)
	defer unsubscribe()
	msgs, err = s.read(ctx, key, after, 0, count)
	if err != nil || len(msgs) > 0 {
		return msgs, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-notified:
		return s.read(ctx, key, after, 0, count)
	case <-timer.C:
		return s.read(ctx, key, after, 0, count)
	}
}

func (s *RedisStore) AckCommand(ctx context.Context, managerID, streamID string) error {
	if streamID == "" {
		return nil
	}
	key := commandAckKey(managerID)
	return ackCommandScript.Run(ctx, s.client, []string{key}, streamID, int64(streamTTL/time.Second)).Err()
}

func (s *RedisStore) AppendFrames(ctx context.Context, requestID string, frames []core.ResponseFrame) (string, error) {
	key := responseKey(requestID)
	commands := make([]*redis.Cmd, 0, len(frames))
	pipe := s.client.Pipeline()
	for _, frame := range frames {
		payload, err := json.Marshal(frame)
		if err != nil {
			return "", err
		}
		commands = append(commands, pipe.Eval(ctx, appendFrameScriptSource, []string{key, frameDedupKey(requestID, frame.ID)}, payload, maxLen, int64(streamTTL/time.Second)))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return "", fmt.Errorf("append ESM response frames: %w", err)
	}
	last := ""
	for _, command := range commands {
		if value, err := command.Text(); err != nil && err != redis.Nil {
			return "", fmt.Errorf("read appended ESM response frame: %w", err)
		} else if value != "" {
			last = value
		}
	}
	if last != "" {
		s.frameNotifier.publish(ctx, requestID)
	}
	return last, nil
}

func (s *RedisStore) ReadFrames(ctx context.Context, requestID, after string, wait time.Duration, count int64) ([]core.ResponseFrame, error) {
	msgs, err := s.readFrames(ctx, requestID, after, wait, count)
	if err != nil {
		return nil, err
	}
	result := make([]core.ResponseFrame, 0, len(msgs))
	for _, msg := range msgs {
		var frame core.ResponseFrame
		if err := decode(msg, "frame", &frame); err != nil {
			return nil, err
		}
		frame.StreamID = msg.ID
		result = append(result, frame)
	}
	return result, nil
}

func (s *RedisStore) readFrames(ctx context.Context, requestID, after string, wait time.Duration, count int64) ([]redis.XMessage, error) {
	key := responseKey(requestID)
	msgs, err := s.read(ctx, key, after, 0, count)
	if err != nil || len(msgs) > 0 || wait <= 0 {
		return msgs, err
	}

	notified, unsubscribe := s.frameNotifier.subscribe(requestID)
	defer unsubscribe()

	// Close the race between the first read and waiter registration.
	msgs, err = s.read(ctx, key, after, 0, count)
	if err != nil || len(msgs) > 0 {
		return msgs, err
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-notified:
		return s.read(ctx, key, after, 0, count)
	case <-timer.C:
		// Pub/Sub is deliberately only a wakeup hint. A final read recovers an
		// XADD whose notification was lost during disconnect or failover.
		return s.read(ctx, key, after, 0, count)
	}
}

func (s *RedisStore) RequestBelongsToManager(ctx context.Context, requestID, managerID string) (bool, error) {
	key := requestOwnerKey(requestID)
	// A successful upload proves that the request is still active. Refresh its
	// lease so a long-running request cannot start returning 403 midway through
	// execution.
	owned, err := refreshOwnerScript.Run(ctx, s.client, []string{key}, managerID, int64(streamTTL/time.Second)).Bool()
	if err != nil {
		return false, fmt.Errorf("refresh ESM request owner: %w", err)
	}
	return owned, nil
}

func (s *RedisStore) read(ctx context.Context, key, after string, wait time.Duration, count int64) ([]redis.XMessage, error) {
	if after == "" {
		after = "0-0"
	}
	if count <= 0 || count > 100 {
		count = 100
	}
	deadline := time.Now().Add(wait)
	for {
		// Keep command reads non-blocking. A blocking XREAD per direct runtime
		// consumes enough Redis connections to degrade enqueue and writes globally.
		streams, err := s.client.XRead(ctx, &redis.XReadArgs{
			Streams: []string{key, after}, Count: count, Block: -1,
		}).Result()
		if err != nil && err != redis.Nil {
			return nil, fmt.Errorf("read ESM control stream: %w", err)
		}
		if len(streams) > 0 {
			return streams[0].Messages, nil
		}
		if wait <= 0 || !time.Now().Before(deadline) {
			return nil, nil
		}
		delay := pollInterval
		if remaining := time.Until(deadline); remaining < delay {
			delay = remaining
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func decode(msg redis.XMessage, field string, target interface{}) error {
	raw, ok := msg.Values[field]
	if !ok {
		return fmt.Errorf("ESM stream entry %s has no %s", msg.ID, field)
	}
	var data []byte
	switch value := raw.(type) {
	case string:
		data = []byte(value)
	case []byte:
		data = value
	default:
		return fmt.Errorf("ESM stream entry %s has invalid %s", msg.ID, field)
	}
	return json.Unmarshal(data, target)
}

func streamIDLess(left, right string) bool {
	if right == "" {
		return false
	}
	if left == "" || left == "0-0" {
		return true
	}
	var leftMS, leftSeq, rightMS, rightSeq int64
	if _, err := fmt.Sscanf(left, "%d-%d", &leftMS, &leftSeq); err != nil {
		return true
	}
	if _, err := fmt.Sscanf(right, "%d-%d", &rightMS, &rightSeq); err != nil {
		return false
	}
	return leftMS < rightMS || (leftMS == rightMS && leftSeq < rightSeq)
}

// CommandAt binds an acknowledgement to the original request, not just a
// caller-supplied stream cursor.
func (s *RedisStore) CommandAt(ctx context.Context, managerID, streamID string) (core.Command, error) {
	var cmd core.Command
	msgs, err := s.client.XRangeN(ctx, commandKey(managerID), streamID, streamID, 1).Result()
	if err != nil || len(msgs) != 1 || msgs[0].ID != streamID {
		return cmd, fmt.Errorf("unknown command stream ID")
	}
	if err = decode(msgs[0], "command", &cmd); err != nil {
		return cmd, err
	}
	cmd.StreamID = streamID
	return cmd, nil
}
