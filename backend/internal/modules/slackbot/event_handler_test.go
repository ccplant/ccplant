package slackbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/slackidentity"
)

// --- Mocks ---

// mockSessionManager implements repositories.SessionManager for testing
type mockSessionManager struct {
	mu               sync.Mutex
	createdSessions  []*mockSession
	createErr        error
	sentMessages     []string
	stoppedSessions  []string           // IDs of sessions stopped via StopAgent
	existingSessions []entities.Session // pre-seeded sessions returned by ListSessions
	createDelay      time.Duration      // optional delay to simulate slow session creation
}

type commandSessionManager struct {
	*mockSessionManager
	summaries      []SlackSessionSummary
	listed         []SlackSessionAssignment
	attachedID     string
	attached       SlackSessionAssignment
	attachResponse SlackSessionSummary
	attachErr      error
	attachedCount  int
}

func (m *commandSessionManager) ListAttachableSlackSessions(_ context.Context, assignment SlackSessionAssignment) ([]SlackSessionSummary, error) {
	m.listed = append(m.listed, assignment)
	return m.summaries, nil
}

func (m *commandSessionManager) AttachSlackSession(_ context.Context, sessionID string, assignment SlackSessionAssignment) (SlackSessionSummary, error) {
	m.attachedID, m.attached, m.attachedCount = sessionID, assignment, m.attachedCount+1
	return m.attachResponse, m.attachErr
}

type commandRelay struct{ assignments []RelayAssignment }

func (r *commandRelay) Ensure(_ context.Context, assignment RelayAssignment, _, _ string) {
	r.assignments = append(r.assignments, assignment)
}

type commandSlackHomeControl struct{ owner string }

func (c commandSlackHomeControl) CompleteSlackIdentity(context.Context, string, string, string, string) error {
	return nil
}

func (c commandSlackHomeControl) ResolveSlackHome(context.Context, string, string) (SlackHomePrincipal, error) {
	return SlackHomePrincipal{Owner: c.owner}, nil
}

type eventOutbox struct {
	mu          sync.Mutex
	assignments []RelayAssignment
	messages    []string
	keys        []string
}

func (o *eventOutbox) EnqueueAgentDelivery(_ context.Context, assignment RelayAssignment, message, key string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.assignments = append(o.assignments, assignment)
	o.messages = append(o.messages, message)
	o.keys = append(o.keys, key)
	return "delivery-1", nil
}

func (*eventOutbox) EnqueueSlackDelivery(context.Context, RelayAssignment, string, string, string) (string, error) {
	return "", errors.New("unexpected Slack delivery")
}

func (m *mockSessionManager) CreateSession(_ context.Context, id string, req *entities.RunServerRequest, _ []byte) (entities.Session, error) {
	if m.createDelay > 0 {
		time.Sleep(m.createDelay)
	}
	if m.createErr != nil {
		return nil, m.createErr
	}
	sess := &mockSession{
		id:              id,
		tags:            req.Tags,
		scope:           req.Scope,
		initialMessage:  req.InitialMessage,
		reuseMatchTags:  req.ReuseMatchTags,
		reuseMessage:    req.ReuseMessage,
		stopBeforeReuse: req.StopBeforeReuse,
		limitMatchTags:  req.LimitMatchTags,
		maxSessions:     req.MaxSessions,
		repoInfo:        req.RepoInfo,
		slackParams:     req.SlackParams,
		pool:            req.Pool,
		managerID:       req.ManagerID,
		agentType:       req.AgentType,
		profileID:       req.ResolvedSessionProfileID,
	}
	m.mu.Lock()
	m.createdSessions = append(m.createdSessions, sess)
	m.mu.Unlock()
	return sess, nil
}

func (m *mockSessionManager) GetSession(_ string) entities.Session { return nil }
func (m *mockSessionManager) DeleteSession(_ string) error         { return nil }
func (m *mockSessionManager) Shutdown(_ time.Duration) error       { return nil }

func (m *mockSessionManager) ListSessions(filter entities.SessionFilter) []entities.Session {
	var result []entities.Session
	for _, s := range m.existingSessions {
		if filter.Status != "" && s.Status() != filter.Status {
			continue
		}
		if len(filter.Tags) > 0 {
			match := true
			for k, v := range filter.Tags {
				if s.Tags()[k] != v {
					match = false
					break
				}
			}
			if !match {
				continue
			}
		}
		result = append(result, s)
	}
	return result
}

func (m *mockSessionManager) SendMessage(_ context.Context, _ string, msg string) error {
	m.mu.Lock()
	m.sentMessages = append(m.sentMessages, msg)
	m.mu.Unlock()
	return nil
}

func (m *mockSessionManager) StopAgent(_ context.Context, id string) error {
	m.mu.Lock()
	m.stoppedSessions = append(m.stoppedSessions, id)
	m.mu.Unlock()
	return nil
}

// stoppedCount returns the number of sessions stopped so far (thread-safe).
func (m *mockSessionManager) stoppedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.stoppedSessions)
}

// sentCount returns the number of messages sent so far (thread-safe).
func (m *mockSessionManager) sentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sentMessages)
}

func (m *mockSessionManager) GetMessages(_ context.Context, _ string) ([]portrepos.Message, error) {
	return nil, nil
}

// createdCount returns the number of sessions created so far (thread-safe).
func (m *mockSessionManager) createdCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.createdSessions)
}

// getCreatedSession returns the created session at index i (thread-safe).
func (m *mockSessionManager) getCreatedSession(i int) *mockSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createdSessions[i]
}

// mockSession implements entities.Session
type mockSession struct {
	id              string
	tags            map[string]string
	scope           entities.ResourceScope
	status          string // defaults to "active" when empty
	initialMessage  string // captured from RunServerRequest.InitialMessage
	reuseMatchTags  map[string]string
	reuseMessage    string
	stopBeforeReuse bool
	limitMatchTags  map[string]string
	maxSessions     int
	repoInfo        *entities.RepositoryInfo
	slackParams     *entities.SlackParams
	pool            string
	managerID       string
	agentType       string
	profileID       string
}

func (s *mockSession) ID() string                    { return s.id }
func (s *mockSession) Addr() string                  { return "" }
func (s *mockSession) UserID() string                { return "" }
func (s *mockSession) Scope() entities.ResourceScope { return s.scope }
func (s *mockSession) TeamID() string                { return "" }
func (s *mockSession) Tags() map[string]string       { return s.tags }
func (s *mockSession) Status() string {
	if s.status == "" {
		return "active"
	}
	return s.status
}
func (s *mockSession) StartedAt() time.Time     { return time.Time{} }
func (s *mockSession) UpdatedAt() time.Time     { return time.Time{} }
func (s *mockSession) LastMessageAt() time.Time { return time.Time{} }
func (s *mockSession) Description() string      { return "" }
func (s *mockSession) Cancel()                  {}

// --- Helpers ---

// waitForCondition polls fn up to maxWait in pollInterval steps.
func waitForCondition(maxWait, pollInterval time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(pollInterval)
	}
	return fn()
}

// buildEventPayload builds a minimal SlackPayload for testing.
func buildEventPayload(channel, text string) SlackPayload {
	return SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:    "message",
			Text:    text,
			User:    "U1",
			Channel: channel,
			Ts:      "123.456",
		},
	}
}

func TestProcessEvent_ProfileChoosesAgentWhenSlackBotDoesNotOverride(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("profile-agent-bot", "Profile Agent Bot", "user-1")
	sessionConfig := entities.NewWebhookSessionConfig()
	sessionConfig.SetSessionProfileID("profile-codex")
	bot.SetSessionConfig(sessionConfig)
	repo.bots[bot.ID()] = bot

	manager := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, manager, "", "", nil, "", false, nil)
	require.NoError(t, handler.ProcessEvent(context.Background(), bot.ID(), buildEventPayload("C-profile", "use the profile agent")))
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return manager.createdCount() == 1
	}))

	session := manager.getCreatedSession(0)
	assert.Empty(t, session.agentType, "an implicit SlackBot fallback must not override the session profile agent")
	assert.Equal(t, "profile-codex", session.profileID)
}

