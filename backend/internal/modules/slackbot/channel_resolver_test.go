package slackbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSlackChannelResolver_GetBotToken(t *testing.T) {
	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns")
	ctx := context.Background()

	// Create a Secret with a bot token
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-bot-secret",
			Namespace: "test-ns",
		},
		Data: map[string][]byte{
			"bot-token": []byte("xoxb-test-token"),
		},
	}
	if _, err := client.CoreV1().Secrets("test-ns").Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	t.Run("get token with default key", func(t *testing.T) {
		token, err := resolver.GetBotToken(ctx, "my-bot-secret", "bot-token")
		if err != nil {
			t.Fatalf("GetBotToken() error = %v", err)
		}
		if token != "xoxb-test-token" {
			t.Errorf("GetBotToken() = %q, want %q", token, "xoxb-test-token")
		}
	})

	t.Run("secret not found", func(t *testing.T) {
		_, err := resolver.GetBotToken(ctx, "nonexistent-secret", "bot-token")
		if err == nil {
			t.Error("GetBotToken() expected error for nonexistent secret, got nil")
		}
	})

	t.Run("empty secret name", func(t *testing.T) {
		_, err := resolver.GetBotToken(ctx, "", "bot-token")
		if err == nil {
			t.Error("GetBotToken() expected error for empty secret name, got nil")
		}
	})

	t.Run("key not found in secret", func(t *testing.T) {
		_, err := resolver.GetBotToken(ctx, "my-bot-secret", "nonexistent-key")
		if err == nil {
			t.Error("GetBotToken() expected error for nonexistent key, got nil")
		}
	})
}

func TestSlackChannelResolverPostEphemeralTargetsMemberAndThread(t *testing.T) {
	var received postEphemeralRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat.postEphemeral" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer xoxb-test" {
			t.Fatalf("authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(postMessageResponse{OK: true})
	}))
	defer server.Close()

	resolver := NewSlackChannelResolver(fake.NewSimpleClientset(), "test-ns").WithSlackAPIBase(server.URL)
	if err := resolver.PostEphemeral(context.Background(), "C1", "U1", "123.4", "help", "xoxb-test"); err != nil {
		t.Fatalf("PostEphemeral: %v", err)
	}
	if received.Channel != "C1" || received.User != "U1" || received.ThreadTS != "123.4" || received.Text != "help" {
		t.Fatalf("unexpected request: %+v", received)
	}
}

func TestSlackChannelResolverPostMessageBlocksIncludesFallbackAndActions(t *testing.T) {
	var received postMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(postMessageResponse{OK: true})
	}))
	defer server.Close()

	resolver := NewSlackChannelResolver(fake.NewSimpleClientset(), "test-ns").WithSlackAPIBase(server.URL)
	blocks := []SlackMessageBlock{{Type: "section", Text: &SlackBlockText{Type: "mrkdwn", Text: "session"}, Accessory: &SlackBlockAccessory{
		Type: "button", Text: &SlackBlockText{Type: "plain_text", Text: "この会話に接続"}, ActionID: slackAttachActionID, Value: "session-1", Style: "primary",
	}}}
	require.NoError(t, resolver.PostMessageBlocks(context.Background(), "D1", "123.4", "fallback", blocks, "xoxb-test"))
	require.Equal(t, "fallback", received.Text)
	require.Equal(t, "D1", received.Channel)
	require.Equal(t, "123.4", received.ThreadTS)
	require.Equal(t, blocks, received.Blocks)
}

func TestSlackChannelResolverPostRootMessageReturnsTimestamp(t *testing.T) {
	var received postMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&received))
		require.NoError(t, json.NewEncoder(w).Encode(postMessageResponse{OK: true, TS: "1710000000.123456"}))
	}))
	defer server.Close()

	resolver := NewSlackChannelResolver(fake.NewSimpleClientset(), "test-ns").WithSlackAPIBase(server.URL)
	ts, err := resolver.PostRootMessage(context.Background(), "D1", "session title", "xoxb-test")
	require.NoError(t, err)
	require.Equal(t, "1710000000.123456", ts)
	require.Equal(t, "D1", received.Channel)
	require.Empty(t, received.ThreadTS)
	require.Equal(t, "session title", received.Text)
}

