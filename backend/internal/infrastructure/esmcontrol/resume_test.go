package esmcontrol

import (
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSessionResumeReference(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	store := NewRedisStore(client)
	ctx := t.Context()
	clear, err := NewTunnel(store).StageResume(ctx, "session", "ref", "runtime", []byte("fixture-value"))
	require.NoError(t, err)
	raw, err := server.Get(commandKey("session") + ":resume:ref")
	require.NoError(t, err)
	require.NotContains(t, raw, "fixture-value")
	_, err = store.ReadResume(ctx, "session", "ref", "stale")
	require.Error(t, err)
	data, err := store.ReadResume(ctx, "session", "ref", "runtime")
	require.NoError(t, err)
	require.Equal(t, []byte("fixture-value"), data)
	clear()
	_, err = store.ReadResume(ctx, "session", "ref", "runtime")
	require.Error(t, err)
}