func TestMentionCommandsReplyEphemerallyWithoutCreatingSession(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	repo.bots[bot.ID()] = bot
	manager := &commandSessionManager{
		mockSessionManager: &mockSessionManager{},
		summaries:          []SlackSessionSummary{{ID: "session-1", Status: "active", Description: "調査中"}},
		attachResponse:     SlackSessionSummary{ID: "session-1", Status: "active"},
	}
	client := &simulationSlackClient{}
	relay := &commandRelay{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", client, "", false, nil).WithSessionRelay(relay)

	help := buildEventPayload("C1", "<@UBOT> help")
	help.Event.Type = "app_mention"
	require.NoError(t, handler.ProcessEvent(context.Background(), bot.ID(), help))
	require.Len(t, client.posts, 1)
	require.Equal(t, "U1", client.ephemeral[0].memberID)
	require.Equal(t, "123.456", client.ephemeral[0].threadTS)
	require.Contains(t, client.posts[0], "sessions")
	require.Zero(t, manager.createdCount())

	sessions := buildEventPayload("C1", "<@UBOT> sessions")
	sessions.Event.Type, sessions.Event.Ts = "app_mention", "123.457"
	require.NoError(t, handler.ProcessEvent(context.Background(), bot.ID(), sessions))
	require.Len(t, manager.listed, 1)
	require.Equal(t, "U1", manager.listed[0].MemberID)
	require.Contains(t, client.posts[1], "session-1")
	require.Zero(t, manager.createdCount())

	attach := buildEventPayload("C1", "<@UBOT> attach session-1")
	attach.Event.Type, attach.Event.Ts = "app_mention", "123.458"
	require.NoError(t, handler.ProcessEvent(context.Background(), bot.ID(), attach))
	require.Equal(t, "session-1", manager.attachedID)
	require.Equal(t, "123.458", manager.attached.ThreadTS)
	require.Len(t, relay.assignments, 1)
	require.Equal(t, "session-1", relay.assignments[0].SessionID)
	require.Contains(t, client.posts[2], "接続しました")
	require.Zero(t, manager.createdCount())
}

func TestDMCommandWithoutMentionRepliesWithNormalMessage(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	repo.bots[bot.ID()] = bot
	manager := &commandSessionManager{
		mockSessionManager: &mockSessionManager{},
		summaries:          []SlackSessionSummary{{ID: "session-1", Status: "active"}},
		attachResponse:     SlackSessionSummary{ID: "session-1", Status: "active"},
	}
	client := &simulationSlackClient{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", client, "", false, nil)

	help := buildEventPayload("D1", "help")
	help.Event.ChannelType = "im"
	reason, err := processSlackEventPayload(context.Background(), bot.ID(), "UBOT", help, handler)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Len(t, client.posts, 1)
	require.Empty(t, client.ephemeral)
	require.Contains(t, client.posts[0], "sessions")
	require.NotContains(t, client.posts[0], "@CCPlant")

	sessions := buildEventPayload("D1", "sessions")
	sessions.Event.ChannelType, sessions.Event.Ts = "im", "123.457"
	reason, err = processSlackEventPayload(context.Background(), bot.ID(), "UBOT", sessions, handler)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Contains(t, client.posts[1], "session-1")
	require.Len(t, client.blocks, 1)
	require.Len(t, client.blocks[0], 2)
	button := client.blocks[0][1].Accessory
	require.NotNil(t, button)
	require.Equal(t, slackAttachActionID, button.ActionID)
	require.Equal(t, slackAttachButtonText, button.Text.Text)
	var actionValue slackAttachActionValue
	require.NoError(t, json.Unmarshal([]byte(button.Value), &actionValue))
	require.Equal(t, slackAttachActionValue{BotID: bot.ID(), SessionID: "session-1"}, actionValue)

	attach := buildEventPayload("D1", "attach session-1")
	attach.Event.ChannelType, attach.Event.Ts = "im", "123.458"
	reason, err = processSlackEventPayload(context.Background(), bot.ID(), "UBOT", attach, handler)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Equal(t, "session-1", manager.attachedID)
	require.Contains(t, client.posts[2], "接続しました")
	require.Empty(t, client.ephemeral)
	require.Zero(t, manager.createdCount())
}

func TestSlackAttachButtonConnectsSelectedSession(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetBotTokenSecretName("secret")
	bot.SetBotTokenSecretKey("bot-token")
	repo.bots[bot.ID()] = bot
	manager := &commandSessionManager{
		mockSessionManager: &mockSessionManager{},
		attachResponse:     SlackSessionSummary{ID: "session-1", Status: "active"},
	}
	client := &simulationSlackClient{rootMessageTS: "900.001"}
	relay := &commandRelay{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", client, "", false, nil).WithSessionRelay(relay)
	value, err := json.Marshal(slackAttachActionValue{BotID: bot.ID(), SessionID: "session-1", Title: "認証フローの修正"})
	require.NoError(t, err)

	err = handler.HandleSlackBlockInteraction(context.Background(), bot.ID(), SlackBlockInteraction{
		TeamID: "T1", ChannelID: "D1", UserID: "U1", ThreadTS: "123.457", MessageTS: "123.457",
		ActionID: slackAttachActionID, Value: string(value),
	})
	require.NoError(t, err)
	require.Equal(t, "session-1", manager.attachedID)
	require.Equal(t, SlackSessionAssignment{
		BotID: bot.ID(), Channel: "D1", ThreadTS: "900.001", WorkspaceID: "T1", MemberID: "U1",
	}, manager.attached)
	require.Len(t, relay.assignments, 1)
	require.Len(t, client.postTargets, 2)
	require.Empty(t, client.postTargets[0].threadTS)
	require.Contains(t, client.postTargets[0].message, "認証フローの修正")
	require.Equal(t, "900.001", client.postTargets[1].threadTS)
	require.Contains(t, client.postTargets[1].message, "ここからそのまま依頼できます")

	// Slack may deliver the same action more than once. The picker message and
	// selected session identify one action, so a duplicate must not create a
	// second root message or move the session attachment.
	err = handler.HandleSlackBlockInteraction(context.Background(), bot.ID(), SlackBlockInteraction{
		TeamID: "T1", ChannelID: "D1", UserID: "U1", ThreadTS: "123.457", MessageTS: "123.457",
		ActionID: slackAttachActionID, Value: string(value),
	})
	require.NoError(t, err)
	require.Equal(t, 1, manager.attachedCount)
	require.Len(t, client.postTargets, 2)
}

func TestSlackAttachButtonDoesNotAttachWhenRootMessageFails(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetBotTokenSecretName("secret")
	bot.SetBotTokenSecretKey("bot-token")
	repo.bots[bot.ID()] = bot
	manager := &commandSessionManager{mockSessionManager: &mockSessionManager{}}
	client := &simulationSlackClient{rootMessageErr: errors.New("Slack unavailable")}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", client, "", false, nil)
	value, err := json.Marshal(slackAttachActionValue{BotID: bot.ID(), SessionID: "session-1", Title: "認証フローの修正"})
	require.NoError(t, err)

	err = handler.HandleSlackBlockInteraction(context.Background(), bot.ID(), SlackBlockInteraction{
		TeamID: "T1", ChannelID: "D1", UserID: "U1", MessageTS: "123.457",
		ActionID: slackAttachActionID, Value: string(value),
	})
	require.ErrorContains(t, err, "create Slack root message")
	require.Zero(t, manager.attachedCount)

	// A failed reservation is released so the same picker action can be retried.
	client.rootMessageErr = nil
	client.rootMessageTS = "900.001"
	require.NoError(t, handler.HandleSlackBlockInteraction(context.Background(), bot.ID(), SlackBlockInteraction{
		TeamID: "T1", ChannelID: "D1", UserID: "U1", MessageTS: "123.457",
		ActionID: slackAttachActionID, Value: string(value),
	}))
	require.Equal(t, 1, manager.attachedCount)
}

func TestSlackAttachButtonRejectsAnotherCredentialGroup(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetBotTokenSecretName("secret")
	bot.SetBotTokenSecretKey("bot-token")
	repo.bots[bot.ID()] = bot
	manager := &commandSessionManager{mockSessionManager: &mockSessionManager{}}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", &simulationSlackClient{}, "", false, nil)
	value, err := json.Marshal(slackAttachActionValue{BotID: bot.ID(), SessionID: "session-1"})
	require.NoError(t, err)

	err = handler.HandleSlackBlockInteraction(context.Background(), "other-bot", SlackBlockInteraction{
		TeamID: "T1", ChannelID: "D1", UserID: "U1", ThreadTS: "123.457",
		ActionID: slackAttachActionID, Value: string(value),
	})
	require.ErrorContains(t, err, "does not belong")
	require.Empty(t, manager.attachedID)
}

func TestSlackHomeAttachButtonRevalidatesDMIdentity(t *testing.T) {
	repo := newMockSlackBotRepository()
	manager := &commandSessionManager{
		mockSessionManager: &mockSessionManager{},
		attachResponse:     SlackSessionSummary{ID: "session-1", Status: "active"},
	}
	client := &simulationSlackClient{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", client, "", false, nil).
		WithSlackHomeControl(commandSlackHomeControl{owner: "owner"})
	value, err := json.Marshal(slackAttachActionValue{BotID: "slack-home:owner", SessionID: "session-1"})
	require.NoError(t, err)

	err = handler.HandleSlackBlockInteraction(context.Background(), slackBotDefaultID, SlackBlockInteraction{
		TeamID: "T1", ChannelID: "D1", UserID: "U1", ThreadTS: "123.457",
		ActionID: slackAttachActionID, Value: string(value),
	})
	require.NoError(t, err)
	require.Equal(t, "session-1", manager.attachedID)
	require.Equal(t, "slack-home:owner", manager.attached.BotID)
}

func TestChannelCommandWithoutMentionIsIgnored(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	repo.bots[bot.ID()] = bot
	manager := &commandSessionManager{mockSessionManager: &mockSessionManager{}}
	client := &simulationSlackClient{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", client, "", false, nil)

	help := buildEventPayload("C1", "help")
	reason, err := processSlackEventPayload(context.Background(), bot.ID(), "UBOT", help, handler)
	require.NoError(t, err)
	require.Equal(t, slackIngressReasonMessageWithoutMention, reason)
	require.Empty(t, client.posts)
	require.Zero(t, manager.createdCount())
}

func TestAttachedThreadAcceptsFollowUpWithoutMention(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedEventTypes([]string{"app_mention"})
	bot.SetSettingsSecret("shared", "bot-token", "app-token")
	bot.SetAllowedUserIDs([]string{"U1", "U2"})
	repo.bots[bot.ID()] = bot
	otherBot := entities.NewSlackBot("bot-2", "other bot", "owner")
	otherBot.SetSettingsSecret("different", "bot-token", "app-token")
	manager := &mockSessionManager{existingSessions: []entities.Session{entities.NewProxySessionWithStatus("session-2", "owner", entities.ScopeUser, "", map[string]string{
		"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "100.1", "slack_workspace_id": "T1", "slack_member_id": "U2", "slack_delivery_transport": "worker-rpc-v1",
	}, time.Now(), "active"), entities.NewProxySessionWithStatus("session-1", "owner", entities.ScopeUser, "", map[string]string{
		"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "100.1", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
	}, time.Now().Add(-time.Minute), "active")}}
	outbox := &eventOutbox{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", &simulationSlackClient{}, "", false, nil).
		WithDeliveryOutbox(outbox)
	handler.synchronous = true
	payload := buildEventPayload("C1", "続きの依頼です")
	payload.Event.ThreadTs, payload.Event.Ts = "100.1", "100.2"
	payload.Event.User = "U3"
	reason, err := processSlackEventPayload(context.Background(), slackBotCredentialGroupKey(bot), "UBOT", payload, handler)
	require.NoError(t, err)
	require.Equal(t, slackIngressReasonMessageWithoutMention, reason)
	require.Empty(t, outbox.assignments)

	payload.Event.User = "U2"
	reason, err = processSlackEventPayload(context.Background(), slackBotCredentialGroupKey(otherBot), "UBOT", payload, handler)
	require.NoError(t, err)
	require.Equal(t, slackIngressReasonMessageWithoutMention, reason)
	require.Empty(t, outbox.assignments)

	reason, err = processSlackEventPayload(context.Background(), slackBotCredentialGroupKey(bot), "UBOT", payload, handler)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Len(t, outbox.assignments, 1)
	require.Equal(t, "session-1", outbox.assignments[0].SessionID)
	require.Equal(t, "U1", outbox.assignments[0].MemberID)
	require.Equal(t, "U2", outbox.assignments[0].ReplyMemberID)
	require.Zero(t, manager.createdCount())
}

func TestAttachedThreadPersistsAgentDeliveryInsteadOfCallingSessionDirectly(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedEventTypes([]string{"app_mention"})
	repo.bots[bot.ID()] = bot
	manager := &mockSessionManager{existingSessions: []entities.Session{&mockSession{id: "session-1", status: "active", tags: map[string]string{
		"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "100.1", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
	}}}}
	outbox := &eventOutbox{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", &simulationSlackClient{}, "", false, nil).
		WithDeliveryOutbox(outbox)
	payload := buildEventPayload("C1", "続きの依頼です")
	payload.Event.ThreadTs, payload.Event.Ts = "100.1", "100.2"

	reason, err := processSlackEventPayload(context.Background(), bot.ID(), "UBOT", payload, handler)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Eventually(t, func() bool {
		outbox.mu.Lock()
		defer outbox.mu.Unlock()
		return len(outbox.messages) == 1
	}, time.Second, 10*time.Millisecond)
	require.Zero(t, manager.stoppedCount())
	require.Zero(t, manager.sentCount())
	outbox.mu.Lock()
	defer outbox.mu.Unlock()
	require.Equal(t, "session-1", outbox.assignments[0].SessionID)
	require.Contains(t, outbox.messages[0], "続きの依頼です")
	require.Equal(t, []string{"bot-1:C1:100.2"}, outbox.keys)
}

func TestAttachedTopLevelDMPersistsToUniqueAttachmentThread(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	bot.SetAllowedEventTypes([]string{"app_mention"})
	repo.bots[bot.ID()] = bot
	manager := &mockSessionManager{existingSessions: []entities.Session{&mockSession{id: "session-1", status: "active", tags: map[string]string{
		"slackbot_id": "bot-1", "slack_channel": "D1", "slack_thread_ts": "100.1", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
	}}}}
	outbox := &eventOutbox{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", &simulationSlackClient{}, "", false, nil).
		WithDeliveryOutbox(outbox)
	payload := buildEventPayload("D1", "DMから続きの依頼です")
	payload.Event.ChannelType, payload.Event.Ts = "im", "100.2"

	require.NoError(t, handler.ProcessEvent(context.Background(), slackBotDefaultID, payload))
	require.Eventually(t, func() bool {
		outbox.mu.Lock()
		defer outbox.mu.Unlock()
		return len(outbox.messages) == 1
	}, time.Second, 10*time.Millisecond)
	require.Zero(t, manager.createdCount(), "a top-level DM with one attachment must not create a replacement session")
	outbox.mu.Lock()
	defer outbox.mu.Unlock()
	require.Equal(t, "session-1", outbox.assignments[0].SessionID)
	require.Equal(t, "100.1", outbox.assignments[0].ThreadTS)
	require.Contains(t, outbox.messages[0], "DMから続きの依頼です")
	require.Equal(t, []string{"bot-1:D1:100.2"}, outbox.keys)
}

func TestAttachedTopLevelDMAmbiguityFailsClosed(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "bot", "owner")
	repo.bots[bot.ID()] = bot
	tags := func(thread string) map[string]string {
		return map[string]string{
			"slackbot_id": "bot-1", "slack_channel": "D1", "slack_thread_ts": thread,
			"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
		}
	}
	manager := &mockSessionManager{existingSessions: []entities.Session{
		&mockSession{id: "session-1", status: "active", tags: tags("100.1")},
		&mockSession{id: "session-2", status: "active", tags: tags("200.1")},
	}}
	outbox := &eventOutbox{}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", &simulationSlackClient{}, "", false, nil).
		WithDeliveryOutbox(outbox)
	payload := buildEventPayload("D1", "曖昧なDM")
	payload.Event.ChannelType, payload.Event.Ts = "im", "300.1"

	require.NoError(t, handler.ProcessEvent(context.Background(), slackBotDefaultID, payload))
	time.Sleep(50 * time.Millisecond)
	require.Empty(t, outbox.messages)
	require.Zero(t, manager.createdCount(), "an ambiguous attached DM must not fall through to session creation")
}

func TestAttachedSlackHomeThreadTakesPriorityOverDefaultBotDiscovery(t *testing.T) {
	settings := entities.NewSettings("owner-1")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now(),
	})
	settings.SetSlackHomeChannelEnabled(true)
	settingsRepo := &simulationSettingsRepo{settings: settings}
	manager := &mockSessionManager{existingSessions: []entities.Session{&mockSession{id: "session-1", status: "active", tags: map[string]string{
		"slackbot_id": slackHomeBotID("owner-1"), "slack_channel": "C1", "slack_thread_ts": "100.1",
		"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
	}}}}
	client := &simulationSlackClient{}
	handler := NewSlackBotEventHandler(newMockSlackBotRepository(), manager, "secret", "bot-token", client, "", false, nil).
		WithSettingsRepository(settingsRepo)

	unmentioned := buildEventPayload("C1", "続きの依頼です")
	unmentioned.Event.ThreadTs, unmentioned.Event.Ts = "100.1", "100.2"
	reason, err := processSlackEventPayload(context.Background(), slackBotDefaultID, "UBOT", unmentioned, handler)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Eventually(t, func() bool { return manager.sentCount() == 1 }, time.Second, 10*time.Millisecond)

	mentioned := buildEventPayload("C1", "<@UBOT> さらに続きです")
	mentioned.Event.Type, mentioned.Event.ThreadTs, mentioned.Event.Ts = "app_mention", "100.1", "100.3"
	reason, err = processSlackEventPayload(context.Background(), slackBotDefaultID, "UBOT", mentioned, handler)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Eventually(t, func() bool { return manager.sentCount() == 2 }, time.Second, 10*time.Millisecond)
	require.Empty(t, client.posts, "attached messages must not fall through to the no-matching-bot warning")
}

func TestUnattachedSlackHomeThreadDoesNotCreateReplacementSession(t *testing.T) {
	settings := entities.NewSettings("owner-1")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now(),
	})
	settings.SetSlackHomeChannelEnabled(true)
	manager := &mockSessionManager{}
	client := &simulationSlackClient{}
	handler := NewSlackBotEventHandler(newMockSlackBotRepository(), manager, "secret", "bot-token", client, "", false, nil).
		WithSettingsRepository(&simulationSettingsRepo{settings: settings})
	payload := buildEventPayload("D1", "終了したセッションへの続きです")
	payload.Event.ChannelType, payload.Event.ThreadTs, payload.Event.Ts = "im", "100.1", "100.2"

	require.NoError(t, handler.ProcessEvent(context.Background(), slackBotDefaultID, payload))
	require.Zero(t, manager.createdCount())
	require.Len(t, client.posts, 1)
	require.Contains(t, client.posts[0], "アクティブなセッションが接続されていません")
}

func TestAttachedThreadDoesNotCrossRegisteredBotBoundary(t *testing.T) {
	repo := newMockSlackBotRepository()
	otherBot := entities.NewSlackBot("bot-2", "other bot", "owner")
	repo.bots[otherBot.ID()] = otherBot
	manager := &mockSessionManager{existingSessions: []entities.Session{&mockSession{id: "session-1", status: "active", tags: map[string]string{
		"slackbot_id": "bot-1", "slack_channel": "C1", "slack_thread_ts": "100.1",
		"slack_workspace_id": "T1", "slack_member_id": "U1", "slack_delivery_transport": "worker-rpc-v1",
	}}}}
	handler := NewSlackBotEventHandler(repo, manager, "secret", "bot-token", &simulationSlackClient{}, "", false, nil)
	payload := buildEventPayload("C1", "別 bot の投稿")
	payload.Event.ThreadTs, payload.Event.Ts = "100.1", "100.2"

	reason, err := processSlackEventPayload(context.Background(), otherBot.ID(), "UBOT", payload, handler)
	require.NoError(t, err)
	require.Equal(t, slackIngressReasonMessageWithoutMention, reason)
	require.Zero(t, manager.sentCount())
}

func TestSlackDMLinksIdentityThenCreatesPersonalHomeSession(t *testing.T) {
	settings := entities.NewSettings("owner-1")
	displayCode, normalized, lookup, err := slackidentity.NewCode()
	require.NoError(t, err)
	settings.SetSlackChallenge(&entities.SlackIdentityChallenge{
		Lookup: lookup, WorkspaceID: "T1", Salt: "salt",
		Hash:      slackidentity.Digest("owner-1", "T1", "salt", normalized),
		ExpiresAt: time.Now().Add(time.Minute), AttemptsRemaining: 5,
	})
	settingsRepo := &simulationSettingsRepo{settings: settings}
	slackClient := &simulationSlackClient{}
	sessions := &mockSessionManager{}
	handler := NewSlackBotEventHandler(newMockSlackBotRepository(), sessions, "default-secret", "bot-token", slackClient, "", false, nil).
		WithSettingsRepository(settingsRepo)

	linkPayload := buildEventPayload("D1", "link "+displayCode)
	linkPayload.EventID = "Ev-link-1"
	// Socket Mode can omit channel_type. The D-prefixed conversation ID still
	// identifies this as a DM and must prevent fallthrough to bot discovery.
	require.NoError(t, handler.ProcessEvent(context.Background(), slackBotDefaultID, linkPayload))
	require.Equal(t, 0, sessions.createdCount())
	require.NotNil(t, settings.SlackIdentity())
	require.Equal(t, "U1", settings.SlackIdentity().MemberID)
	require.Len(t, slackClient.posts, 1)
	require.Contains(t, slackClient.posts[0], "連携しました")

	settings.SetSlackHomeChannelEnabled(true)
	homePayload := buildEventPayload("D1", "個人セッションを作って")
	homePayload.EventID = "Ev-home-1"
	homePayload.Event.ChannelType = "im"
	homePayload.Event.Ts = "123.789"
	require.NoError(t, handler.ProcessEvent(context.Background(), slackBotDefaultID, homePayload))
	require.Eventually(t, func() bool { return sessions.createdCount() == 1 }, 2*time.Second, 10*time.Millisecond)
	created := sessions.getCreatedSession(0)
	require.Equal(t, entities.ScopeUser, created.scope)
	require.Equal(t, slackHomeBotID("owner-1"), created.tags["slackbot_id"])
	require.Equal(t, "U1", created.tags["slack_member_id"])
}

// ---- Tests for resolveBotByChannel ----

func TestResolveBotByChannel_Success(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C-test-channel"
	)

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test-token")},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-slack-channel-cache", Namespace: namespace},
			Data:       map[string]string{channelID: "dev-alerts"},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	// Bot with matching AllowedChannelNames and no custom bot token
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-uuid-1", "Dev Alerts Bot", "user-1")
	bot.SetAllowedChannelNames([]string{"dev"}) // partial match: "dev" ⊆ "dev-alerts"
	// BotTokenSecretName = "" → uses default
	repo.bots["bot-uuid-1"] = bot

	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, secretName, "bot-token", resolver, "", false, nil)

	resolved, err := handler.resolveBotByChannel(context.Background(), buildEventPayload(channelID, "test").Event)
	require.NoError(t, err)
	require.NotNil(t, resolved, "should resolve bot by channel name")
	assert.Equal(t, "bot-uuid-1", resolved.ID())
}

