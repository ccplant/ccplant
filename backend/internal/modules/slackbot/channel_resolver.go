package slackbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// slackChannelCacheConfigMapName is the ConfigMap name for persisting channel ID→name mappings
	slackChannelCacheConfigMapName = "agentapi-slack-channel-cache"
	// slackChannelCacheLabel is the label applied to the cache ConfigMap
	slackChannelCacheLabel = "agentapi.proxy/type"
	// slackChannelCacheLabelValue is the label value for the cache ConfigMap
	slackChannelCacheLabelValue = "slack-channel-cache"
	// slackDefaultAPIBase is the default Slack API base URL
	slackDefaultAPIBase = "https://slack.com/api"
)

// SlackChannelResolver resolves Slack channel IDs to names using the Slack API,
// with a two-level cache: in-memory (sync.Map) and a Kubernetes ConfigMap for persistence.
type SlackChannelResolver struct {
	cacheClient  kubernetes.Interface
	secretClient kubernetes.Interface
	namespace    string
	slackAPIBase string // base URL for the Slack API, e.g. "https://slack.com/api"
	// Keys are scoped to the verified socket credential, workspace and channel.
	cache        sync.Map
	settingsRepo repositories.SettingsRepository
}

// WithSettingsRepository enables token lookup from the Settings Secrets API.
func (r *SlackChannelResolver) WithSettingsRepository(repo repositories.SettingsRepository) *SlackChannelResolver {
	r.settingsRepo = repo
	return r
}

// GetSettingsSecretValue returns one value without exposing it through an HTTP response.
func (r *SlackChannelResolver) GetSettingsSecretValue(ctx context.Context, settingsName, secretID, key string) (string, error) {
	if r.settingsRepo == nil {
		return "", fmt.Errorf("settings repository is not configured")
	}
	settings, err := r.settingsRepo.FindByName(settingsaccess.Slack(ctx, settingsName), settingsName)
	if err != nil {
		return "", fmt.Errorf("failed to load settings secret: %w", err)
	}
	if settings == nil || settings.Name() != settingsName || secretID == "" || key == "" {
		return "", fmt.Errorf("invalid Slack credential target")
	}
	for _, secret := range settings.SecretSettings() {
		if secret.ID == secretID {
			for _, projection := range secret.Projections {
				if projection.Key == key {
					return "", fmt.Errorf("projected Slack credential denied")
				}
			}
			value, ok := secret.Values[key]
			if !ok || value == "" {
				return "", fmt.Errorf("key %q not found in settings secret", key)
			}
			return value, nil
		}
	}
	return "", fmt.Errorf("settings secret %q not found", secretID)
}

// NewSlackChannelResolver creates a new SlackChannelResolver
func NewSlackChannelResolver(kubeClient kubernetes.Interface, namespace string) *SlackChannelResolver {
	return &SlackChannelResolver{
		cacheClient:  kubeClient,
		secretClient: kubeClient,
		namespace:    namespace,
		slackAPIBase: slackDefaultAPIBase,
	}
}

// WithoutPersistentCache keeps channel names only in process memory.
func (r *SlackChannelResolver) WithoutPersistentCache() *SlackChannelResolver {
	r.cacheClient = nil
	return r
}

// WithSecretClient uses a separate raw Kubernetes client for externally
// managed token Secrets while retaining the persistence client for the channel
// cache. This keeps operational Secrets outside the application KV backend.
func (r *SlackChannelResolver) WithSecretClient(client kubernetes.Interface) *SlackChannelResolver {
	r.secretClient = client
	return r
}

// WithSlackAPIBase overrides the Slack API base URL. Intended for testing only;
// production callers should use the default (https://slack.com/api).
func (r *SlackChannelResolver) WithSlackAPIBase(base string) *SlackChannelResolver {
	r.slackAPIBase = base
	return r
}