func TestSlackChannelResolverPostRootMessageRequiresTimestamp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		require.NoError(t, json.NewEncoder(w).Encode(postMessageResponse{OK: true}))
	}))
	defer server.Close()

	resolver := NewSlackChannelResolver(fake.NewSimpleClientset(), "test-ns").WithSlackAPIBase(server.URL)
	_, err := resolver.PostRootMessage(context.Background(), "D1", "session title", "xoxb-test")
	require.ErrorContains(t, err, "did not include")
}

func TestSlackChannelResolver_GetBotTokenUsesSeparateSecretClient(t *testing.T) {
	cacheClient := fake.NewSimpleClientset()
	secretClient := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "external-token", Namespace: "test-ns"},
		Data:       map[string][]byte{"bot-token": []byte("xoxb-external")},
	})
	resolver := NewSlackChannelResolver(cacheClient, "test-ns").WithSecretClient(secretClient)

	token, err := resolver.GetBotToken(context.Background(), "external-token", "bot-token")
	if err != nil {
		t.Fatal(err)
	}
	if token != "xoxb-external" {
		t.Fatalf("GetBotToken() = %q, want xoxb-external", token)
	}
}

func TestSlackChannelResolver_ResolveChannelName_InMemoryCache(t *testing.T) {
	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns")
	ctx := context.Background()

	ctx = channelFixture(t, ctx, "T1", "C123456", "xoxb-token")
	g, ok := channelPermit[channelRead](ctx, resolver, "C123456", "xoxb-token")
	require.True(t, ok)
	resolver.cache.Store(g.key, "dev-alerts")

	name, err := resolver.ResolveChannelName(ctx, "C123456", "xoxb-token")
	if err != nil {
		t.Fatalf("ResolveChannelName() error = %v", err)
	}
	if name != "dev-alerts" {
		t.Errorf("ResolveChannelName() = %q, want %q", name, "dev-alerts")
	}
}

func TestSlackChannelResolver_ResolveChannelName_ConfigMapCache(t *testing.T) {
	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns")
	ctx := context.Background()

	ctx = channelFixture(t, ctx, "T1", "C789012", "xoxb-token")
	g, allowed := channelPermit[channelRead](ctx, resolver, "C789012", "xoxb-token")
	require.True(t, allowed)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      slackChannelCacheConfigMapName,
			Labels:    map[string]string{slackChannelCacheLabel: slackChannelCacheLabelValue},
			Namespace: "test-ns",
		},
		Data: map[string]string{
			g.key: "backend-team",
		},
	}
	if _, err := client.CoreV1().ConfigMaps("test-ns").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatalf("Failed to create ConfigMap: %v", err)
	}

	name, err := resolver.ResolveChannelName(ctx, "C789012", "xoxb-token")
	if err != nil {
		t.Fatalf("ResolveChannelName() error = %v", err)
	}
	if name != "backend-team" {
		t.Errorf("ResolveChannelName() = %q, want %q", name, "backend-team")
	}

	// Verify it was also stored in in-memory cache
	v, ok := resolver.cache.Load(g.key)
	if !ok {
		t.Error("Expected in-memory cache to be populated after ConfigMap hit")
	}
	if v.(string) != "backend-team" {
		t.Errorf("In-memory cache = %q, want %q", v.(string), "backend-team")
	}
}

func TestSlackChannelResolver_ResolveChannelName_SlackAPI(t *testing.T) {
	// Mock Slack API server
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		channelID := r.URL.Query().Get("channel")
		if channelID != "C999888" {
			http.Error(w, "unexpected channel", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer xoxb-real-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		resp := slackConversationsInfoResponse{}
		resp.OK = true
		resp.Channel.ID = "C999888"
		resp.Channel.Name = "prod-deploys"
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			http.Error(w, "failed to encode response", http.StatusInternalServerError)
			return
		}
	}))
	defer mockServer.Close()

	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns")
	resolver.WithSlackAPIBase(mockServer.URL)
	ctx := channelFixture(t, t.Context(), "T1", "C999888", "xoxb-real-token")
	name, err := resolver.ResolveChannelName(ctx, "C999888", "xoxb-real-token")
	if err != nil {
		t.Fatalf("ResolveChannelName() error = %v", err)
	}
	if name != "prod-deploys" {
		t.Errorf("ResolveChannelName() = %q, want %q", name, "prod-deploys")
	}
}