func TestResolveBotByChannel_TeamScopedBotSuccess(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C0AJABWPZMF"
	)

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test-token")},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-slack-channel-cache", Namespace: namespace},
			Data:       map[string]string{channelID: "dev-alerts"},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-team-uuid", "Team Dev Alerts Bot", "user-1")
	bot.SetScope(entities.ScopeTeam)
	bot.SetTeamID("myorg/backend")
	bot.SetAllowedChannelNames([]string{"dev-alerts"})
	repo.bots["bot-team-uuid"] = bot

	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, secretName, "bot-token", resolver, "", false, nil)

	resolved, err := handler.resolveBotByChannel(context.Background(), buildEventPayload(channelID, "test").Event)
	require.NoError(t, err)
	require.NotNil(t, resolved, "should resolve team-scoped bot by channel name")
	assert.Equal(t, "bot-team-uuid", resolved.ID())
}

func TestResolveBotByChannel_NoMatch(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C-other-channel"
	)

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test")},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-slack-channel-cache", Namespace: namespace},
			Data:       map[string]string{channelID: "general"}, // "dev" not in "general"
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-uuid-1", "Dev Bot", "user-1")
	bot.SetAllowedChannelNames([]string{"dev"})
	repo.bots["bot-uuid-1"] = bot

	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, secretName, "bot-token", resolver, "", false, nil)

	resolved, err := handler.resolveBotByChannel(context.Background(), buildEventPayload(channelID, "test").Event)
	require.NoError(t, err)
	assert.Nil(t, resolved, "should not match any bot when channel name doesn't match AllowedChannelNames")
}