// ResolveChannelName resolves a Slack channel ID to its name.
// Resolution order:
//  1. In-memory cache
//  2. Kubernetes ConfigMap (persistent)
//  3. Slack API conversations.info (requires bot token with channels:read / groups:read scope)
func (r *SlackChannelResolver) ResolveChannelName(ctx context.Context, channelID, botToken string) (string, error) {
	read, ok := channelPermit[channelRead](ctx, r, channelID, botToken)
	if !ok {
		return "", errChannelScope
	}
	if v, found := r.cache.Load(read.key); found && read.matches(ctx, r) {
		return v.(string), nil
	}
	if r.cacheClient != nil {
		name, found, err := r.loadFromConfigMap(ctx, read)
		if err != nil {
			return "", err
		}
		if found && read.matches(ctx, r) {
			r.cache.Store(read.key, name)
			return name, nil
		}
	}
	if !read.matches(ctx, r) {
		return "", errChannelScope
	}
	name, err := r.fetchFromSlack(ctx, channelID, botToken)
	if err != nil {
		return "", err
	}
	write, ok := channelPermit[channelWrite](ctx, r, channelID, botToken)
	if !ok {
		return "", errChannelScope
	}
	if r.cacheClient != nil {
		if err := r.upsertConfigMap(ctx, write, name); err != nil {
			return "", err
		}
	}
	if !write.matches(ctx, r) {
		return "", errChannelScope
	}
	r.cache.Store(write.key, name)
	return name, nil
}

var errChannelScope = fmt.Errorf("slack channel authorization unavailable")

func (r *SlackChannelResolver) ownsCache(cm *corev1.ConfigMap) bool {
	return cm != nil && cm.Namespace == r.namespace && cm.Name == slackChannelCacheConfigMapName && cm.Labels[slackChannelCacheLabel] == slackChannelCacheLabelValue
}

// IsWorkerSecret identifies the reserved System namespace, including control
// credentials. A SlackBot registration cannot select these by name.
func IsWorkerSecret(name string) bool { return strings.HasPrefix(name, "agentapi-worker-") }

// GetBotToken retrieves the Slack bot token from a Kubernetes Secret.
func (r *SlackChannelResolver) GetBotToken(ctx context.Context, secretName, secretKey string) (string, error) {
	if IsWorkerSecret(secretName) {
		return "", fmt.Errorf("reserved worker credential")
	}
	if secretName == "" {
		return "", fmt.Errorf("bot token secret name is empty")
	}
	if secretKey == "" {
		secretKey = "bot-token"
	}

	secret, err := r.secretClient.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("failed to get secret %s: %w", secretName, err)
	}

	token, ok := secret.Data[secretKey]
	if !ok {
		return "", fmt.Errorf("key %q not found in secret %s", secretKey, secretName)
	}

	return string(token), nil
}

// loadFromConfigMap looks up a channel ID in the persistent ConfigMap cache.
// Returns (name, true, nil) on hit, ("", false, nil) on miss, ("", false, err) on error.
func (r *SlackChannelResolver) loadFromConfigMap(ctx context.Context, g channelGrant[channelRead]) (string, bool, error) {
	if !g.matches(ctx, r) {
		return "", false, errChannelScope
	}
	cm, err := r.cacheClient.CoreV1().ConfigMaps(r.namespace).Get(ctx, slackChannelCacheConfigMapName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return "", false, nil
		}
		return "", false, err
	}

	if !r.ownsCache(cm) || !g.matches(ctx, r) {
		return "", false, errChannelScope
	}
	if cm.Data == nil {
		return "", false, nil
	}
	name, ok := cm.Data[g.key]
	return name, ok, nil
}

// upsertConfigMap creates or updates the cache ConfigMap with the given channel ID→name mapping.
func (r *SlackChannelResolver) upsertConfigMap(ctx context.Context, g channelGrant[channelWrite], channelName string) error {
	if !g.matches(ctx, r) {
		return errChannelScope
	}
	cm, err := r.cacheClient.CoreV1().ConfigMaps(r.namespace).Get(ctx, slackChannelCacheConfigMapName, metav1.GetOptions{})
	if err != nil {
		if !k8serrors.IsNotFound(err) {
			return fmt.Errorf("failed to get ConfigMap: %w", err)
		}
		// Create new ConfigMap
		newCM := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      slackChannelCacheConfigMapName,
				Namespace: r.namespace,
				Labels: map[string]string{
					slackChannelCacheLabel: slackChannelCacheLabelValue,
				},
			},
			Data: map[string]string{
				g.key: channelName,
			},
		}
		if !g.matches(ctx, r) {
			return errChannelScope
		}
		_, err = r.cacheClient.CoreV1().ConfigMaps(r.namespace).Create(ctx, newCM, metav1.CreateOptions{})
		return err
	}

	if !r.ownsCache(cm) || !g.matches(ctx, r) {
		return errChannelScope
	}
	if cm.Data == nil {
		cm.Data = make(map[string]string)
	}
	cm.Data[g.key] = channelName
	_, err = r.cacheClient.CoreV1().ConfigMaps(r.namespace).Update(ctx, cm, metav1.UpdateOptions{})
	return err
}