func TestSlackChannelResolver_ResolveChannelName_DirectMessageFallsBackToID(t *testing.T) {
	const channelID = "D08T033L1AN"
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, channelID, r.URL.Query().Get("channel"))
		require.Equal(t, "Bearer xoxb-real-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"channel": map[string]any{
				"id":    channelID,
				"is_im": true,
				"user":  "U08TEST",
			},
		}))
	}))
	defer mockServer.Close()

	resolver := NewSlackChannelResolver(fake.NewSimpleClientset(), "test-ns").WithSlackAPIBase(mockServer.URL)
	name, err := resolver.ResolveChannelName(channelFixture(t, t.Context(), "T1", channelID, "xoxb-real-token"), channelID, "xoxb-real-token")
	require.NoError(t, err)
	require.Equal(t, channelID, name)
}

func TestSlackChannelResolver_UpsertConfigMap_Create(t *testing.T) {
	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns")
	ctx := context.Background()

	// ConfigMap does not exist yet
	ctx = channelFixture(t, ctx, "T1", "C111", "fixture")
	g, ok := channelPermit[channelWrite](ctx, resolver, "C111", "fixture")
	require.True(t, ok)
	err := resolver.upsertConfigMap(ctx, g, "general")
	if err != nil {
		t.Fatalf("upsertConfigMap() error = %v", err)
	}

	// Verify ConfigMap was created
	cm, err := client.CoreV1().ConfigMaps("test-ns").Get(ctx, slackChannelCacheConfigMapName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("ConfigMap not found after upsert: %v", err)
	}
	if cm.Data[g.key] != "general" {
		t.Errorf("ConfigMap data[C111] = %q, want %q", cm.Data[g.key], "general")
	}
}

func TestSlackChannelResolver_FetchThreadReplies_Success(t *testing.T) {
	threadTS := "1700000000.000001"
	expectedMessages := []SlackMessage{
		{User: "U111", Text: "root message", Ts: "1700000000.000001"},
		{User: "U222", Text: "reply one", Ts: "1700000001.000001"},
		{User: "U111", Text: "reply two", Ts: "1700000002.000001"},
	}

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/conversations.replies" {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("channel") != "C-test" {
			http.Error(w, "unexpected channel", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("ts") != threadTS {
			http.Error(w, "unexpected ts", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer xoxb-test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		resp := slackConversationsRepliesResponse{
			OK:       true,
			Messages: expectedMessages,
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			http.Error(w, "encode error", http.StatusInternalServerError)
		}
	}))
	defer mockServer.Close()

	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns").WithSlackAPIBase(mockServer.URL)

	messages, err := resolver.FetchThreadReplies(context.Background(), "C-test", threadTS, "xoxb-test-token")
	if err != nil {
		t.Fatalf("FetchThreadReplies() error = %v", err)
	}
	if len(messages) != len(expectedMessages) {
		t.Fatalf("FetchThreadReplies() returned %d messages, want %d", len(messages), len(expectedMessages))
	}
	for i, msg := range messages {
		if msg.User != expectedMessages[i].User || msg.Text != expectedMessages[i].Text || msg.Ts != expectedMessages[i].Ts {
			t.Errorf("messages[%d] = %+v, want %+v", i, msg, expectedMessages[i])
		}
	}
}

func TestSlackChannelResolver_FetchThreadReplies_EmptyToken(t *testing.T) {
	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns")

	_, err := resolver.FetchThreadReplies(context.Background(), "C-test", "111.000", "")
	if err == nil {
		t.Fatal("FetchThreadReplies() expected error for empty bot token, got nil")
	}
}