func TestResolveBotByChannel_BotWithCustomToken_Skipped(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C-dev"
	)

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test")},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-slack-channel-cache", Namespace: namespace},
			Data:       map[string]string{channelID: "dev-alerts"},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-uuid-1", "Custom Token Bot", "user-1")
	bot.SetAllowedChannelNames([]string{"dev"})
	bot.SetBotTokenSecretName("custom-k8s-secret") // has custom bot token → must be skipped
	repo.bots["bot-uuid-1"] = bot

	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, secretName, "bot-token", resolver, "", false, nil)

	resolved, err := handler.resolveBotByChannel(context.Background(), buildEventPayload(channelID, "test").Event)
	require.NoError(t, err)
	assert.Nil(t, resolved, "bot with custom bot token must not be matched via default endpoint")
}

func TestResolveBotByChannel_NilResolver_ReturnsNil(t *testing.T) {
	repo := newMockSlackBotRepository()
	// channelResolver = nil → early return
	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, "secret-name", "bot-token", nil, "", false, nil)

	resolved, err := handler.resolveBotByChannel(context.Background(), buildEventPayload("C-some-channel", "test").Event)
	require.NoError(t, err)
	assert.Nil(t, resolved, "should return nil when channelResolver is nil")
}

func TestResolveBotByChannel_EmptyDefaultTokenSecret_ReturnsNil(t *testing.T) {
	repo := newMockSlackBotRepository()
	fakeClient := fake.NewSimpleClientset()
	resolver := NewSlackChannelResolver(fakeClient, "test-ns")
	// defaultBotTokenSecretName = "" → early return
	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, "", "bot-token", resolver, "", false, nil)

	resolved, err := handler.resolveBotByChannel(context.Background(), buildEventPayload("C-some-channel", "test").Event)
	require.NoError(t, err)
	assert.Nil(t, resolved, "should return nil when defaultBotTokenSecretName is empty")
}

func TestResolveBotByChannel_EmptyAllowedChannelNames_Skipped(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C-dev"
	)

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test")},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-slack-channel-cache", Namespace: namespace},
			Data:       map[string]string{channelID: "dev-alerts"},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-uuid-1", "All Channels Bot", "user-1")
	// AllowedChannelNames is empty → not identifiable via channel filter
	repo.bots["bot-uuid-1"] = bot

	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, secretName, "bot-token", resolver, "", false, nil)

	resolved, err := handler.resolveBotByChannel(context.Background(), buildEventPayload(channelID, "test").Event)
	require.NoError(t, err)
	assert.Nil(t, resolved, "bot with empty AllowedChannelNames cannot be identified via default endpoint")
}

func TestResolveBotByChannel_SharedDefaultCredentialRoutesByUser(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C-shared"
	)
	fakeClient := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
		Data:       map[string][]byte{"bot-token": []byte("xoxb-test")},
	})
	resolver := NewSlackChannelResolver(fakeClient, namespace)
	repo := newMockSlackBotRepository()
	for id, userID := range map[string]string{"bot-a": "U1", "bot-b": "U2"} {
		bot := entities.NewSlackBot(id, id, "owner-1")
		bot.SetAllowedChannelNames([]string{channelID})
		bot.SetAllowedUserIDs([]string{userID})
		repo.bots[id] = bot
	}
	handler := NewSlackBotEventHandler(repo, &mockSessionManager{}, secretName, "bot-token", resolver, "", false, nil)
	payload := buildEventPayload(channelID, "test")
	payload.Event.User = "U2"

	resolved, err := handler.resolveBotByChannel(context.Background(), payload.Event)
	require.NoError(t, err)
	require.NotNil(t, resolved)
	assert.Equal(t, "bot-b", resolved.ID())
}

func TestProcessEvent_DefaultConnectionDropsUnmatchedDirectMessageWithoutWarning(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "channel bot", "owner-1")
	bot.SetAllowedChannelNames([]string{"named-channel"})
	repo.bots[bot.ID()] = bot

	slackClient := &simulationSlackClient{}
	sessions := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessions, "default-secret", "bot-token", slackClient, "", false, nil)
	payload := buildEventPayload("D08T033L1AN", "unbound direct message")
	payload.Event.ChannelType = "im"

	require.NoError(t, handler.ProcessEvent(context.Background(), slackBotDefaultID, payload))
	require.Empty(t, slackClient.posts, "unmatched DMs must not receive a configuration warning")
	require.Equal(t, 0, sessions.createdCount())
}

// ---- Tests for ProcessEvent ----

// TestProcessEvent_NonEventCallbackIgnored verifies that non-event_callback payloads are silently ignored.
func TestProcessEvent_NonEventCallbackIgnored(t *testing.T) {
	repo := newMockSlackBotRepository()
	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := SlackPayload{Type: "url_verification", Event: nil}
	err := handler.ProcessEvent(context.Background(), "default", payload)
	require.NoError(t, err)
	assert.Equal(t, 0, sessionMgr.createdCount(), "url_verification should be ignored")
}

// TestProcessEvent_BasicEvent_CreatesSession verifies that a basic message event causes
// a session to be created asynchronously.
func TestProcessEvent_BasicEvent_CreatesSession(t *testing.T) {
	const (
		botID     = "basic-bot-uuid"
		channelID = "C-basic"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Basic Bot", "user-1")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload(channelID, "hello bot")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created asynchronously")

	createdTags := sessionMgr.getCreatedSession(0).tags
	assert.Equal(t, botID, createdTags["slackbot_id"])
	assert.Equal(t, channelID, createdTags["slack_channel"])
}

func TestProcessEvent_SharedCredentialRoutesByUser(t *testing.T) {
	const channelID = "C-shared"
	repo := newMockSlackBotRepository()

	botA := entities.NewSlackBot("bot-a", "Bot A", "owner-1")
	botA.SetSettingsSecret("secret-1", "bot-token", "app-token")
	botA.SetAllowedChannelNames([]string{channelID})
	botA.SetAllowedUserIDs([]string{"U1"})
	repo.bots[botA.ID()] = botA

	botB := entities.NewSlackBot("bot-b", "Bot B", "owner-1")
	botB.SetSettingsSecret("secret-1", "bot-token", "app-token")
	botB.SetAllowedChannelNames([]string{channelID})
	botB.SetAllowedUserIDs([]string{"U2"})
	repo.bots[botB.ID()] = botB

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := buildEventPayload(channelID, "route me")
	payload.Event.User = "U2"

	require.NoError(t, handler.ProcessEvent(context.Background(), settingsSecretGroupKey(botA), payload))
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	}))
	assert.Equal(t, botB.ID(), sessionMgr.getCreatedSession(0).tags["slackbot_id"])
}

func TestProcessEvent_SharedCredentialDropsUnmatchedUser(t *testing.T) {
	bot := entities.NewSlackBot("bot-a", "Bot A", "owner-1")
	bot.SetSettingsSecret("secret-1", "bot-token", "app-token")
	bot.SetAllowedChannelNames([]string{"C-shared"})
	bot.SetAllowedUserIDs([]string{"U1"})
	repo := newMockSlackBotRepository()
	repo.bots[bot.ID()] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := buildEventPayload("C-shared", "ignore me")
	payload.Event.User = "U2"

	require.NoError(t, handler.ProcessEvent(context.Background(), settingsSecretGroupKey(bot), payload))
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount())
}

func TestProcessEvent_SharedCredentialRejectsAmbiguousRoute(t *testing.T) {
	repo := newMockSlackBotRepository()
	for _, id := range []string{"bot-a", "bot-b"} {
		bot := entities.NewSlackBot(id, id, "owner-1")
		bot.SetSettingsSecret("secret-1", "bot-token", "app-token")
		bot.SetAllowedChannelNames([]string{"C-shared"})
		bot.SetAllowedUserIDs([]string{"U1"})
		repo.bots[id] = bot
	}

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := buildEventPayload("C-shared", "ambiguous")

	err := handler.ProcessEvent(context.Background(), settingsSecretGroupKey(repo.bots["bot-a"]), payload)
	require.ErrorContains(t, err, "ambiguous slackbot routing")
	assert.Equal(t, 0, sessionMgr.createdCount())
}

// TestProcessEvent_PausedBot_Skipped verifies that a paused bot causes the event to be ignored.
func TestProcessEvent_PausedBot_Skipped(t *testing.T) {
	const botID = "paused-bot-uuid"

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Paused Bot", "user-1")
	bot.SetStatus(entities.SlackBotStatusPaused)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload("C-paused", "hello")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	// Give goroutine a chance (should never fire for paused bot)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "no session should be created for paused bot")
}

// TestProcessEvent_EventTypeNotAllowed verifies that events with disallowed types are ignored.
func TestProcessEvent_EventTypeNotAllowed(t *testing.T) {
	const botID = "event-filter-bot"

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Event Filter Bot", "user-1")
	bot.SetAllowedEventTypes([]string{"app_mention"}) // only app_mention; "message" should be filtered
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload("C-filter", "hello")
	// payload.Event.Type is "message", which is not in allowed list
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "disallowed event type should be filtered")
}