// slackConversationsInfoResponse represents the Slack API response for conversations.info
type slackConversationsInfoResponse struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Channel struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"channel"`
}

// fetchFromSlack calls the Slack API to get a channel's name by its ID.
func (r *SlackChannelResolver) fetchFromSlack(ctx context.Context, channelID, botToken string) (string, error) {
	if botToken == "" {
		return "", fmt.Errorf("bot token is empty; cannot call Slack API")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.slackAPIBase+"/conversations.info", nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	q := req.URL.Query()
	q.Set("channel", channelID)
	req.URL.RawQuery = q.Encode()
	req.Header.Set("Authorization", "Bearer "+botToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("slack API request failed: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("[CHANNEL_RESOLVER] Failed to close response body: %v", closeErr)
		}
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read Slack API response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("slack API returned status %d: %s", resp.StatusCode, string(body))
	}

	var result slackConversationsInfoResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("failed to parse Slack API response: %w", err)
	}

	if !result.OK {
		return "", fmt.Errorf("slack API error: %s", result.Error)
	}

	if result.Channel.ID != channelID {
		return "", errChannelScope
	}
	// Direct-message conversations (D...) do not have a channel name. Treat the
	// stable conversation ID as their resolvable name so callers can use the
	// same channel filter path without turning a successful Slack response into
	// an error.
	if result.Channel.Name == "" {
		if result.Channel.ID != "" {
			return result.Channel.ID, nil
		}
		return "", fmt.Errorf("slack API returned channel without name or ID for %s", channelID)
	}

	log.Printf("[CHANNEL_RESOLVER] Resolved channel %s → %s", channelID, result.Channel.Name)
	return result.Channel.Name, nil
}

// SlackMessage represents a single Slack message returned by conversations.replies.
type SlackMessage struct {
	User    string `json:"user"`
	BotID   string `json:"bot_id,omitempty"`
	Text    string `json:"text"`
	Ts      string `json:"ts"`
	SubType string `json:"subtype,omitempty"`
}

// slackConversationsRepliesResponse represents the Slack API response for conversations.replies.
type slackConversationsRepliesResponse struct {
	OK       bool           `json:"ok"`
	Error    string         `json:"error,omitempty"`
	Messages []SlackMessage `json:"messages"`
}

// FetchThreadReplies fetches all messages in a Slack thread using the conversations.replies API.
// channel is the Slack channel ID and threadTS is the root message timestamp.
// Returns messages sorted by timestamp (oldest first), including the root message.
// Requires a bot token with channels:history or groups:history scope.
func (r *SlackChannelResolver) FetchThreadReplies(ctx context.Context, channel, threadTS, botToken string) ([]SlackMessage, error) {
	if botToken == "" {
		return nil, fmt.Errorf("bot token is empty; cannot call Slack API")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.slackAPIBase+"/conversations.replies", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := req.URL.Query()
	q.Set("channel", channel)
	q.Set("ts", threadTS)
	req.URL.RawQuery = q.Encode()
	req.Header.Set("Authorization", "Bearer "+botToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("slack API request failed: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("[CHANNEL_RESOLVER] Failed to close FetchThreadReplies response body: %v", closeErr)
		}
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read Slack API response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("slack API returned status %d: %s", resp.StatusCode, string(body))
	}

	var result slackConversationsRepliesResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse Slack API response: %w", err)
	}

	if !result.OK {
		return nil, fmt.Errorf("slack API error: %s", result.Error)
	}

	log.Printf("[CHANNEL_RESOLVER] Fetched %d messages from thread %s in channel %s", len(result.Messages), threadTS, channel)
	return result.Messages, nil
}

// postMessageRequest is the request body for chat.postMessage
type postMessageRequest struct {
	Channel  string              `json:"channel"`
	Text     string              `json:"text"`
	ThreadTS string              `json:"thread_ts,omitempty"`
	Blocks   []SlackMessageBlock `json:"blocks,omitempty"`
}

type postEphemeralRequest struct {
	Channel  string `json:"channel"`
	User     string `json:"user"`
	Text     string `json:"text"`
	ThreadTS string `json:"thread_ts,omitempty"`
}

// postMessageResponse is the response from chat.postMessage
type postMessageResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	TS    string `json:"ts,omitempty"`
}

// PostMessage posts a message to a Slack channel, optionally in a thread.
// If threadTS is non-empty, the message is posted as a thread reply.
// Requires a bot token with chat:write scope.
func (r *SlackChannelResolver) PostMessage(ctx context.Context, channel, threadTS, text, botToken string) error {
	_, err := r.postMessage(ctx, postMessageRequest{Channel: channel, Text: text, ThreadTS: threadTS}, botToken)
	return err
}

// PostMessageBlocks posts an accessible text fallback with an interactive Block Kit layout.
func (r *SlackChannelResolver) PostMessageBlocks(ctx context.Context, channel, threadTS, fallback string, blocks []SlackMessageBlock, botToken string) error {
	_, err := r.postMessage(ctx, postMessageRequest{Channel: channel, Text: fallback, ThreadTS: threadTS, Blocks: blocks}, botToken)
	return err
}

// PostRootMessage creates a new top-level Slack message and returns its timestamp.
// The timestamp is the durable thread key used when attaching an existing session.
func (r *SlackChannelResolver) PostRootMessage(ctx context.Context, channel, text, botToken string) (string, error) {
	result, err := r.postMessage(ctx, postMessageRequest{Channel: channel, Text: text}, botToken)
	if err != nil {
		return "", err
	}
	if result.TS == "" {
		return "", fmt.Errorf("slack API response did not include the new message timestamp")
	}
	return result.TS, nil
}

func (r *SlackChannelResolver) postMessage(ctx context.Context, payload postMessageRequest, botToken string) (postMessageResponse, error) {
	if botToken == "" {
		return postMessageResponse{}, fmt.Errorf("bot token is empty; cannot post message to Slack")
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return postMessageResponse{}, fmt.Errorf("failed to marshal message payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.slackAPIBase+"/chat.postMessage", bytes.NewReader(body))
	if err != nil {
		return postMessageResponse{}, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+botToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return postMessageResponse{}, fmt.Errorf("slack API request failed: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("[CHANNEL_RESOLVER] Failed to close PostMessage response body: %v", closeErr)
		}
	}()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return postMessageResponse{}, fmt.Errorf("failed to read Slack API response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return postMessageResponse{}, fmt.Errorf("slack API returned status %d: %s", resp.StatusCode, string(respBody))
	}

	var result postMessageResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return postMessageResponse{}, fmt.Errorf("failed to parse Slack API response: %w", err)
	}

	if !result.OK {
		return postMessageResponse{}, fmt.Errorf("slack API error: %s", result.Error)
	}

	log.Printf("[CHANNEL_RESOLVER] Posted message to channel=%s thread=%s", payload.Channel, payload.ThreadTS)
	return result, nil
}

// PostEphemeral posts a message visible only to one Slack member.
func (r *SlackChannelResolver) PostEphemeral(ctx context.Context, channel, memberID, threadTS, text, botToken string) error {
	if botToken == "" {
		return fmt.Errorf("bot token is empty; cannot post ephemeral message to Slack")
	}
	payload, err := json.Marshal(postEphemeralRequest{Channel: channel, User: memberID, Text: text, ThreadTS: threadTS})
	if err != nil {
		return fmt.Errorf("failed to marshal ephemeral message payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.slackAPIBase+"/chat.postEphemeral", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("failed to create ephemeral request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+botToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("slack ephemeral API request failed: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("[CHANNEL_RESOLVER] Failed to close PostEphemeral response body: %v", closeErr)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read Slack ephemeral API response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack API returned status %d: %s", resp.StatusCode, string(body))
	}
	var result postMessageResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("failed to parse Slack ephemeral API response: %w", err)
	}
	if !result.OK {
		return fmt.Errorf("slack API error: %s", result.Error)
	}
	log.Printf("[CHANNEL_RESOLVER] Posted ephemeral message to channel=%s thread=%s member=%s", channel, threadTS, memberID)
	return nil
}