func TestSlackChannelResolver_FetchThreadReplies_APIError(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := slackConversationsRepliesResponse{
			OK:    false,
			Error: "channel_not_found",
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			http.Error(w, "encode error", http.StatusInternalServerError)
		}
	}))
	defer mockServer.Close()

	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns").WithSlackAPIBase(mockServer.URL)

	_, err := resolver.FetchThreadReplies(context.Background(), "C-test", "111.000", "xoxb-token")
	if err == nil {
		t.Fatal("FetchThreadReplies() expected error for Slack API error, got nil")
	}
}

func TestSlackChannelResolver_UpsertConfigMap_Update(t *testing.T) {
	client := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(client, "test-ns")
	ctx := context.Background()

	// Create existing ConfigMap
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      slackChannelCacheConfigMapName,
			Labels:    map[string]string{slackChannelCacheLabel: slackChannelCacheLabelValue},
			Namespace: "test-ns",
		},
		Data: map[string]string{
			"C111": "general",
		},
	}
	if _, err := client.CoreV1().ConfigMaps("test-ns").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatalf("Failed to create ConfigMap: %v", err)
	}

	// Add another channel
	ctx = channelFixture(t, ctx, "T1", "C222", "fixture")
	g, ok := channelPermit[channelWrite](ctx, resolver, "C222", "fixture")
	require.True(t, ok)
	err := resolver.upsertConfigMap(ctx, g, "random")
	if err != nil {
		t.Fatalf("upsertConfigMap() error = %v", err)
	}

	// Verify both entries exist
	updated, err := client.CoreV1().ConfigMaps("test-ns").Get(ctx, slackChannelCacheConfigMapName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("ConfigMap not found after upsert: %v", err)
	}
	if updated.Data["C111"] != "general" {
		t.Errorf("ConfigMap data[C111] = %q, want %q", updated.Data["C111"], "general")
	}
	if updated.Data[g.key] != "random" {
		t.Errorf("ConfigMap data[C222] = %q, want %q", updated.Data[g.key], "random")
	}
}

func channelFixture(t *testing.T, ctx context.Context, team, channel, token string) context.Context {
	t.Helper()
	ctx, ok := socketEventContext(socketContext(ctx, team, "default", "UBOT", token), "default", team, channel)
	require.True(t, ok)
	return ctx
}

func TestManagedSlackChannelScope(t *testing.T) {
	r := NewSlackChannelResolver(fake.NewSimpleClientset(), "ns")
	first := channelFixture(t, t.Context(), "T1", "C1", "token-a")
	second := channelFixture(t, t.Context(), "T2", "C1", "token-b")
	grant, ok := channelPermit[channelWrite](first, r, "C1", "token-a")
	require.True(t, ok)
	require.ErrorIs(t, r.upsertConfigMap(second, grant, "wrong"), errChannelScope)
	require.NoError(t, r.upsertConfigMap(first, grant, "first"))
	other, ok := channelPermit[channelRead](second, r, "C1", "token-b")
	require.True(t, ok)
	_, hit, err := r.loadFromConfigMap(second, other)
	require.NoError(t, err)
	require.False(t, hit)
	_, err = r.ResolveChannelName(first, "C2", "token-a")
	require.ErrorIs(t, err, errChannelScope)
	_, err = r.ResolveChannelName(first, "C1", "token-b")
	require.ErrorIs(t, err, errChannelScope)
	_, err = r.ResolveChannelName(t.Context(), "C1", "token-a")
	require.ErrorIs(t, err, errChannelScope)
	_, ok = socketEventContext(first, "default", "T2", "C1")
	require.False(t, ok)
	_, ok = socketEventContext(first, "other", "T1", "C1")
	require.False(t, ok)
}
func TestManagedSlackRevokedDuringFetch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"C1","name":"private"}}`))
	}))
	defer server.Close()
	client := fake.NewSimpleClientset()
	r := NewSlackChannelResolver(client, "ns").WithSlackAPIBase(server.URL)
	bound := channelFixture(t, ctx, "T1", "C1", "fixture")
	g, ok := channelPermit[channelRead](bound, r, "C1", "fixture")
	require.True(t, ok)
	_, err := r.ResolveChannelName(bound, "C1", "fixture")
	require.Error(t, err)
	_, hit := r.cache.Load(g.key)
	require.False(t, hit)
	require.Len(t, client.Actions(), 1)
}