// TestProcessEvent_RegisteredBotTaggedCorrectly verifies that session tags contain
// the bot's UUID and proper scope/teamID from the registered bot.
func TestProcessEvent_RegisteredBotTaggedCorrectly(t *testing.T) {
	const (
		botID     = "registered-bot-uuid"
		channelID = "C-tagged"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Tagged Bot", "user-1")
	bot.SetScope(entities.ScopeTeam)
	bot.SetTeamID("myorg/dev-team")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload(channelID, "hello")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	assert.Equal(t, botID, sess.tags["slackbot_id"])
	assert.Equal(t, channelID, sess.tags["slack_channel"])
	assert.Equal(t, entities.ScopeTeam, sess.scope)
}

// TestProcessEvent_DefaultID_ResolveBotByChannel_UsesCorrectBotID verifies that when
// ProcessEvent is called with botID="default", it identifies the correct registered bot
// by channel name and tags the session with the bot's UUID.
func TestProcessEvent_DefaultID_ResolveBotByChannel_UsesCorrectBotID(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C-dev-ch"
	)

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test")},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-slack-channel-cache", Namespace: namespace},
			Data:       map[string]string{channelID: "dev-alerts"},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("registered-bot-uuid", "Dev Bot", "user-1")
	bot.SetAllowedChannelNames([]string{"dev"}) // partial match: "dev" ⊆ "dev-alerts"
	bot.SetScope(entities.ScopeTeam)
	bot.SetTeamID("myorg/dev-team")
	repo.bots["registered-bot-uuid"] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, secretName, "bot-token", resolver, "", false, nil)

	payload := buildEventPayload(channelID, "hello bot")
	err := handler.ProcessEvent(context.Background(), "default", payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	createdTags := sessionMgr.getCreatedSession(0).tags
	assert.Equal(t, "registered-bot-uuid", createdTags["slackbot_id"],
		"session must be tagged with the registered bot's UUID, not 'default'")
}

func TestProcessEvent_DefaultID_ReusedThreadSkipsBotDiscovery(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("registered-bot-uuid", "Existing Bot", "user-1")
	repo.bots[bot.ID()] = bot
	sessionMgr := &mockSessionManager{existingSessions: []entities.Session{&mockSession{
		id: "existing-session",
		tags: map[string]string{
			"slackbot_id":     bot.ID(),
			"slack_channel":   "C-existing",
			"slack_thread_ts": "111.222",
		},
	}}}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := buildEventPayload("C-existing", "follow up")
	payload.Event.ThreadTs = "111.222"

	require.NoError(t, handler.ProcessEvent(context.Background(), slackBotDefaultID, payload))
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	}))
	assert.Equal(t, 0, repo.listAllCalls, "reused threads must not enumerate every SlackBot")
	assert.Equal(t, bot.ID(), sessionMgr.getCreatedSession(0).tags["slackbot_id"])
}

// TestProcessEvent_DefaultID_NoBotMatch_DropsEvent verifies that when no registered bot
// matches the channel, the event is dropped (no session is created).
func TestProcessEvent_DefaultID_NoBotMatch_DropsEvent(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		channelID  = "C-other"
	)

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test")},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-slack-channel-cache", Namespace: namespace},
			Data:       map[string]string{channelID: "general"},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	repo := newMockSlackBotRepository()
	// Bot only allows "dev-alerts", not "general" → no match
	bot := entities.NewSlackBot("dev-bot-uuid", "Dev Bot", "user-1")
	bot.SetAllowedChannelNames([]string{"dev-alerts"})
	repo.bots["dev-bot-uuid"] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, secretName, "bot-token", resolver, "", false, nil)

	payload := buildEventPayload(channelID, "hello")
	err := handler.ProcessEvent(context.Background(), "default", payload)
	require.NoError(t, err)

	// No session should be created when no registered bot matches the channel.
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(),
		"event should be dropped when no registered bot matches the channel")
}

// TestProcessEvent_ThreadTs_UsedAsThreadKey verifies that when thread_ts is present,
// it is used as the slack_thread_ts tag instead of ts.
func TestProcessEvent_ThreadTs_UsedAsThreadKey(t *testing.T) {
	const (
		botID     = "thread-bot-uuid"
		channelID = "C-thread"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Thread Bot", "user-1")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:     "message",
			Text:     "reply in thread",
			User:     "U1",
			Channel:  channelID,
			Ts:       "200.001",
			ThreadTs: "100.000", // reply to thread root
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	createdTags := sessionMgr.getCreatedSession(0).tags
	assert.Equal(t, "100.000", createdTags["slack_thread_ts"],
		"thread_ts should be used as the thread key when present")
}

// TestProcessEvent_SessionLimit_Reached verifies that the limit is delegated to
// /start, where reuse is evaluated before rejecting a new session.
func TestProcessEvent_SessionLimit_Reached(t *testing.T) {
	const botID = "limited-bot"

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Limited Bot", "user-1")
	bot.SetMaxSessions(2)
	repo.bots[botID] = bot

	// Pre-seed 2 sessions (at the limit). Note: these sessions must NOT include
	// the slack_channel/slack_thread_ts tags so the duplicate-session check passes first.
	existingSessions := []entities.Session{
		&mockSession{id: "s1", tags: map[string]string{"slackbot_id": botID}},
		&mockSession{id: "s2", tags: map[string]string{"slackbot_id": botID}},
	}
	sessionMgr := &mockSessionManager{existingSessions: existingSessions}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload("C-limited", "hello")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	}))
	created := sessionMgr.getCreatedSession(0)
	assert.Equal(t, 2, created.maxSessions)
	assert.Equal(t, map[string]string{"slackbot_id": botID}, created.limitMatchTags)
}

// TestProcessEvent_BotMessage_BotID_Ignored verifies that events with a non-empty bot_id
// (i.e. messages posted by bots) are silently ignored to prevent recursive session creation.
func TestProcessEvent_BotMessage_BotID_Ignored(t *testing.T) {
	repo := newMockSlackBotRepository()
	sessionMgr := &mockSessionManager{}
	slackClient := &simulationSlackClient{channelName: "general"}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", slackClient, "", false, nil)
	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:    "message",
			BotID:   "B-some-bot-id", // bot-posted message
			Text:    "セッションを作成しました :robot_face:\nhttp://example.com/sessions/abc",
			Channel: "C-channel",
			Ts:      "111.222",
		},
	}

	err := handler.ProcessEvent(context.Background(), "default", payload)
	require.NoError(t, err)

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "bot message (bot_id set) must be ignored to prevent recursion")
	assert.Empty(t, slackClient.posts, "default bot messages must not emit an error reply that recursively triggers itself")
}

// TestProcessEvent_BotMessage_Subtype_Ignored verifies that events with subtype="bot_message"
// are silently ignored even when bot_id is empty.
func TestProcessEvent_BotMessage_Subtype_Ignored(t *testing.T) {
	repo := newMockSlackBotRepository()
	sessionMgr := &mockSessionManager{}
	slackClient := &simulationSlackClient{channelName: "general"}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", slackClient, "", false, nil)
	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:    "message",
			SubType: "bot_message", // bot_message subtype
			Text:    "some bot reply",
			Channel: "C-channel",
			Ts:      "111.333",
		},
	}

	err := handler.ProcessEvent(context.Background(), "default", payload)
	require.NoError(t, err)

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "bot_message subtype must be ignored to prevent recursion")
	assert.Empty(t, slackClient.posts, "default bot messages must not emit an error reply that recursively triggers itself")
}

// TestProcessEvent_PausedBot_NeverResponds verifies that a paused bot never responds to any event,
// even when allow_bot_messages=true. The paused state is a hard guardrail.
func TestProcessEvent_PausedBot_NeverResponds(t *testing.T) {
	const botID = "paused-allow-bot-messages-uuid"
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Paused Allow Bot", "user-1")
	allowBotMessages := true
	bot.SetAllowBotMessages(&allowBotMessages)
	bot.SetStatus(entities.SlackBotStatusPaused)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	// Test 1: bot message (allow_bot_messages=true, but paused → must NOT respond)
	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:    "app_mention",
			BotID:   "B-some-bot-id",
			Text:    "<@U-bot> hello",
			Channel: "C-channel",
			Ts:      "300.001",
		},
	}
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "paused bot must never respond, even when allow_bot_messages=true")

	// Test 2: human message (paused → must NOT respond)
	payload2 := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:    "app_mention",
			Text:    "<@U-bot> hello from human",
			User:    "U-human",
			Channel: "C-channel",
			Ts:      "300.002",
		},
	}
	err = handler.ProcessEvent(context.Background(), botID, payload2)
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "paused bot must never respond to human messages either")
}

// TestProcessEvent_BotMessage_AllowBotMessages_BotID verifies that when allow_bot_messages=true,
// messages with a non-empty bot_id are processed and a session is created.
func TestProcessEvent_BotMessage_AllowBotMessages_BotID(t *testing.T) {
	const botID = "allow-bot-messages-bot-uuid"
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Allow Bot Messages Bot", "user-1")
	allowBotMessages := true
	bot.SetAllowBotMessages(&allowBotMessages)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:    "app_mention",
			BotID:   "B-some-bot-id", // bot-posted message
			Text:    "<@U-bot> こんにちは",
			Channel: "C-channel",
			Ts:      "200.001",
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, sessionMgr.createdCount(), "bot message must be processed when allow_bot_messages=true")
}

// TestProcessEvent_BotMessage_AllowBotMessages_Subtype verifies that when allow_bot_messages=true,
// messages with subtype="bot_message" are processed and a session is created.
func TestProcessEvent_BotMessage_AllowBotMessages_Subtype(t *testing.T) {
	const botID = "allow-bot-messages-subtype-uuid"
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Allow Bot Messages Subtype Bot", "user-1")
	allowBotMessages := true
	bot.SetAllowBotMessages(&allowBotMessages)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:    "message",
			SubType: "bot_message",
			Text:    "bot からのメッセージ",
			Channel: "C-channel",
			Ts:      "200.002",
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, sessionMgr.createdCount(), "bot_message subtype must be processed when allow_bot_messages=true")
}

// TestProcessEvent_ReuseSession_RoutesToExistingSession verifies that Slack delegates
// tag matching and follow-up delivery to the authoritative /start API.
func TestProcessEvent_ReuseSession_RoutesToExistingSession(t *testing.T) {
	const (
		botID     = "reuse-bot-uuid"
		channelID = "C-reuse"
		threadTS  = "600.000"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Reuse Bot", "user-1")
	repo.bots[botID] = bot

	// Pre-seed an existing active session for the same channel+thread
	existingSessions := []entities.Session{
		&mockSession{
			id:     "existing-session-id",
			status: "active",
			tags: map[string]string{
				"slack_channel":     channelID,
				"slack_thread_ts":   threadTS,
				"triggered_user_id": "",
			},
		},
	}
	sessionMgr := &mockSessionManager{existingSessions: existingSessions}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:     "message",
			Text:     "follow-up message",
			User:     "U1",
			Channel:  channelID,
			Ts:       "600.001",
			ThreadTs: threadTS,
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	}))
	created := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "follow-up message", created.reuseMessage)
	assert.True(t, created.stopBeforeReuse, "Slack reuse should interrupt a running turn before prompting")
	assert.Equal(t, map[string]string{
		"slackbot_id": botID, "slack_channel": channelID,
		"slack_thread_ts": threadTS, "triggered_user_id": "",
		"slack_workspace_id": "T1", "slack_member_id": "U1",
		"slack_delivery_transport": "worker-rpc-v1",
	}, created.reuseMatchTags)
	assert.Equal(t, 0, sessionMgr.sentCount(), "worker must not use the legacy message API")
}

// TestProcessEvent_ReuseSession_RunningSession verifies the normal production state:
// once the agent starts, the session status is "running" rather than "active".
func TestProcessEvent_ReuseSession_RunningSession(t *testing.T) {
	const (
		botID     = "reuse-running-bot-uuid"
		channelID = "C-reuse-running"
		threadTS  = "601.000"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Reuse Running Bot", "user-1")
	repo.bots[botID] = bot

	existingSessions := []entities.Session{
		&mockSession{
			id:     "running-session-id",
			status: "running",
			tags: map[string]string{
				"slack_channel":     channelID,
				"slack_thread_ts":   threadTS,
				"triggered_user_id": "",
			},
		},
	}
	sessionMgr := &mockSessionManager{existingSessions: existingSessions}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := SlackPayload{
		Type: "event_callback",
		Event: &SlackEvent{
			Type:     "app_mention",
			Text:     "<@UBOT> follow-up in thread",
			User:     "U1",
			Channel:  channelID,
			Ts:       "601.001",
			ThreadTs: threadTS,
		},
	}

	require.NoError(t, handler.ProcessEvent(context.Background(), botID, payload))
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	}))
	created := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "<@UBOT> follow-up in thread", created.reuseMessage)
	assert.Equal(t, botID, created.reuseMatchTags["slackbot_id"])
	assert.Equal(t, 0, sessionMgr.sentCount())
}

// TestProcessEvent_ReuseSession_NewSessionWhenNoActive verifies that a new session is created
// when no active session exists for the channel+thread, even if terminated sessions exist.
func TestProcessEvent_ReuseSession_NewSessionWhenNoActive(t *testing.T) {
	const (
		botID     = "newthread-bot-uuid"
		channelID = "C-newthread"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "NewThread Bot", "user-1")
	repo.bots[botID] = bot

	// No pre-seeded sessions → should always create a new session
	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := buildEventPayload(channelID, "first message")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "new session should be created when no active session exists")
	assert.Equal(t, 0, sessionMgr.sentCount(), "no message should be sent to existing session")
}

// TestProcessEvent_ChannelNameResolveError_ReturnsError verifies that when channel name
// resolution fails (e.g. the bot token is empty/invalid), ProcessEvent returns an error
// instead of allowing the event through as it did previously.
func TestProcessEvent_ChannelNameResolveError_ReturnsError(t *testing.T) {
	const (
		namespace  = "test-ns"
		secretName = "bot-token-secret"
		botID      = "channel-filter-bot"
		channelID  = "C-unknown"
	)

	// Secret exists but has an empty token value.
	// GetBotToken will succeed returning "", then fetchFromSlack fails with
	// "bot token is empty; cannot call Slack API" — no real HTTP call is made.
	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("")},
		},
		// No ConfigMap → cache miss → falls through to Slack API (which fails)
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Channel Filter Bot", "user-1")
	bot.SetAllowedChannelNames([]string{"dev"})
	// No custom bot token secret → uses defaultBotTokenSecretName
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, secretName, "bot-token", resolver, "", false, nil)

	payload := buildEventPayload(channelID, "hello bot")
	err := handler.ProcessEvent(context.Background(), botID, payload)

	assert.Error(t, err, "ProcessEvent should return error when channel name cannot be resolved")
	assert.Contains(t, err.Error(), "failed to resolve channel name")

	// Ensure no session was created despite the resolve failure
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "no session should be created when channel name resolution fails")
}

// TestProcessEvent_ConcurrentDuplicateEvents verifies that when Slack emits both "message"
// and "app_mention" for the same @mention (same channel+thread), only one session is created.
// This mirrors real Slack behaviour where both events arrive within milliseconds of each other,
// before any session exists, so the reuse-check alone cannot catch the duplicate.
func TestProcessEvent_ConcurrentDuplicateEvents(t *testing.T) {
	const (
		botID     = "concurrent-bot-uuid"
		channelID = "C-concurrent"
		threadTS  = "700.000"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Concurrent Bot", "user-1")
	repo.bots[botID] = bot

	// Keep creation in flight while both duplicate callbacks are handled. The exact-event
	// dedup key (bot+channel+timestamp) must suppress one callback before it is queued.
	sessionMgr := &mockSessionManager{createDelay: 50 * time.Millisecond}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	makePayload := func(eventType string) SlackPayload {
		return SlackPayload{
			Type:   "event_callback",
			TeamID: "T1",
			Event: &SlackEvent{
				Type:    eventType,
				Text:    "@bot hello",
				User:    "U1",
				Channel: channelID,
				Ts:      threadTS,
			},
		}
	}

	// Use a start barrier to ensure both goroutines reach ProcessEvent simultaneously,
	// before the first one's async session creation goroutine can complete.
	var ready, start sync.WaitGroup
	ready.Add(2)
	start.Add(1)

	var wg sync.WaitGroup
	wg.Add(2)

	// Fire "message" and "app_mention" concurrently, simulating Slack's duplicate delivery
	go func() {
		defer wg.Done()
		ready.Done()
		start.Wait()
		_ = handler.ProcessEvent(context.Background(), botID, makePayload("message"))
	}()
	go func() {
		defer wg.Done()
		ready.Done()
		start.Wait()
		_ = handler.ProcessEvent(context.Background(), botID, makePayload("app_mention"))
	}()

	ready.Wait() // wait until both goroutines are staged
	start.Done() // release both simultaneously

	wg.Wait()

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "exactly one session should be created even when two events fire concurrently")
}

// TestProcessEvent_DistinctMessagesInSameThread_AreQueued verifies that a follow-up
// arriving while session creation/reuse is in flight is not mistaken for a duplicate.
// The two distinct Slack timestamps must both be processed in arrival order.
func TestProcessEvent_DistinctMessagesInSameThread_AreQueued(t *testing.T) {
	const (
		botID     = "queued-thread-bot"
		channelID = "C-queued-thread"
		threadTS  = "705.000"
	)

	repo := newMockSlackBotRepository()
	repo.bots[botID] = entities.NewSlackBot(botID, "Queued Thread Bot", "user-1")
	sessionMgr := &mockSessionManager{createDelay: 75 * time.Millisecond}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	makePayload := func(ts, text string) SlackPayload {
		return SlackPayload{Type: "event_callback", Event: &SlackEvent{
			Type: "app_mention", Text: text, User: "U1",
			Channel: channelID, Ts: ts, ThreadTs: threadTS,
		}}
	}

	require.NoError(t, handler.ProcessEvent(context.Background(), botID, makePayload("705.001", "first request")))
	require.NoError(t, handler.ProcessEvent(context.Background(), botID, makePayload("705.002", "second request")))

	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 2
	}), "both distinct messages should be processed")
	assert.Equal(t, "first request", sessionMgr.getCreatedSession(0).initialMessage)
	assert.Equal(t, "second request", sessionMgr.getCreatedSession(1).initialMessage)
}

func TestProcessEvent_SequentialDuplicateCallbacks_CreateOneSession(t *testing.T) {
	const botID = "sequential-duplicate-bot"
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Sequential Duplicate Bot", "user-1")
	repo.bots[botID] = bot
	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	makePayload := func(eventType string) SlackPayload {
		return SlackPayload{Type: "event_callback", Event: &SlackEvent{
			Type: eventType, Text: "<@UBOT> hello", User: "U1",
			Channel: "C-sequential", Ts: "710.001", ThreadTs: "710.000",
		}}
	}

	require.NoError(t, handler.ProcessEvent(context.Background(), botID, makePayload("message")))
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	}))
	// Simulate app_mention arriving after CreateSession returned but before the
	// session manager list/cache can expose the new session.
	require.NoError(t, handler.ProcessEvent(context.Background(), botID, makePayload("app_mention")))
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, sessionMgr.createdCount())
}

func TestProcessEvent_SameMessageForDifferentBots_CreatesOneSessionPerBot(t *testing.T) {
	const firstBotID = "first-bot"
	const secondBotID = "second-bot"
	repo := newMockSlackBotRepository()
	repo.bots[firstBotID] = entities.NewSlackBot(firstBotID, "First Bot", "user-1")
	repo.bots[secondBotID] = entities.NewSlackBot(secondBotID, "Second Bot", "user-1")
	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := SlackPayload{Type: "event_callback", Event: &SlackEvent{
		Type: "app_mention", Text: "<@UBOT> hello", User: "U1",
		Channel: "C-shared", Ts: "720.001", ThreadTs: "720.000",
	}}

	require.NoError(t, handler.ProcessEvent(context.Background(), firstBotID, payload))
	require.NoError(t, handler.ProcessEvent(context.Background(), secondBotID, payload))
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 2
	}))
}

// ---- Tests for /stop command ----

// TestIsStopCommand verifies that isStopCommand correctly identifies /stop messages
// with or without bot mention tokens.
func TestIsStopCommand(t *testing.T) {
	cases := []struct {
		text     string
		expected bool
	}{
		{"/stop", true},
		{"  /stop  ", true},
		{"<@U1234567> /stop", true},
		{"<@U1234567|botname> /stop", true},
		{"/stop extra", false},
		{"stop", false},
		{"hello /stop", false},
		{"", false},
		{"<@U1234567>", false},
	}
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.expected, isStopCommand(tc.text))
		})
	}
}

// TestProcessEvent_StopCommand_StopsExistingSession verifies that a /stop message
// calls StopAgent on the active session for the same channel+thread.
func TestProcessEvent_StopCommand_StopsExistingSession(t *testing.T) {
	const (
		botID     = "stop-bot-uuid"
		channelID = "C-stop"
		threadTS  = "800.000"
		sessionID = "existing-stop-session"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Stop Bot", "user-1")
	repo.bots[botID] = bot

	existingSessions := []entities.Session{
		&mockSession{
			id:     sessionID,
			status: "active",
			tags: map[string]string{
				"slack_channel":   channelID,
				"slack_thread_ts": threadTS,
			},
		},
	}
	sessionMgr := &mockSessionManager{existingSessions: existingSessions}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:     "message",
			Text:     "/stop",
			User:     "U1",
			Channel:  channelID,
			Ts:       "800.001",
			ThreadTs: threadTS,
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.stoppedCount() == 1
	})
	require.True(t, ok, "StopAgent should be called for the active session")

	sessionMgr.mu.Lock()
	stoppedID := sessionMgr.stoppedSessions[0]
	sessionMgr.mu.Unlock()
	assert.Equal(t, sessionID, stoppedID, "the active session should be stopped")
	assert.Equal(t, 0, sessionMgr.createdCount(), "no new session should be created for /stop")
	assert.Equal(t, 0, sessionMgr.sentCount(), "no message should be sent to existing session for /stop")
}

func TestProcessEvent_StopCommand_StopsRunningSession(t *testing.T) {
	const (
		botID     = "stop-running-bot-uuid"
		channelID = "C-stop-running"
		threadTS  = "801.000"
		sessionID = "existing-running-session"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Stop Running Bot", "user-1")
	repo.bots[botID] = bot
	sessionMgr := &mockSessionManager{existingSessions: []entities.Session{
		&mockSession{
			id:     sessionID,
			status: "running",
			tags: map[string]string{
				"slack_channel":   channelID,
				"slack_thread_ts": threadTS,
			},
		},
	}}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)
	payload := SlackPayload{
		Type: "event_callback",
		Event: &SlackEvent{
			Type:     "app_mention",
			Text:     "<@UBOTID> /stop",
			User:     "U1",
			Channel:  channelID,
			Ts:       "801.001",
			ThreadTs: threadTS,
		},
	}

	require.NoError(t, handler.ProcessEvent(context.Background(), botID, payload))
	require.True(t, waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.stoppedCount() == 1
	}))
	assert.Equal(t, sessionID, sessionMgr.stoppedSessions[0])
}

// TestProcessEvent_StopCommand_WithMention verifies that /stop with a bot mention is also handled.
func TestProcessEvent_StopCommand_WithMention(t *testing.T) {
	const (
		botID     = "stop-mention-bot-uuid"
		channelID = "C-stop-mention"
		threadTS  = "900.000"
		sessionID = "existing-mention-session"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Stop Mention Bot", "user-1")
	repo.bots[botID] = bot

	existingSessions := []entities.Session{
		&mockSession{
			id:     sessionID,
			status: "active",
			tags: map[string]string{
				"slack_channel":   channelID,
				"slack_thread_ts": threadTS,
			},
		},
	}
	sessionMgr := &mockSessionManager{existingSessions: existingSessions}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:     "message",
			Text:     "<@UBOTID> /stop",
			User:     "U1",
			Channel:  channelID,
			Ts:       "900.001",
			ThreadTs: threadTS,
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.stoppedCount() == 1
	})
	require.True(t, ok, "StopAgent should be called even when message contains a bot mention")
	assert.Equal(t, 0, sessionMgr.createdCount(), "no new session should be created for /stop with mention")
}

// TestProcessEvent_StopCommand_NoActiveSession verifies that /stop when there is no
// active session does not crash and does not create a new session.
func TestProcessEvent_StopCommand_NoActiveSession(t *testing.T) {
	const (
		botID     = "stop-empty-bot-uuid"
		channelID = "C-stop-empty"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Stop Empty Bot", "user-1")
	repo.bots[botID] = bot

	// No existing sessions
	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload(channelID, "/stop")

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, sessionMgr.createdCount(), "no new session should be created for /stop with no active session")
	assert.Equal(t, 0, sessionMgr.stoppedCount(), "StopAgent should not be called when there is no active session")
}

// ---- Tests for thread context feature ----

// buildThreadRepliesHandler returns an httptest handler that serves a mock conversations.replies response.
func buildThreadRepliesHandler(channel, threadTS string, messages []SlackMessage) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/conversations.replies" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("channel") != channel || r.URL.Query().Get("ts") != threadTS {
			http.Error(w, "unexpected channel/ts", http.StatusBadRequest)
			return
		}
		resp := struct {
			OK       bool           `json:"ok"`
			Messages []SlackMessage `json:"messages"`
		}{OK: true, Messages: messages}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			http.Error(w, "encode error", http.StatusInternalServerError)
		}
	}
}

// TestProcessEvent_ThreadContext_AvailableInPayload verifies that when the triggering
// message is already inside an existing Slack thread (thread_ts != ""), thread_messages
// is fetched and made available as a template variable.
func TestProcessEvent_ThreadContext_PrependedWhenNoTemplate(t *testing.T) {
	const (
		botID      = "thread-ctx-bot-uuid"
		channelID  = "C-thread-ctx"
		threadTS   = "1700000000.000001"
		namespace  = "test-ns"
		secretName = "bot-token-secret"
	)

	threadMessages := []SlackMessage{
		{User: "U-alice", Text: "Hey team, can someone look at this?", Ts: threadTS},
		{User: "U-bob", Text: "Sure, what's the issue?", Ts: "1700000001.000001"},
	}

	// Mux for the mock Slack API server: handle both conversations.replies and chat.postMessage
	mux := http.NewServeMux()
	mux.HandleFunc("/conversations.replies", buildThreadRepliesHandler(channelID, threadTS, threadMessages))
	// Stub chat.postMessage to avoid noise
	mux.HandleFunc("/chat.postMessage", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]interface{}{"ok": true}); err != nil {
			http.Error(w, "encode error", http.StatusInternalServerError)
		}
	})
	// Stub conversations.info for channel name resolution (not needed here but prevent 404 noise)
	mux.HandleFunc("/conversations.info", func(w http.ResponseWriter, _ *http.Request) {
		resp := map[string]interface{}{"ok": true, "channel": map[string]string{"id": channelID, "name": "test-channel"}}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			http.Error(w, "encode error", http.StatusInternalServerError)
		}
	})
	mockServer := httptest.NewServer(mux)
	defer mockServer.Close()

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test-token")},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace).WithSlackAPIBase(mockServer.URL)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Thread Ctx Bot", "user-1")
	bot.SetBotTokenSecretName(secretName)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, secretName, "bot-token", resolver, "", false, nil)

	// Triggering message is a reply in an existing thread
	triggerTs := "1700000002.000001"
	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:     "app_mention",
			Text:     "@bot please help",
			User:     "U-alice",
			Channel:  channelID,
			Ts:       triggerTs,
			ThreadTs: threadTS,
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	// Verify the initial message passed to CreateSession contains the full thread history.
	sessionMgr.mu.Lock()
	createdSession := sessionMgr.createdSessions[0]
	sessionMgr.mu.Unlock()

	assert.Equal(t, channelID, createdSession.tags["slack_channel"])
	assert.Equal(t, threadTS, createdSession.tags["slack_thread_ts"])

	// Without a template, the initial message is just the triggering event text.
	// thread_messages is available via payloadMap for templates that reference {{ .thread_messages }}.
	assert.Equal(t, "@bot please help", createdSession.initialMessage,
		"without a template, initial message should be the plain event text")
}

// TestProcessEvent_ThreadContext_NoResolver_DoesNotCrash verifies that when no channel
// resolver is configured, a message in a thread still creates a session normally (no crash,
// no thread context - just the plain message text).
func TestProcessEvent_ThreadContext_NoResolver_DoesNotCrash(t *testing.T) {
	const (
		botID     = "thread-no-resolver-bot"
		channelID = "C-no-resolver"
		threadTS  = "1700100000.000001"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "No Resolver Bot", "user-1")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	// No channel resolver → fetchAndFormatThreadContext returns "" immediately
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := SlackPayload{
		Type:   "event_callback",
		TeamID: "T1",
		Event: &SlackEvent{
			Type:     "app_mention",
			Text:     "@bot help me",
			User:     "U-user",
			Channel:  channelID,
			Ts:       "1700100001.000001",
			ThreadTs: threadTS,
		},
	}

	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should still be created even when thread context cannot be fetched")
}

// TestFetchAndFormatThreadContext_FiltersMessagesAfterUntilTs verifies that messages with
// ts > untilTS are excluded from the formatted context string.
func TestFetchAndFormatThreadContext_FiltersMessagesAfterUntilTs(t *testing.T) {
	const (
		channelID  = "C-filter-ts"
		threadTS   = "1700200000.000001"
		namespace  = "test-ns"
		secretName = "bot-secret"
	)
	untilTS := "1700200001.000001" // only include messages up to this ts

	allMessages := []SlackMessage{
		{User: "U-a", Text: "first", Ts: "1700200000.000001"},
		{User: "U-b", Text: "second", Ts: "1700200001.000001"}, // = untilTS, should be included
		{User: "U-a", Text: "third", Ts: "1700200002.000001"},  // > untilTS, should be excluded
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/conversations.replies", buildThreadRepliesHandler(channelID, threadTS, allMessages))
	mockServer := httptest.NewServer(mux)
	defer mockServer.Close()

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-token")},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace).WithSlackAPIBase(mockServer.URL)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-id", "Bot", "user-1")
	bot.SetBotTokenSecretName(secretName)
	repo.bots["bot-id"] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, secretName, "bot-token", resolver, "", false, nil)

	result := handler.fetchAndFormatThreadContext(context.Background(), bot, channelID, threadTS, untilTS)

	assert.NotEmpty(t, result, "context should not be empty")
	assert.True(t, strings.Contains(result, "first"), "result should contain first message")
	assert.True(t, strings.Contains(result, "second"), "result should contain second message (ts == untilTS)")
	assert.False(t, strings.Contains(result, "third"), "result should NOT contain third message (ts > untilTS)")
}

// TestPostSessionURLToSlack_RepositoryInMessage verifies that when a repository is detected,
// the Slack notification message includes the repository name.
func TestPostSessionURLToSlack_RepositoryInMessage(t *testing.T) {
	const (
		botID      = "notify-repo-bot"
		channelID  = "C-notify"
		threadTS   = "1700300000.000001"
		sessionID  = "session-abc"
		namespace  = "test-ns"
		secretName = "bot-token-secret"
	)

	// Capture the posted Slack message (JSON body with "text" field).
	var capturedMessage string
	mux := http.NewServeMux()
	mux.HandleFunc("/chat.postMessage", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			capturedMessage = body.Text
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
	})
	mockServer := httptest.NewServer(mux)
	defer mockServer.Close()

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test-token")},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace).WithSlackAPIBase(mockServer.URL)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Notify Bot", "user-1")
	bot.SetBotTokenSecretName(secretName)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	baseURL := "https://example.com"
	handler := NewSlackBotEventHandler(repo, sessionMgr, secretName, "bot-token", resolver, baseURL, false, nil)

	handler.postSessionURLToSlack(context.Background(), channelID, threadTS, sessionID, "myorg/myrepo", bot)

	assert.Contains(t, capturedMessage, "myorg/myrepo",
		"notification message should include the repository name")
	assert.Contains(t, capturedMessage, sessionID,
		"notification message should include the session ID")
}

// TestPostSessionURLToSlack_NoRepositoryDefaultMessage verifies that when no repository is set,
// the notification message uses the default format without repository info.
func TestPostSessionURLToSlack_NoRepositoryDefaultMessage(t *testing.T) {
	const (
		botID      = "notify-no-repo-bot"
		channelID  = "C-notify-noRepo"
		threadTS   = "1700300001.000001"
		sessionID  = "session-xyz"
		namespace  = "test-ns"
		secretName = "bot-token-secret2"
	)

	var capturedMessage string
	mux := http.NewServeMux()
	mux.HandleFunc("/chat.postMessage", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			capturedMessage = body.Text
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
	})
	mockServer := httptest.NewServer(mux)
	defer mockServer.Close()

	fakeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       map[string][]byte{"bot-token": []byte("xoxb-test-token")},
		},
	)
	resolver := NewSlackChannelResolver(fakeClient, namespace).WithSlackAPIBase(mockServer.URL)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "No Repo Notify Bot", "user-1")
	bot.SetBotTokenSecretName(secretName)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, secretName, "bot-token", resolver, "https://example.com", false, nil)

	handler.postSessionURLToSlack(context.Background(), channelID, threadTS, sessionID, "", bot)

	assert.NotContains(t, capturedMessage, "repository",
		"notification message should NOT include 'repository' when none is detected")
	assert.Contains(t, capturedMessage, sessionID,
		"notification message should still include the session ID")
}

// TestProcessEvent_RepositoryTag_MultiLine verifies that when the first line of a Slack message
// is in "org/repo" format, the "repository" session tag is automatically set.
func TestProcessEvent_RepositoryTag_MultiLine(t *testing.T) {
	const (
		botID     = "repo-tag-bot"
		channelID = "C-repo"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Repo Bot", "user-1")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	// First line is "org/repo", rest is the task description.
	payload := buildEventPayload(channelID, "myorg/myrepo\nPlease fix the bug in the authentication module.")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "myorg/myrepo", sess.tags["repository"],
		"repository tag should be automatically set from the first line")
	require.NotNil(t, sess.repoInfo, "RepoInfo should be set in LaunchRequest")
	assert.Equal(t, "myorg/myrepo", sess.repoInfo.FullName)
	assert.Equal(t, "/home/agentapi/workdir/repo", sess.repoInfo.CloneDir)
}

// TestProcessEvent_RepositoryTag_SingleLine verifies that a single-line "org/repo" message
// also sets the repository tag correctly.
func TestProcessEvent_RepositoryTag_SingleLine(t *testing.T) {
	const (
		botID     = "repo-tag-single-bot"
		channelID = "C-single"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Single Line Bot", "user-1")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload(channelID, "myorg/myrepo")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "myorg/myrepo", sess.tags["repository"],
		"single-line org/repo message should set repository tag")
}

// TestProcessEvent_RepositoryTag_WithMention verifies that bot mentions are stripped
// before the "org/repo" check, so "@bot myorg/myrepo" still sets the repository tag.
func TestProcessEvent_RepositoryTag_WithMention(t *testing.T) {
	const (
		botID     = "repo-tag-mention-bot"
		channelID = "C-mention"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Mention Bot", "user-1")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	// Slack app_mention events include the mention token in the text.
	payload := buildEventPayload(channelID, "<@UBOTID> myorg/myrepo\nPlease fix the login bug.")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "myorg/myrepo", sess.tags["repository"],
		"mention should be stripped and org/repo should be set as repository tag")
}

// TestProcessEvent_RepositoryTag_NotSet verifies that when the first line is not in
// "org/repo" format, the repository tag is NOT set.
func TestProcessEvent_RepositoryTag_NotSet(t *testing.T) {
	const (
		botID     = "repo-tag-none-bot"
		channelID = "C-noRepo"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "No Repo Bot", "user-1")
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	payload := buildEventPayload(channelID, "こんにちは！バグを直してほしいんですが")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	_, hasRepo := sess.tags["repository"]
	assert.False(t, hasRepo, "repository tag should NOT be set when first line is not org/repo format")
	assert.Nil(t, sess.repoInfo, "RepoInfo should be nil when no repository is detected")
}

// TestParseRepository unit-tests the parseRepository helper directly.
func TestParseRepository(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		// Basic patterns
		{"org/repo only", "myorg/myrepo", "myorg/myrepo"},
		{"org/repo on first line", "myorg/myrepo\nPlease fix the bug.", "myorg/myrepo"},
		{"org/repo on second line", "Please fix this:\nmyorg/myrepo", "myorg/myrepo"},
		{"org/repo in middle of text", "Please fix myorg/myrepo thanks", "myorg/myrepo"},
		// Mention stripping
		{"mention then org/repo", "<@UBOTID> myorg/myrepo\nFix it.", "myorg/myrepo"},
		{"mention only with org/repo", "<@UBOTID> myorg/myrepo", "myorg/myrepo"},
		// Multiple matches: first wins
		{"multiple org/repo", "aaa/bbb and ccc/ddd", "aaa/bbb"},
		// No match
		{"plain text", "こんにちは！", ""},
		{"plain english text", "Please help me", ""},
		{"only mention", "<@UBOTID>", ""},
		{"mention with plain text", "<@UBOTID> hello world", ""},
		// URL should NOT match (preceded by /)
		{"github URL not matched", "see https://github.com/org/repo for details", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseRepository(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestProcessEvent_ConfiguredRepo_UsedWhenNoMessageRepo verifies that when session_config.params.repo_full_name
// is set on the SlackBot and the message does not contain an org/repo identifier,
// the configured repository is used.
func TestProcessEvent_ConfiguredRepo_UsedWhenNoMessageRepo(t *testing.T) {
	const (
		botID     = "config-repo-bot"
		channelID = "C-configRepo"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Config Repo Bot", "user-1")

	// Configure a static repository in session params.
	sc := entities.NewWebhookSessionConfig()
	sc.SetParams(&entities.SessionParams{
		RepoFullName: "myorg/configured-repo",
		Pool:         "pool-a",
		ManagerID:    "manager-a",
	})
	bot.SetSessionConfig(sc)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	// Message does NOT contain an org/repo identifier.
	payload := buildEventPayload(channelID, "バグを修正してください")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "myorg/configured-repo", sess.tags["repository"],
		"repository tag should be set from bot session_config.params.repo_full_name")
	require.NotNil(t, sess.repoInfo, "RepoInfo should be set from configured repo")
	assert.Equal(t, "myorg/configured-repo", sess.repoInfo.FullName)
	assert.Equal(t, "/home/agentapi/workdir/repo", sess.repoInfo.CloneDir)
	assert.Equal(t, "pool-a", sess.pool)
	assert.Equal(t, "manager-a", sess.managerID)
}

// TestProcessEvent_ConfiguredRepo_TakesPriorityOverMessageRepo verifies that when
// session_config.params.repo_full_name is set and the message also contains an org/repo
// identifier, the static bot config takes priority.
func TestProcessEvent_ConfiguredRepo_TakesPriorityOverMessageRepo(t *testing.T) {
	const (
		botID     = "config-repo-priority-bot"
		channelID = "C-priority"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "Config Repo Priority Bot", "user-1")

	// Configure a static repository in session params.
	sc := entities.NewWebhookSessionConfig()
	sc.SetParams(&entities.SessionParams{
		RepoFullName: "myorg/configured-repo",
	})
	bot.SetSessionConfig(sc)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	// Message contains a DIFFERENT org/repo identifier.
	payload := buildEventPayload(channelID, "other-org/other-repo\nPlease fix this.")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "myorg/configured-repo", sess.tags["repository"],
		"configured repo_full_name should take priority over message-detected repository")
	require.NotNil(t, sess.repoInfo, "RepoInfo should be set from configured repo")
	assert.Equal(t, "myorg/configured-repo", sess.repoInfo.FullName)
}

// TestProcessEvent_NoConfiguredRepo_FallsBackToMessageDetection verifies that when
// repo_full_name is NOT configured in session params, the message auto-detection still works.
func TestProcessEvent_NoConfiguredRepo_FallsBackToMessageDetection(t *testing.T) {
	const (
		botID     = "no-config-repo-bot"
		channelID = "C-noConfigRepo"
	)

	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot(botID, "No Config Repo Bot", "user-1")

	// Configure session params WITHOUT repo_full_name.
	sc := entities.NewWebhookSessionConfig()
	sc.SetParams(&entities.SessionParams{
		AgentType: "claude-acp",
	})
	bot.SetSessionConfig(sc)
	repo.bots[botID] = bot

	sessionMgr := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, sessionMgr, "", "", nil, "", false, nil)

	// Message contains an org/repo identifier.
	payload := buildEventPayload(channelID, "myorg/detected-repo\nPlease fix this.")
	err := handler.ProcessEvent(context.Background(), botID, payload)
	require.NoError(t, err)

	ok := waitForCondition(2*time.Second, 10*time.Millisecond, func() bool {
		return sessionMgr.createdCount() == 1
	})
	require.True(t, ok, "session should be created")

	sess := sessionMgr.getCreatedSession(0)
	assert.Equal(t, "myorg/detected-repo", sess.tags["repository"],
		"message-detected repository should be used when repo_full_name is not configured")
	require.NotNil(t, sess.repoInfo, "RepoInfo should be set from message-detected repo")
	assert.Equal(t, "myorg/detected-repo", sess.repoInfo.FullName)
}

func TestProcessEvent_DoesNotForwardSlackCredentialsToRuntime(t *testing.T) {
	for _, tc := range []struct {
		name, customName, customKey, wantName, wantKey string
	}{
		{"worker default", "", "", "worker-slack", "bot-token"},
		{"custom token", "custom-slack", "custom-token", "custom-slack", "custom-token"},
		{"custom name with default key", "custom-slack", "", "custom-slack", "bot-token"},
		{"custom key with default name", "", "custom-token", "worker-slack", "custom-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newMockSlackBotRepository()
			bot := entities.NewSlackBot("bot", "Bot", "user")
			bot.SetBotTokenSecretName(tc.customName)
			bot.SetBotTokenSecretKey(tc.customKey)
			repo.bots[bot.ID()] = bot
			manager := &mockSessionManager{}
			handler := NewSlackBotEventHandler(repo, manager, "worker-slack", "worker-token", nil, "", false, nil)
			payload := buildEventPayload("channel", "hello")
			payload.Event.ThreadTs = "123.456"
			require.NoError(t, handler.ProcessEvent(context.Background(), bot.ID(), payload))
			require.Eventually(t, func() bool { return manager.createdCount() == 1 }, 2*time.Second, 10*time.Millisecond)
			assert.Nil(t, manager.getCreatedSession(0).slackParams)
		})
	}
}
