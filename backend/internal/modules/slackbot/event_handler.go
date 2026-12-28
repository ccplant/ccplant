package slackbot

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/core/configrender"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/slackidentity"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

const (
	// slackBotDefaultID is the special ID for the server-configured default SlackBot
	slackBotDefaultID = "default"
	// slackEventDedupTTL covers delayed duplicate Events API deliveries and informer lag.
	slackEventDedupTTL    = time.Minute
	slackAttachActionTTL  = 10 * time.Minute
	slackAttachActionID   = "ccplant_attach_session"
	slackAttachButtonText = "新しいスレッドで接続"
)

// slackMentionRe matches Slack user/bot mention tokens of the form <@UXXXXXXXX>.
var slackMentionRe = regexp.MustCompile(`<@[A-Z0-9]+>`)

// repoRe matches a GitHub-style "org/repo" identifier (letters, digits, hyphens, underscores, dots).
// It uses word-boundary-like anchors to avoid matching partial URLs (e.g. "https://github.com/org/repo").
var repoRe = regexp.MustCompile(`(?:^|[\s,])([A-Za-z0-9_.\-]+/[A-Za-z0-9_.\-]+)(?:$|[\s,])`)

// SlackBotEventHandler handles incoming Slack events (via Socket Mode) and manages sessions
type SlackBotEventHandler struct {
	repo            repositories.SlackBotRepository
	sessionManager  repositories.SessionManager
	launcher        *sessionuc.LaunchUseCase
	channelResolver SlackEventClient
	relay           SessionRelay
	deliveryOutbox  DeliveryOutbox
	settingsRepo    repositories.SettingsRepository
	homeControl     SlackHomeControl
	// Default SlackBot configuration (from server startup config)
	defaultBotTokenSecretName string
	defaultBotTokenSecretKey  string
	// baseURL is used to construct session URLs posted back to Slack threads.
	// If empty, NOTIFICATION_BASE_URL env var is checked as a fallback.
	baseURL string
	// dryRun disables actual session creation and Slack posts; actions are only logged.
	// Enabled via AGENTAPI_SLACK_DRY_RUN environment variable.
	dryRun bool
	// assumeActive is used only by the offline simulator. It bypasses the paused
	// admission guard without changing the stored bot status or starting a Socket
	// Mode worker, so the rest of the production event path can be tested offline.
	assumeActive bool
	// synchronous runs deferred session work inline. Production leaves this false;
	// the simulator enables it so it can return the exact effects of the shared path.
	synchronous bool
	outcomeMu   sync.Mutex
	outcome     string
	// pendingThreads serializes session creation/reuse requests for each Slack thread.
	// Distinct messages in one thread must be queued rather than discarded while an
	// earlier request is in flight. Exact duplicate callbacks are handled separately by
	// processedEvents using the Slack message timestamp.
	pendingThreadsMu sync.Mutex
	pendingThreads   map[string]*pendingThreadQueue
	// processedEvents tracks recently accepted Slack message timestamps.
	processedEvents sync.Map
	// attachActions prevents a repeated or concurrent click on one picker action
	// from creating more than one Slack root thread. Failed attempts are released
	// immediately so the user can retry; successful attempts expire after a short
	// window so this in-memory guard remains bounded.
	attachActionsMu sync.Mutex
	attachActions   map[string]time.Time
	botCacheMu      sync.Mutex
	botCache        []*entities.SlackBot
	botCacheUntil   time.Time
}

type RelayAssignment struct {
	SessionID, BotID, Channel, ThreadTS, WorkspaceID, MemberID string
	ReplyMemberID                                              string
}

// SessionRelay owns agent-to-Slack delivery outside the agent runtime.
type SessionRelay interface {
	Ensure(ctx context.Context, assignment RelayAssignment, botToken, initialEventID string)
}

// DeliveryOutbox persists both directions before a worker performs an external
// side effect. Enqueue methods are idempotent for their key.
type DeliveryOutbox interface {
	EnqueueAgentDelivery(context.Context, RelayAssignment, string, string) (string, error)
	EnqueueSlackDelivery(context.Context, RelayAssignment, string, string, string) (string, error)
}

func (h *SlackBotEventHandler) WithSessionRelay(relay SessionRelay) *SlackBotEventHandler {
	h.relay = relay
	return h
}

func (h *SlackBotEventHandler) WithDeliveryOutbox(outbox DeliveryOutbox) *SlackBotEventHandler {
	h.deliveryOutbox = outbox
	return h
}

// pendingThreadQueue is a small FIFO chain for one Slack thread. Each reservation
// waits for its predecessor channel to close, then closes its own channel when done.
type pendingThreadQueue struct {
	tail chan struct{}
	refs int
}

// NewSlackBotEventHandler creates a new SlackBotEventHandler
func NewSlackBotEventHandler(
	repo repositories.SlackBotRepository,
	sessionManager repositories.SessionManager,
	defaultBotTokenSecretName string,
	defaultBotTokenSecretKey string,
	channelResolver SlackEventClient,
	baseURL string,
	dryRun bool,
	sessionProfileRepo repositories.SessionProfileRepository,
) *SlackBotEventHandler {
	return &SlackBotEventHandler{
		repo:                      repo,
		sessionManager:            sessionManager,
		launcher:                  sessionuc.NewLaunchUseCase(sessionManager).WithSessionProfileRepository(sessionProfileRepo),
		channelResolver:           channelResolver,
		defaultBotTokenSecretName: defaultBotTokenSecretName,
		defaultBotTokenSecretKey:  defaultBotTokenSecretKey,
		baseURL:                   baseURL,
		dryRun:                    dryRun,
		pendingThreads:            make(map[string]*pendingThreadQueue),
		attachActions:             make(map[string]time.Time),
	}
}

// WithSettingsRepository enables personal team-profile opt-in resolution.
func (h *SlackBotEventHandler) WithSettingsRepository(repo repositories.SettingsRepository) *SlackBotEventHandler {
	h.launcher.WithSettingsRepository(repo)
	h.settingsRepo = repo
	h.homeControl = localSlackHomeControl{repo: repo}
	return h
}

type SlackHomePrincipal struct {
	Owner string
}

type SlackHomeControl interface {
	CompleteSlackIdentity(context.Context, string, string, string, string) error
	ResolveSlackHome(context.Context, string, string) (SlackHomePrincipal, error)
}

type SlackSessionAssignment struct {
	BotID, Channel, ThreadTS, WorkspaceID, MemberID string
}

type SlackSessionSummary struct {
	ID, Status, Description string
}

type SlackSessionControl interface {
	ListAttachableSlackSessions(context.Context, SlackSessionAssignment) ([]SlackSessionSummary, error)
	AttachSlackSession(context.Context, string, SlackSessionAssignment) (SlackSessionSummary, error)
}

func (h *SlackBotEventHandler) WithSlackHomeControl(control SlackHomeControl) *SlackBotEventHandler {
	h.homeControl = control
	return h
}

type localSlackHomeControl struct {
	repo repositories.SettingsRepository
}

func (c localSlackHomeControl) CompleteSlackIdentity(ctx context.Context, workspaceID, memberID, eventID, code string) error {
	_, err := slackidentity.Complete(ctx, c.repo, workspaceID, memberID, code)
	return err
}

func (c localSlackHomeControl) ResolveSlackHome(ctx context.Context, workspaceID, memberID string) (SlackHomePrincipal, error) {
	settings, err := resolveSlackHomeSettings(ctx, c.repo, workspaceID, memberID)
	if err != nil {
		return SlackHomePrincipal{}, err
	}
	return SlackHomePrincipal{Owner: settings.Name()}, nil
}

// handleSlackIdentityLink consumes `link CODE` only in an authenticated Slack
// DM. workspace/member come from Slack's event envelope, never from the UI.
func (h *SlackBotEventHandler) handleSlackIdentityLink(ctx context.Context, payload SlackPayload) bool {
	if payload.Event == nil || h.homeControl == nil {
		return false
	}
	text := strings.TrimSpace(slackMentionRe.ReplaceAllString(payload.Event.Text, ""))
	parts := strings.Fields(text)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "link") {
		return false
	}
	dedupKey := "slack-link:" + payload.EventID
	if payload.EventID == "" {
		dedupKey = "slack-link:" + payload.TeamID + ":" + payload.Event.Channel + ":" + payload.Event.Ts
	}
	if _, duplicate := h.processedEvents.LoadOrStore(dedupKey, struct{}{}); duplicate {
		return true
	}
	time.AfterFunc(slackEventDedupTTL, func() { h.processedEvents.Delete(dedupKey) })

	err := h.homeControl.CompleteSlackIdentity(ctx, payload.TeamID, payload.Event.User, payload.EventID, parts[1])
	message := ":white_check_mark: CCPlantアカウントと連携しました。このDMから個人セッションを操作できます。"
	if err != nil {
		// Keep the response intentionally generic so a Slack user cannot probe
		// another CCPlant account or learn whether an identity is already linked.
		message = ":warning: 連携コードを確認できませんでした。CCPlantで新しいコードを発行して、もう一度お試しください。"
	}
	if token, tokenErr := h.getBotToken(ctx, nil); tokenErr == nil {
		h.postErrorToSlack(ctx, payload.Event.Channel, payload.Event.Ts, message, token)
	}
	return true
}

// isSlackDirectMessage accepts Slack's explicit channel_type when present and
// falls back to the stable D-prefixed conversation ID. Some Socket Mode message
// payloads omit channel_type; treating those D conversations as ordinary
// channels makes a valid `link CODE` fall through to the unmatched-bot warning.
func isSlackDirectMessage(event *SlackEvent) bool {
	return event != nil && (event.ChannelType == "im" || strings.HasPrefix(event.Channel, "D"))
}

func (h *SlackBotEventHandler) memberIdentityAllowed(ctx context.Context, bot *entities.SlackBot, workspaceID, memberID string) bool {
	if bot != nil && !bot.PersonalFeaturesEnabled() {
		return true
	}
	if h.settingsRepo == nil {
		// Remote workers defer the authoritative check to /internal/slack-worker.
		return true
	}
	if bot == nil {
		return false
	}
	settings, err := h.settingsRepo.FindByName(settingsaccess.Slack(ctx, bot.UserID()), bot.UserID())
	if err != nil || settings.SlackIdentity() == nil {
		return false
	}
	if isSlackHomeBotID(bot.ID()) && !settings.SlackHomeChannelEnabled() {
		return false
	}
	return slackidentity.ManagedMatches(ctx, h.settingsRepo, settings, workspaceID, memberID)
}

// SlackEventClient is the Slack boundary used after Socket Mode has decoded an event.
// Simulation replaces this boundary while retaining the complete production event path.
type SlackEventClient interface {
	ResolveChannelName(ctx context.Context, channelID, botToken string) (string, error)
	GetBotToken(ctx context.Context, secretName, secretKey string) (string, error)
	FetchThreadReplies(ctx context.Context, channel, threadTS, botToken string) ([]SlackMessage, error)
	PostMessage(ctx context.Context, channel, threadTS, message, botToken string) error
	PostMessageBlocks(ctx context.Context, channel, threadTS, fallback string, blocks []SlackMessageBlock, botToken string) error
	PostEphemeral(ctx context.Context, channel, memberID, threadTS, message, botToken string) error
}

// SlackMessageBlock is the small Block Kit subset used by the session picker.
// Keeping it local makes the Slack transport replaceable in simulations and tests.
type SlackMessageBlock struct {
	Type      string               `json:"type"`
	Text      *SlackBlockText      `json:"text,omitempty"`
	Accessory *SlackBlockAccessory `json:"accessory,omitempty"`
}

type SlackBlockText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type SlackBlockAccessory struct {
	Type     string          `json:"type"`
	Text     *SlackBlockText `json:"text"`
	ActionID string          `json:"action_id"`
	Value    string          `json:"value"`
	Style    string          `json:"style,omitempty"`
}

type slackAttachActionValue struct {
	BotID     string `json:"bot_id"`
	SessionID string `json:"session_id"`
	Title     string `json:"title,omitempty"`
}

// SlackBlockInteraction is the authenticated subset of a Socket Mode block action.
type SlackBlockInteraction struct {
	TeamID, ChannelID, UserID, ThreadTS, MessageTS, ActionID, Value string
}

type slackRootMessagePoster interface {
	PostRootMessage(context.Context, string, string, string) (string, error)
}

func (h *SlackBotEventHandler) setOutcome(outcome string) {
	h.outcomeMu.Lock()
	h.outcome = outcome
	h.outcomeMu.Unlock()
}

func (h *SlackBotEventHandler) eventOutcome() string {
	h.outcomeMu.Lock()
	defer h.outcomeMu.Unlock()
	return h.outcome
}

func (h *SlackBotEventHandler) runDeferred(fn func()) {
	if h.synchronous {
		fn()
		return
	}
	go fn()
}

func (h *SlackBotEventHandler) listAllBots(ctx context.Context, repo repositories.SlackBotInternalRepository) ([]*entities.SlackBot, error) {
	now := time.Now()
	h.botCacheMu.Lock()
	defer h.botCacheMu.Unlock()
	if now.Before(h.botCacheUntil) {
		return append([]*entities.SlackBot(nil), h.botCache...), nil
	}
	bots, err := repo.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	h.botCache = append(h.botCache[:0], bots...)
	h.botCacheUntil = now.Add(2 * time.Second)
	return append([]*entities.SlackBot(nil), h.botCache...), nil
}

// reserveThreadTurn appends work to a per-thread FIFO queue. It returns a wait
// function and a release function so callers can reserve ordering before starting
// their asynchronous goroutine without blocking Slack event acknowledgement.
func (h *SlackBotEventHandler) reserveThreadTurn(key string) (wait, release func()) {
	h.pendingThreadsMu.Lock()
	queue := h.pendingThreads[key]
	if queue == nil {
		ready := make(chan struct{})
		close(ready)
		queue = &pendingThreadQueue{tail: ready}
		h.pendingThreads[key] = queue
	}
	predecessor := queue.tail
	done := make(chan struct{})
	queue.tail = done
	queue.refs++
	h.pendingThreadsMu.Unlock()

	wait = func() { <-predecessor }
	release = func() {
		close(done)
		h.pendingThreadsMu.Lock()
		queue.refs--
		if queue.refs == 0 && queue.tail == done {
			delete(h.pendingThreads, key)
		}
		h.pendingThreadsMu.Unlock()
	}
	return wait, release
}

// SlackPayload represents the outer Slack event payload structure
type SlackPayload struct {
	Type      string      `json:"type"`
	Challenge string      `json:"challenge,omitempty"`
	TeamID    string      `json:"team_id,omitempty"`
	EventID   string      `json:"event_id,omitempty"`
	Event     *SlackEvent `json:"event,omitempty"`
}

// SlackEvent represents the inner Slack event
type SlackEvent struct {
	Type        string `json:"type"`
	SubType     string `json:"subtype,omitempty"`
	BotID       string `json:"bot_id,omitempty"`
	Text        string `json:"text"`
	User        string `json:"user"`
	Channel     string `json:"channel"`
	Ts          string `json:"ts"`
	ThreadTs    string `json:"thread_ts,omitempty"`
	ChannelType string `json:"channel_type,omitempty"`
}

// ProcessEvent processes a parsed Slack event received via Socket Mode.
// botID should be the SlackBot entity ID or slackBotDefaultID ("default").
// This method is called by SlackSocketWorker after acknowledging the event to Slack.
func (h *SlackBotEventHandler) ProcessEvent(ctx context.Context, botID string, payload SlackPayload) error {
	return telemetry.LoggedOperationErr(ctx, "slackbot.ProcessEvent", func(operationCtx context.Context) error {
		return h.processEvent(operationCtx, botID, payload, nil)
	}, telemetry.String("slackbot.id", botID), telemetry.String("slack.event_type", payload.Type))
}

// ProcessAttachedThreadEvent admits a channel message without a fresh @mention
// only when its exact Slack thread is already bound to a live session.
func (h *SlackBotEventHandler) ProcessAttachedThreadEvent(ctx context.Context, botID string, payload SlackPayload) (bool, error) {
	return h.processAttachedThreadEvent(ctx, botID, payload)
}

func (h *SlackBotEventHandler) processAttachedThreadEvent(ctx context.Context, incomingBotID string, payload SlackPayload) (bool, error) {
	if payload.Event == nil {
		return false, nil
	}
	// Slack DMs commonly continue as top-level messages rather than thread
	// replies. When there is exactly one live attachment for the authenticated
	// workspace/member/channel, route that message back to the attachment's
	// persisted thread. Channel messages still require an explicit thread_ts.
	if payload.Event.ThreadTs == "" && !isSlackDirectMessage(payload.Event) {
		return false, nil
	}
	filter := entities.SessionFilter{Tags: map[string]string{
		"slack_channel":      payload.Event.Channel,
		"slack_workspace_id": payload.TeamID, "slack_member_id": payload.Event.User, "slack_delivery_transport": "worker-rpc-v1",
	}}
	if payload.Event.ThreadTs != "" {
		filter.Tags["slack_thread_ts"] = payload.Event.ThreadTs
	}
	if payload.Event.User != "" && !isSlackDirectMessage(payload.Event) && entities.IsSharedSlackThread(payload.Event.Channel, payload.Event.ThreadTs) {
		delete(filter.Tags, "slack_member_id")
		filter.SlackReplyMemberID = payload.Event.User
	}
	var sessions []entities.Session
	if reader, ok := h.sessionManager.(interface {
		ListSessionsContext(context.Context, entities.SessionFilter) ([]entities.Session, error)
	}); ok && filter.SlackReplyMemberID != "" {
		var err error
		sessions, err = reader.ListSessionsContext(ctx, filter)
		if err != nil {
			return true, fmt.Errorf("look up Slack thread for reply: %w", err)
		}
	} else {
		sessions = h.sessionManager.ListSessions(filter)
	}
	sessions = liveSlackSessions(sessions)
	if filter.SlackReplyMemberID != "" {
		allowed := sessions[:0]
		for _, session := range sessions {
			owner := session.Tags()["slack_member_id"]
			if owner == filter.SlackReplyMemberID {
				allowed = append(allowed, session)
				continue
			}
			bot, err := h.repo.Get(ctx, session.Tags()["slackbot_id"])
			if owner != "" && err == nil && bot != nil && !bot.PersonalFeaturesEnabled() &&
				bot.IsUserIDAllowed(filter.SlackReplyMemberID) && bot.UserID() == session.UserID() &&
				bot.Scope() == session.Scope() && bot.TeamID() == session.TeamID() {
				allowed = append(allowed, session)
			}
		}
		sessions = allowed
	}
	if incomingBotID != "" && incomingBotID != slackBotDefaultID {
		matching := sessions[:0]
		for _, session := range sessions {
			storedBotID := session.Tags()["slackbot_id"]
			if storedBotID == incomingBotID {
				matching = append(matching, session)
			} else if storedBotID != "" && strings.HasPrefix(incomingBotID, settingsSecretBotKeyPrefix) {
				// Socket Mode uses the credential group key, while sessions store
				// the ID of the registered bot that handled the original message.
				bot, err := h.repo.Get(ctx, storedBotID)
				if err == nil && bot != nil && slackBotCredentialGroupKey(bot) == incomingBotID {
					matching = append(matching, session)
				}
			}
		}
		sessions = matching
	}
	if len(sessions) == 0 {
		return false, nil
	}
	session := sessions[0]
	if len(sessions) != 1 {
		// Older versions could create one session per member. Keep the original
		// live session when every matching session belongs to the same bot.
		for _, candidate := range sessions[1:] {
			if filter.SlackReplyMemberID == "" || candidate.Tags()["slackbot_id"] != session.Tags()["slackbot_id"] {
				log.Printf("[SLACKBOT] Attached conversation resolved ambiguously: channel=%s thread=%s workspace=%s member=%s sessions=%d", payload.Event.Channel, payload.Event.ThreadTs, payload.TeamID, payload.Event.User, len(sessions))
				return true, nil
			}
			if candidate.StartedAt().Before(session.StartedAt()) ||
				(candidate.StartedAt().Equal(session.StartedAt()) && candidate.ID() < session.ID()) {
				session = candidate
			}
		}
	}
	botID := strings.TrimSpace(session.Tags()["slackbot_id"])
	if botID == "" {
		log.Printf("[SLACKBOT] Attached conversation session %s has no slackbot_id; dropping event", session.ID())
		return true, nil
	}
	if payload.Event.ThreadTs == "" {
		storedThread := strings.TrimSpace(session.Tags()["slack_thread_ts"])
		if storedThread == "" {
			log.Printf("[SLACKBOT] Attached DM session %s has no persisted thread; dropping event", session.ID())
			return true, nil
		}
		event := *payload.Event
		event.ThreadTs = storedThread
		payload.Event = &event
	}
	err := telemetry.LoggedOperationErr(ctx, "slackbot.ProcessAttachedThreadEvent", func(operationCtx context.Context) error {
		return h.processEvent(operationCtx, botID, payload, session)
	}, telemetry.String("slackbot.id", botID), telemetry.String("slack.thread_ts", payload.Event.ThreadTs))
	return true, err
}

func (h *SlackBotEventHandler) processEvent(ctx context.Context, botID string, payload SlackPayload, attachedSession entities.Session) error {
	attachedThread := attachedSession != nil
	h.setOutcome(simulationDecisionIgnore)
	log.Printf("[SLACKBOT] ProcessEvent called: botID=%s, type=%s", botID, payload.Type)
	// We only process event_callback type
	if payload.Type != "event_callback" || payload.Event == nil {
		log.Printf("[SLACKBOT] Ignoring non-event payload: id=%s, type=%s", botID, payload.Type)
		return nil
	}

	event := payload.Event
	// The default Socket Mode connection has no registered bot configuration
	// from which to read AllowBotMessages. Drop bot-authored events before DM
	// identity handling or channel discovery; otherwise the "no matching bot"
	// warning is posted back to Slack and can recursively trigger itself.
	if botID == slackBotDefaultID && (event.BotID != "" || event.SubType == "bot_message") {
		log.Printf("[SLACKBOT] Ignoring bot message on default connection: event.bot_id=%s, subtype=%s", event.BotID, event.SubType)
		return nil
	}
	// A durable thread attachment is an explicit routing decision. Resolve it
	// before commands or channel-to-bot discovery so a personal slack-home
	// attachment cannot fall through to the "no matching bot" warning merely
	// because the receiving Socket Mode worker is identified as "default".
	if !attachedThread {
		if handled, attachedErr := h.processAttachedThreadEvent(ctx, botID, payload); handled || attachedErr != nil {
			return attachedErr
		}
	}
	if botID == slackBotDefaultID && event.Type == "message" && isSlackDirectMessage(event) {
		if handled := h.handleSlackIdentityLink(ctx, payload); handled {
			return nil
		}
	}
	threadKey := event.ThreadTs
	if threadKey == "" {
		threadKey = event.Ts
	}

	// Resolve the bot entity (nil for "default" when no registered bot matches)
	var bot *entities.SlackBot
	var err error
	if (botID == slackBotDefaultID && isSlackDirectMessage(event) || isSlackHomeBotID(botID)) && h.homeControl != nil {
		if principal, homeErr := h.homeControl.ResolveSlackHome(ctx, payload.TeamID, event.User); homeErr == nil {
			settings := entities.NewSettings(principal.Owner)
			settings.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: payload.TeamID, MemberID: event.User, Assurance: "dm_verified", VerifiedAt: time.Now()})
			settings.SetSlackHomeChannelEnabled(true)
			resolvedHomeBot := newSlackHomeBot(settings)
			if botID == slackBotDefaultID || botID == resolvedHomeBot.ID() {
				bot = resolvedHomeBot
				botID = bot.ID()
			}
		} else if attachedThread && isSlackHomeBotID(botID) {
			log.Printf("[SLACKBOT] Attached Slack home identity is no longer authorized: botID=%s workspace=%s member=%s", botID, payload.TeamID, event.User)
			return nil
		}
	}
	if bot == nil {
		bot, err = h.resolveSlackBot(ctx, botID, event)
	}
	if err != nil {
		if attachedThread {
			// The exact durable assignment remains sufficient to deliver a
			// follow-up even if its original registered bot was removed. Token
			// lookup for the optional Slack relay remains best-effort below.
			log.Printf("[SLACKBOT] Attached thread bot %s is unavailable; routing directly to the session: %v", botID, err)
			bot = nil
		} else {
			return fmt.Errorf("failed to resolve slackbot: %w", err)
		}
	}
	if bot == nil && strings.HasPrefix(botID, settingsSecretBotKeyPrefix) {
		log.Printf("[SLACKBOT] Shared credential group: no uniquely matching bot for channel=%s, user=%s; dropping event", event.Channel, event.User)
		return nil
	}
	if bot != nil && strings.HasPrefix(botID, settingsSecretBotKeyPrefix) {
		botID = bot.ID()
	}

	// For default ID: try to identify the registered bot by channel name filter.
	// If no matching bot is found, notify the user via Slack and drop the event
	// to avoid creating sessions with empty userID.
	if botID == slackBotDefaultID && bot == nil {
		// Replies overwhelmingly target an already-created session. Resolve its
		// exact bot ID from indexed session tags before doing the expensive default
		// channel-to-bot discovery (which lists bot definitions and may call Slack).
		var resolvedBot *entities.SlackBot
		if event.ThreadTs != "" {
			resolvedBot = h.resolveBotFromReusableSession(ctx, event.Channel, threadKey)
		}
		if resolvedBot != nil {
			log.Printf("[SLACKBOT] Default endpoint: identified bot from reusable session: id=%s, channel=%s, thread=%s", resolvedBot.ID(), event.Channel, threadKey)
		} else {
			resolvedBot, err = h.resolveBotByChannel(ctx, event)
			if err != nil {
				return fmt.Errorf("failed to resolve default slackbot: %w", err)
			}
		}
		if resolvedBot == nil {
			log.Printf("[SLACKBOT] Default endpoint: no matching bot found for channel=%s, dropping event", event.Channel)
			// A DM conversation has no channel name, and an unbound DM is not a
			// configuration error the sender can fix. Drop it silently instead of
			// posting a warning for every incoming DM. Configurations that opt into
			// a specific DM still match its stable D... ID above.
			if isSlackDirectMessage(event) {
				return nil
			}
			if botToken, tokenErr := h.getBotToken(ctx, nil); tokenErr == nil {
				h.postErrorToSlack(ctx, event.Channel, threadKey,
					":warning: このチャンネルに対応する bot が登録されていません。チャンネルの設定を確認してください。",
					botToken)
			}
			return nil
		}
		bot = resolvedBot
		botID = resolvedBot.ID()
		log.Printf("[SLACKBOT] Default endpoint: identified bot by channel filter: id=%s, channel=%s", botID, event.Channel)
	}

	// Hard guardrail: paused bots never respond to production events, regardless of
	// allow_bot_messages or any other setting. The offline simulator can evaluate
	// an active event without changing status or starting a Socket Mode worker.
	// This check must remain first among all bot-level filters.
	if bot != nil && bot.Status() == entities.SlackBotStatusPaused && !h.assumeActive {
		log.Printf("[SLACKBOT] Bot is paused, ignoring all events: id=%s", botID)
		return nil
	}

	// Filter bot messages unless the bot explicitly opts in via AllowBotMessages.
	// By default, messages from bots are ignored to prevent recursive session creation:
	// bot posts "session created" → triggers another event → creates another session → infinite loop.
	// When allow_bot_messages is true on the bot config, this filter is skipped.
	allowBotMessages := bot != nil && bot.AllowBotMessages()
	if !allowBotMessages && (event.BotID != "" || event.SubType == "bot_message") {
		log.Printf("[SLACKBOT] Ignoring bot message: botID=%s, event.bot_id=%s, subtype=%s", botID, event.BotID, event.SubType)
		return nil
	}

	// Apply remaining filters (if this is a registered bot, not default)
	if bot != nil {
		if !attachedThread && !bot.IsEventTypeAllowed(event.Type) {
			log.Printf("[SLACKBOT] Event type not allowed: id=%s, type=%s", botID, event.Type)
			return nil
		}
		// User ID filter: check if the sender's Slack user ID is allowed
		if !bot.IsUserIDAllowed(event.User) {
			log.Printf("[SLACKBOT] User ID not allowed: id=%s, user=%s", botID, event.User)
			return nil
		}
		if !h.memberIdentityAllowed(ctx, bot, payload.TeamID, event.User) {
			log.Printf("[SLACKBOT] Member identity not bound to bot connection: id=%s, workspace=%s, member=%s", botID, payload.TeamID, event.User)
			return nil
		}
		// Channel filter: allow either Slack channel ID or resolved channel name.
		if len(bot.AllowedChannelNames()) > 0 && h.channelResolver != nil {
			allowed, tokenErr := h.isBotAllowedInChannel(ctx, bot, event.Channel)
			if tokenErr != nil {
				log.Printf("[SLACKBOT] Failed to check channel filter: id=%s, channel=%s, err=%v", botID, event.Channel, tokenErr)
				threadTS := event.ThreadTs
				if threadTS == "" {
					threadTS = event.Ts
				}
				if botToken, err := h.getBotToken(ctx, bot); err == nil {
					h.postErrorToSlack(ctx, event.Channel, threadTS,
						":warning: チャンネル情報を取得できませんでした。しばらく待ってから再度お試しください。",
						botToken)
				}
				return fmt.Errorf("failed to resolve channel name for channel %s: %w", event.Channel, tokenErr)
			}
			if !allowed {
				log.Printf("[SLACKBOT] Channel not allowed: id=%s, channel=%s", botID, event.Channel)
				return nil
			}
		}
	}

	// The message and app_mention callbacks generated for one Slack post share
	// channel+ts. Retain this key beyond session creation so a delayed callback
	// cannot create a second session while ListSessions is still stale.
	// The handler is shared by every configured bot in this process. Include the
	// bot ID so two bots receiving the same Slack message do not suppress each
	// other merely because channel and timestamp match.
	eventKey := botID + ":" + event.Channel + ":" + event.Ts
	if _, duplicate := h.processedEvents.LoadOrStore(eventKey, struct{}{}); duplicate {
		log.Printf("[SLACKBOT] Duplicate Slack event ignored: id=%s, channel=%s, ts=%s", botID, event.Channel, event.Ts)
		return nil
	}
	time.AfterFunc(slackEventDedupTTL, func() { h.processedEvents.Delete(eventKey) })

	channel := event.Channel
	log.Printf("[SLACKBOT] Processing event: id=%s, type=%s, channel=%s, thread=%s", botID, event.Type, channel, threadKey)

	// In a DM the recipient is unambiguous, so commands do not need an @mention.
	// Channel messages still require one to avoid treating ordinary conversation
	// (for example a message beginning with "help") as a bot command.
	if (event.ChannelType == "im" || slackMentionRe.MatchString(event.Text)) && h.handleSlackCommand(ctx, payload, bot, botID, threadKey) {
		return nil
	}

	// Handle /stop command: interrupt the running agent in the associated session
	if isStopCommand(event.Text) {
		h.setOutcome(simulationDecisionStop)
		h.handleStopCommand(ctx, channel, threadKey, bot)
		return nil
	}

	// A reply in the personal DM is an explicit thread-routing attempt. If its
	// attached session is no longer live, do not silently reinterpret the reply
	// as a request to create another session. Commands are handled above so the
	// user can still run sessions/attach in this thread to reconnect it.
	if !attachedThread && isSlackHomeBotID(botID) && event.ChannelType == "im" && event.ThreadTs != "" {
		h.setOutcome(simulationDecisionIgnore)
		if botToken, tokenErr := h.getBotToken(ctx, bot); tokenErr == nil {
			h.postErrorToSlack(ctx, channel, threadKey,
				":warning: このスレッドにはアクティブなセッションが接続されていません。`sessions` で一覧を確認し、`attach <session-id>` で接続してください。",
				botToken)
		}
		return nil
	}

	// Fetch thread context if the triggering message is already inside an existing thread.
	// This gives the new session the full conversation history from the root message onward.
	// Best-effort: errors are logged and an empty string is used as fallback.
	var threadMessages string
	if event.ThreadTs != "" {
		threadMessages, _ = telemetry.LoggedOperation(ctx, "slackbot.FetchThreadContext", func(operationCtx context.Context) (string, error) {
			return h.fetchAndFormatThreadContext(operationCtx, bot, channel, event.ThreadTs, event.Ts), nil
		}, telemetry.String("slack.channel", channel), telemetry.String("slack.thread_ts", threadKey))
	}

	// Build payload map for template rendering
	payloadMap := map[string]interface{}{
		"event": map[string]interface{}{
			"type":            event.Type,
			"text":            event.Text,
			"user":            event.User,
			"channel":         event.Channel,
			"ts":              event.Ts,
			"thread_ts":       event.ThreadTs,
			"thread_messages": threadMessages,
		},
		"team_id":         payload.TeamID,
		"thread_messages": threadMessages,
		"bot_id":          botID,
	}

	// Build session tags
	tags := map[string]string{
		"slackbot_id":              botID,
		"slack_channel":            channel,
		"slack_thread_ts":          threadKey,
		"slack_workspace_id":       payload.TeamID,
		"slack_member_id":          event.User,
		"slack_delivery_transport": "worker-rpc-v1",
	}

	// Auto-detect "org/repo" identifier from the message text.
	// Slack mentions (<@UXXXXXXXX>) are stripped before matching.
	// The result is used directly to populate RepoInfo in the LaunchRequest;
	// the tag is set only as informational metadata.
	detectedRepo := parseRepository(event.Text)
	// A message cannot select a repository for a persisted automation.
	if bot != nil && bot.Revision() != "" {
		detectedRepo = ""
	}

	// Determine the effective repository for this session.
	// Priority: session_config.params.repo_full_name (static bot config) > message auto-detection.
	// A statically configured repo means the bot always operates on that repository,
	// regardless of what is mentioned in the Slack message.
	configuredRepo := ""
	if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Params() != nil {
		configuredRepo = bot.SessionConfig().Params().RepoFullName
	}
	effectiveRepoForTag := configuredRepo
	if effectiveRepoForTag == "" {
		effectiveRepoForTag = detectedRepo
	}
	if effectiveRepoForTag != "" {
		tags["repository"] = effectiveRepoForTag
	}

	// Apply session config tags if present
	if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Tags() != nil {
		renderedTags, err := configrender.RenderTemplateMap(bot.SessionConfig().Tags(), payloadMap)
		if err != nil {
			log.Printf("[SLACKBOT] Failed to render tags: %v", err)
		} else {
			for k, v := range renderedTags {
				tags[k] = v
			}
		}
	}
	if bot != nil && bot.Revision() != "" {
		if !fixedReferences(SessionReferences(bot)) {
			return fmt.Errorf("invalid SlackBot references")
		}
		tags["slackbot_revision"] = bot.Revision()
	}
	triggeredUserID := strings.TrimSpace(tags["username"])
	tags["triggered_user_id"] = triggeredUserID

	// Build environment variables
	var env map[string]string
	if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Environment() != nil {
		env, err = configrender.RenderTemplateMap(bot.SessionConfig().Environment(), payloadMap)
		if err != nil {
			log.Printf("[SLACKBOT] Failed to render environment: %v", err)
			env = nil
		}
	}

	// Build initial message.
	// Thread history is available as {{ .thread_messages }} in templates, e.g.:
	//   initial_message_template: "{{ .thread_messages }}\n---\n{{ .event.text }}"
	initialMessage := h.buildMessage(bot, payloadMap, event.Text, false)
	if attachedThread {
		session := attachedSession
		memberID := session.Tags()["slack_member_id"]
		reuseMessage := h.buildMessage(bot, payloadMap, event.Text, true)
		h.setOutcome(simulationDecisionCreateOrReuse)
		h.runDeferred(func() {
			bgCtx := context.WithoutCancel(ctx)
			assignment := RelayAssignment{SessionID: session.ID(), BotID: botID, Channel: channel, ThreadTS: threadKey, WorkspaceID: payload.TeamID, MemberID: memberID}
			if h.deliveryOutbox != nil {
				if event.User != memberID {
					assignment.ReplyMemberID = event.User
				}
				if _, err := h.deliveryOutbox.EnqueueAgentDelivery(bgCtx, assignment, reuseMessage, eventKey); err != nil {
					log.Printf("[SLACKBOT] Failed to enqueue attached follow-up for session %s: %v", session.ID(), err)
					h.processedEvents.Delete(eventKey)
					return
				}
				assignment.ReplyMemberID = ""
				if h.relay != nil {
					if botToken, tokenErr := h.getBotToken(bgCtx, bot); tokenErr == nil {
						h.relay.Ensure(bgCtx, assignment, botToken, "")
					}
				}
				log.Printf("[SLACKBOT] Enqueued attached follow-up for session %s", session.ID())
				return
			}
			if err := h.sessionManager.StopAgent(bgCtx, session.ID()); err != nil {
				log.Printf("[SLACKBOT] Failed to stop attached session %s before follow-up: %v", session.ID(), err)
				h.processedEvents.Delete(eventKey)
				return
			}
			if err := h.sessionManager.SendMessage(bgCtx, session.ID(), reuseMessage); err != nil {
				log.Printf("[SLACKBOT] Failed to send follow-up to attached session %s: %v", session.ID(), err)
				h.processedEvents.Delete(eventKey)
				return
			}
			if h.relay != nil {
				if botToken, tokenErr := h.getBotToken(bgCtx, bot); tokenErr == nil {
					h.relay.Ensure(bgCtx, assignment, botToken, "")
				}
			}
			log.Printf("[SLACKBOT] Routed unmentioned follow-up to attached session %s", session.ID())
		})
		return nil
	}

	// Only forward an agent type that the SlackBot explicitly configured. Leaving
	// it empty lets the authoritative /start path apply the selected (or default)
	// session profile instead of treating a SlackBot fallback as an override.
	var agentType string
	model := ""
	if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Params() != nil {
		model = bot.SessionConfig().Params().Model
		if bot.SessionConfig().Params().AgentType != "" {
			agentType = bot.SessionConfig().Params().AgentType
		}
	}

	reuseFilter := entities.SessionFilter{
		Tags: map[string]string{
			"slackbot_id":              botID,
			"slack_channel":            channel,
			"slack_thread_ts":          threadKey,
			"triggered_user_id":        triggeredUserID,
			"slack_workspace_id":       payload.TeamID,
			"slack_member_id":          event.User,
			"slack_delivery_transport": "worker-rpc-v1",
		},
	}
	// Determine scope and ownership.
	// ResolveTeams ensures team-level settings are always injected correctly,
	// using the same rule as schedule and webhook trigger sources.
	scope := entities.ScopeUser
	userID := ""
	teamID := ""
	var teams []string
	var maxSessions int
	if bot != nil {
		scope = bot.Scope()
		userID = bot.UserID()
		teamID = bot.TeamID()
		teams = sessionuc.ResolveTeams(scope, teamID, bot.Teams())
		maxSessions = bot.MaxSessions()
	}

	sessionID := uuid.New().String()

	// Serialize distinct requests for the same thread. The first request may still be
	// creating the session when a follow-up arrives, so the follow-up must wait until
	// reuse can resolve authoritatively instead of being discarded as a duplicate.
	pendingKey := botID + ":" + channel + ":" + threadKey + ":" + triggeredUserID
	waitForTurn, releaseTurn := h.reserveThreadTurn(pendingKey)

	// Create session asynchronously so we don't block event processing
	h.setOutcome(simulationDecisionCreateOrReuse)
	h.runDeferred(func() {
		asyncCtx := ctx
		waitForTurn()
		defer releaseTurn()
		bgCtx := context.WithoutCancel(asyncCtx)
		if bot != nil && bot.Revision() != "" {
			current, err := h.repo.Get(bgCtx, bot.ID())
			if err != nil || !current.ValidOwner() || current.ID() != bot.ID() || current.Revision() != bot.Revision() || current.Status() != entities.SlackBotStatusActive && !h.assumeActive {
				return
			}
		}

		if h.dryRun {
			log.Printf("[SLACKBOT] [DRY-RUN] Would create session: id=%s, channel=%s, thread=%s, agentType=%s, scope=%s",
				sessionID, channel, threadKey, agentType, scope)
			if bot.NotifyOnSessionCreated() {
				h.postSessionURLToSlack(bgCtx, channel, threadKey, sessionID, tags["repository"], bot)
			}
			return
		}

		// Build RepoInfo for the session.
		// Use the already-computed effective repo (configuredRepo takes priority, then detectedRepo).
		var repoInfo *entities.RepositoryInfo
		effectiveRepo := configuredRepo
		if effectiveRepo == "" {
			effectiveRepo = detectedRepo
		}
		if effectiveRepo != "" {
			repoInfo = &entities.RepositoryInfo{
				FullName: effectiveRepo,
				CloneDir: "/home/agentapi/workdir/repo",
			}
		}

		var slackSessionProfileID string
		if bot != nil && bot.SessionConfig() != nil {
			slackSessionProfileID = bot.SessionConfig().SessionProfileID()
		}

		var slackSandbox *entities.SandboxParams
		var slackDocker *entities.DockerParams
		var slackAuthProxy *bool
		var slackInitialMessageWaitSecond *int
		var slackCycleMessage, slackSessionTTL string
		var slackCycleMaxCount int
		if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Params() != nil {
			params := bot.SessionConfig().Params()
			slackSandbox = params.Sandbox
			slackDocker = params.Docker
			slackAuthProxy = params.AuthProxy
			slackInitialMessageWaitSecond = params.InitialMessageWaitSecond
			slackCycleMessage = params.CycleMessage
			slackCycleMaxCount = params.CycleMaxCount
			slackSessionTTL = sessionuc.ResolveSessionTTL(params)
		}

		result, err := telemetry.LoggedOperation(bgCtx, "slackbot.LaunchSession", func(launchCtx context.Context) (sessionuc.LaunchResult, error) {
			return h.launcher.Launch(launchCtx, sessionID, sessionuc.LaunchRequest{
				AutonomousLaunch:  true,
				UserID:            userID,
				TriggeredUserID:   triggeredUserID,
				Scope:             scope,
				TeamID:            teamID,
				Teams:             teams,
				Environment:       env,
				Tags:              tags,
				InitialMessage:    initialMessage,
				ReuseSession:      true,
				ReuseMatchTags:    reuseFilter.Tags,
				ReuseMessage:      h.buildMessage(bot, payloadMap, event.Text, true),
				StopBeforeReuse:   true,
				DeferReuseToStart: true,
				MaxSessions:       maxSessions,
				LimitMatchTags:    map[string]string{"slackbot_id": botID},
				AgentType:         agentType,
				Model:             model,
				Pool: func() string {
					if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Params() != nil {
						return bot.SessionConfig().Params().Pool
					}
					return ""
				}(),
				ManagerID: func() string {
					if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Params() != nil {
						return bot.SessionConfig().Params().ManagerID
					}
					return ""
				}(),
				RepoInfo:                 repoInfo,
				Sandbox:                  slackSandbox,
				Docker:                   slackDocker,
				AuthProxy:                slackAuthProxy,
				InitialMessageWaitSecond: slackInitialMessageWaitSecond,
				CycleMessage:             slackCycleMessage,
				CycleMaxCount:            slackCycleMaxCount,
				SessionTTL:               slackSessionTTL,
				SessionProfileID:         slackSessionProfileID,
				WorkspaceSelector: func() *entities.WorkspaceSelector {
					if bot != nil && bot.SessionConfig() != nil {
						return bot.SessionConfig().WorkspaceSelector()
					}
					return nil
				}(),
				CredentialSource: func() string {
					if bot != nil && bot.SessionConfig() != nil && bot.SessionConfig().Params() != nil {
						return bot.SessionConfig().Params().CredentialSource
					}
					return ""
				}(),
				// Slack delivery is owned by the worker relay. No channel or token
				// reference is injected into the agent runtime.
				SlackParams: nil,
			})
		}, telemetry.String("slackbot.id", botID), telemetry.String("slack.channel", channel), telemetry.String("slack.thread_ts", threadKey))
		if err != nil {
			h.setOutcome(simulationDecisionError)
			h.processedEvents.Delete(eventKey)
			log.Printf("[SLACKBOT] Failed to create session: %v", err)
			return
		}
		if result.SessionReused {
			log.Printf("[SLACKBOT] Reused session %s for thread %s", result.SessionID, threadKey)
		} else {
			log.Printf("[SLACKBOT] Created session %s for thread %s", result.SessionID, threadKey)
		}
		if h.relay != nil {
			botToken, tokenErr := h.getBotToken(bgCtx, bot)
			if tokenErr != nil {
				log.Printf("[SLACKBOT] Failed to resolve relay token: %v", tokenErr)
			} else {
				initialEventID := ""
				if !result.SessionReused {
					// The first reply can be written before the bridge accepts an SSE connection.
					initialEventID = "-1"
				}
				h.relay.Ensure(asyncCtx, RelayAssignment{SessionID: result.SessionID, BotID: botID, Channel: channel, ThreadTS: threadKey, WorkspaceID: payload.TeamID, MemberID: event.User}, botToken, initialEventID)
			}
		}
		if !result.SessionReused && bot.NotifyOnSessionCreated() {
			h.postSessionURLToSlack(bgCtx, channel, threadKey, result.SessionID, tags["repository"], bot)
		}
	})

	return nil
}

func slackCommand(text string) (string, []string, bool) {
	fields := strings.Fields(strings.TrimSpace(slackMentionRe.ReplaceAllString(text, "")))
	if len(fields) == 0 {
		return "", nil, false
	}
	command := strings.ToLower(fields[0])
	switch command {
	case "help", "sessions", "attach":
		return command, fields[1:], true
	default:
		return "", nil, false
	}
}

func (h *SlackBotEventHandler) handleSlackCommand(ctx context.Context, payload SlackPayload, bot *entities.SlackBot, botID, threadTS string) bool {
	command, args, ok := slackCommand(payload.Event.Text)
	if !ok {
		return false
	}
	botToken, err := h.getBotToken(ctx, bot)
	if err != nil {
		log.Printf("[SLACKBOT] Failed to resolve bot token for %s command: %v", command, err)
		return true
	}
	assignment := SlackSessionAssignment{
		BotID: botID, Channel: payload.Event.Channel, ThreadTS: threadTS,
		WorkspaceID: payload.TeamID, MemberID: payload.Event.User,
	}
	commandPrefix := "@CCPlant "
	if payload.Event.ChannelType == "im" {
		commandPrefix = ""
	}
	post := func(message string) {
		if h.dryRun {
			log.Printf("[SLACKBOT] [DRY-RUN] Would post command response: command=%s channel=%s channel_type=%s thread=%s member=%s", command, assignment.Channel, payload.Event.ChannelType, assignment.ThreadTS, assignment.MemberID)
			return
		}
		// A normal DM is already visible only to the recipient. Slack accepts
		// chat.postEphemeral for an IM but does not render the result, so use a
		// regular threaded reply there and keep channel responses ephemeral.
		if payload.Event.ChannelType == "im" {
			if err := h.channelResolver.PostMessage(ctx, assignment.Channel, assignment.ThreadTS, message, botToken); err != nil {
				log.Printf("[SLACKBOT] Failed to post DM %s response: %v", command, err)
			}
			return
		}
		if err := h.channelResolver.PostEphemeral(ctx, assignment.Channel, assignment.MemberID, assignment.ThreadTS, message, botToken); err != nil {
			log.Printf("[SLACKBOT] Failed to post ephemeral %s response: %v", command, err)
		}
	}

	switch command {
	case "help":
		if len(args) != 0 {
			post(fmt.Sprintf("使い方: `%shelp`", commandPrefix))
			return true
		}
		post(fmt.Sprintf("*CCPlant Slack コマンド*\n• `%shelp` — このヘルプを表示\n• `%ssessions` — 接続できるセッションを表示\n• `%sattach <session-id>` — このスレッドを既存セッションへ接続", commandPrefix, commandPrefix, commandPrefix))
	case "sessions":
		if len(args) != 0 {
			post(fmt.Sprintf("使い方: `%ssessions`", commandPrefix))
			return true
		}
		sessions, listErr := h.listAttachableSlackSessions(ctx, bot, assignment)
		if listErr != nil {
			log.Printf("[SLACKBOT] Failed to list attachable sessions: %v", listErr)
			post(":warning: セッション一覧を取得できませんでした。しばらく待ってから再度お試しください。")
			return true
		}
		if len(sessions) == 0 {
			post("接続できるセッションはありません。")
			return true
		}
		var message strings.Builder
		message.WriteString("*接続するセッションを選択*")
		for index, session := range sessions {
			if index == 20 {
				message.WriteString("\n• ほかにもセッションがあります。CCPlantで確認してください。")
				break
			}
			fmt.Fprintf(&message, "\n• `%s` (%s)", session.ID, session.Status)
			if description := truncateSlackText(session.Description, 80); description != "" {
				fmt.Fprintf(&message, " — %s", description)
			}
		}
		fallback := message.String()
		if payload.Event.ChannelType == "im" && !h.dryRun {
			blocks := slackSessionPickerBlocks(botID, sessions)
			if err := h.channelResolver.PostMessageBlocks(ctx, assignment.Channel, assignment.ThreadTS, fallback, blocks, botToken); err != nil {
				log.Printf("[SLACKBOT] Failed to post DM session picker, falling back to text: %v", err)
				post(fallback)
			}
			return true
		}
		post(fallback)
	case "attach":
		if len(args) != 1 {
			post(fmt.Sprintf("使い方: `%sattach <session-id>`", commandPrefix))
			return true
		}
		session, attachErr := h.attachSlackSession(ctx, bot, args[0], assignment)
		if attachErr != nil {
			log.Printf("[SLACKBOT] Failed to attach session %s: %v", args[0], attachErr)
			post(":warning: 指定したセッションを接続できませんでした。セッションIDとアクセス権を確認してください。")
			return true
		}
		if h.relay != nil {
			h.relay.Ensure(context.WithoutCancel(ctx), RelayAssignment{
				SessionID: session.ID, BotID: assignment.BotID, Channel: assignment.Channel, ThreadTS: assignment.ThreadTS,
				WorkspaceID: assignment.WorkspaceID, MemberID: assignment.MemberID,
			}, botToken, "")
		}
		post(fmt.Sprintf(":white_check_mark: セッション `%s` をこのスレッドに接続しました。以降の投稿はこのセッションへ送信されます。", session.ID))
	}
	return true
}

func slackSessionPickerBlocks(botID string, sessions []SlackSessionSummary) []SlackMessageBlock {
	blocks := []SlackMessageBlock{{
		Type: "section",
		Text: &SlackBlockText{Type: "mrkdwn", Text: "*接続するセッションを選択*\n選択するとBotが新しい親投稿を作り、そのスレッドをセッションへ接続します。"},
	}}
	for index, session := range sessions {
		if index == 20 {
			blocks = append(blocks, SlackMessageBlock{Type: "section", Text: &SlackBlockText{Type: "mrkdwn", Text: "ほかにもセッションがあります。CCPlantで確認してください。"}})
			break
		}
		title := truncateSlackText(session.Description, 80)
		value, err := json.Marshal(slackAttachActionValue{BotID: botID, SessionID: session.ID, Title: title})
		if err != nil {
			continue
		}
		description := escapeSlackMrkdwn(title)
		if description == "" {
			description = "説明なし"
		}
		text := fmt.Sprintf("*%s*\n`%s` · %s", description, session.ID, session.Status)
		blocks = append(blocks, SlackMessageBlock{
			Type: "section",
			Text: &SlackBlockText{Type: "mrkdwn", Text: text},
			Accessory: &SlackBlockAccessory{
				Type: "button", Text: &SlackBlockText{Type: "plain_text", Text: slackAttachButtonText},
				ActionID: slackAttachActionID, Value: string(value), Style: "primary",
			},
		})
	}
	return blocks
}

func escapeSlackMrkdwn(text string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return replacer.Replace(text)
}

// HandleSlackBlockInteraction attaches a session selected from the DM picker.
// The same attach method used by the text command remains the authorization boundary.
func (h *SlackBotEventHandler) HandleSlackBlockInteraction(ctx context.Context, workerBotID string, interaction SlackBlockInteraction) error {
	if interaction.ActionID != slackAttachActionID {
		return nil
	}
	var value slackAttachActionValue
	if err := json.Unmarshal([]byte(interaction.Value), &value); err != nil || value.BotID == "" || value.SessionID == "" {
		return fmt.Errorf("invalid Slack attach action value")
	}
	bot, err := h.resolveInteractionBot(ctx, value.BotID, interaction.TeamID, interaction.UserID)
	if err != nil {
		return err
	}
	if slackBotCredentialGroupKey(bot) != workerBotID {
		return fmt.Errorf("slack attach action bot does not belong to this connection")
	}
	actionKey := strings.Join([]string{interaction.TeamID, interaction.ChannelID, interaction.UserID, interaction.MessageTS, value.SessionID}, "\x00")
	if !h.reserveAttachAction(actionKey, time.Now()) {
		return nil
	}
	succeeded := false
	defer func() { h.finishAttachAction(actionKey, succeeded, time.Now()) }()

	rootPoster, ok := h.channelResolver.(slackRootMessagePoster)
	if !ok {
		return fmt.Errorf("slack client cannot create a root message for session attachment")
	}
	botToken, err := h.getBotToken(ctx, bot)
	if err != nil {
		return fmt.Errorf("resolve bot token for Slack attach: %w", err)
	}
	rootTS, err := rootPoster.PostRootMessage(ctx, interaction.ChannelID, slackSessionRootMessage(value), botToken)
	if err != nil {
		return fmt.Errorf("create Slack root message for session %s: %w", value.SessionID, err)
	}
	assignment := SlackSessionAssignment{
		BotID: value.BotID, Channel: interaction.ChannelID, ThreadTS: rootTS,
		WorkspaceID: interaction.TeamID, MemberID: interaction.UserID,
	}
	session, err := h.attachSlackSession(ctx, bot, value.SessionID, assignment)
	if err != nil {
		if postErr := h.channelResolver.PostMessage(ctx, assignment.Channel, assignment.ThreadTS,
			":warning: このセッションには接続できませんでした。一覧を開き直して、もう一度お試しください。", botToken); postErr != nil {
			log.Printf("[SLACKBOT] Failed to post attach action error: %v", postErr)
		}
		return fmt.Errorf("attach Slack session %s: %w", value.SessionID, err)
	}
	succeeded = true
	if h.relay != nil {
		h.relay.Ensure(context.WithoutCancel(ctx), RelayAssignment{
			SessionID: session.ID, BotID: assignment.BotID, Channel: assignment.Channel, ThreadTS: assignment.ThreadTS,
			WorkspaceID: assignment.WorkspaceID, MemberID: assignment.MemberID,
		}, botToken, "")
	}
	message := fmt.Sprintf(":white_check_mark: セッション `%s` に接続しました。ここからそのまま依頼できます。", session.ID)
	return h.channelResolver.PostMessage(ctx, assignment.Channel, assignment.ThreadTS, message, botToken)
}

func slackSessionRootMessage(value slackAttachActionValue) string {
	title := strings.TrimSpace(value.Title)
	if title == "" {
		title = "セッション " + value.SessionID
	}
	return fmt.Sprintf("*%s*\nセッション `%s` の新しい会話を開始します。", escapeSlackMrkdwn(truncateSlackText(title, 80)), value.SessionID)
}

func (h *SlackBotEventHandler) reserveAttachAction(key string, now time.Time) bool {
	h.attachActionsMu.Lock()
	defer h.attachActionsMu.Unlock()
	for existingKey, expiresAt := range h.attachActions {
		if !expiresAt.After(now) {
			delete(h.attachActions, existingKey)
		}
	}
	if _, exists := h.attachActions[key]; exists {
		return false
	}
	h.attachActions[key] = now.Add(slackAttachActionTTL)
	return true
}

func (h *SlackBotEventHandler) finishAttachAction(key string, succeeded bool, now time.Time) {
	h.attachActionsMu.Lock()
	defer h.attachActionsMu.Unlock()
	if !succeeded {
		delete(h.attachActions, key)
		return
	}
	h.attachActions[key] = now.Add(slackAttachActionTTL)
}

func (h *SlackBotEventHandler) resolveInteractionBot(ctx context.Context, botID, workspaceID, memberID string) (*entities.SlackBot, error) {
	if isSlackHomeBotID(botID) {
		if h.homeControl == nil {
			return nil, fmt.Errorf("slack home control is unavailable")
		}
		principal, err := h.homeControl.ResolveSlackHome(ctx, workspaceID, memberID)
		if err != nil {
			return nil, fmt.Errorf("resolve Slack home: %w", err)
		}
		settings := entities.NewSettings(principal.Owner)
		settings.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: workspaceID, MemberID: memberID, Assurance: "dm_verified", VerifiedAt: time.Now()})
		settings.SetSlackHomeChannelEnabled(true)
		bot := newSlackHomeBot(settings)
		if bot.ID() != botID {
			return nil, fmt.Errorf("slack home identity does not match attach action")
		}
		return bot, nil
	}
	bot, err := h.repo.Get(ctx, botID)
	if err != nil || bot == nil {
		return nil, fmt.Errorf("slackbot not found: %s", botID)
	}
	return bot, nil
}

func (h *SlackBotEventHandler) listAttachableSlackSessions(ctx context.Context, bot *entities.SlackBot, assignment SlackSessionAssignment) ([]SlackSessionSummary, error) {
	if control, ok := h.sessionManager.(SlackSessionControl); ok {
		return control.ListAttachableSlackSessions(ctx, assignment)
	}
	filter := entities.SessionFilter{UserID: bot.UserID(), Scope: bot.Scope(), TeamID: bot.TeamID()}
	sessions := liveSlackSessions(h.sessionManager.ListSessions(filter))
	result := make([]SlackSessionSummary, 0, len(sessions))
	for _, session := range sessions {
		result = append(result, SlackSessionSummary{ID: session.ID(), Status: session.Status(), Description: session.Description()})
	}
	return result, nil
}

func (h *SlackBotEventHandler) attachSlackSession(ctx context.Context, bot *entities.SlackBot, sessionID string, assignment SlackSessionAssignment) (SlackSessionSummary, error) {
	if control, ok := h.sessionManager.(SlackSessionControl); ok {
		return control.AttachSlackSession(ctx, sessionID, assignment)
	}
	for _, session := range liveSlackSessions(h.sessionManager.ListSessions(entities.SessionFilter{UserID: bot.UserID(), Scope: bot.Scope(), TeamID: bot.TeamID()})) {
		if session.ID() != sessionID {
			continue
		}
		tags := slackAssignmentTags(assignment)
		if updater, ok := h.sessionManager.(repositories.SessionTagUpdater); ok {
			if err := updater.UpdateSessionTags(ctx, sessionID, tags); err != nil {
				return SlackSessionSummary{}, err
			}
		} else {
			return SlackSessionSummary{}, fmt.Errorf("session attachments are not supported by this runtime")
		}
		return SlackSessionSummary{ID: session.ID(), Status: session.Status(), Description: session.Description()}, nil
	}
	return SlackSessionSummary{}, fmt.Errorf("session not found or is not attachable")
}

func slackAssignmentTags(assignment SlackSessionAssignment) map[string]string {
	return map[string]string{
		"slackbot_id": assignment.BotID, "slack_channel": assignment.Channel, "slack_thread_ts": assignment.ThreadTS,
		"slack_workspace_id": assignment.WorkspaceID, "slack_member_id": assignment.MemberID, "slack_delivery_transport": "worker-rpc-v1",
	}
}

func truncateSlackText(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if len([]rune(text)) <= limit {
		return text
	}
	return string([]rune(text)[:limit-1]) + "…"
}

// resolveSlackBot retrieves the SlackBot entity.
// Returns (bot, error). For id="default", returns nil bot (uses server defaults).
func (h *SlackBotEventHandler) resolveSlackBot(ctx context.Context, id string, event *SlackEvent) (*entities.SlackBot, error) {
	if id == slackBotDefaultID {
		return nil, nil
	}
	if strings.HasPrefix(id, settingsSecretBotKeyPrefix) {
		return h.resolveBotBySettingsSecret(ctx, id, event)
	}

	bot, err := h.repo.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("slackbot not found: %s", id)
	}
	return bot, nil
}

func (h *SlackBotEventHandler) resolveBotBySettingsSecret(ctx context.Context, groupKey string, event *SlackEvent) (*entities.SlackBot, error) {
	internalRepo, ok := h.repo.(repositories.SlackBotInternalRepository)
	if !ok {
		return nil, fmt.Errorf("internal slackbot repository is not configured")
	}
	bots, err := h.listAllBots(ctx, internalRepo)
	if err != nil {
		return nil, err
	}
	candidates := make([]*entities.SlackBot, 0)
	for _, bot := range bots {
		if settingsSecretGroupKey(bot) == groupKey && h.botMatchesEvent(bot, event) {
			candidates = append(candidates, bot)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	if matched, err := uniqueMatchingBot(candidates, event.Channel); matched != nil || err != nil {
		return matched, err
	}
	resolver, ok := h.channelResolver.(interface {
		GetSettingsSecretValue(context.Context, string, string, string) (string, error)
	})
	if !ok {
		return nil, fmt.Errorf("channel resolver cannot load settings secret for credential group %s", groupKey)
	}
	owner := candidates[0].UserID()
	if candidates[0].Scope() == entities.ScopeTeam {
		owner = candidates[0].TeamID()
	}
	token, err := resolver.GetSettingsSecretValue(ctx, owner, candidates[0].SettingsSecretID(), candidates[0].SettingsBotTokenKey())
	if err != nil {
		return nil, fmt.Errorf("load bot token for credential group %s: %w", groupKey, err)
	}
	name, err := h.channelResolver.ResolveChannelName(ctx, event.Channel, token)
	if err != nil {
		return nil, fmt.Errorf("resolve Slack channel %s for credential group %s: %w", event.Channel, groupKey, err)
	}
	return uniqueMatchingBot(candidates, name)
}

func settingsSecretGroupKey(bot *entities.SlackBot) string {
	owner := bot.UserID()
	if bot.Scope() == entities.ScopeTeam {
		owner = bot.TeamID()
	}
	return settingsSecretBotKeyPrefix + string(bot.Scope()) + "-" + owner + "-" + bot.SettingsSecretID()
}

// botMatchesEvent applies all bot-level filters that do not require resolving a
// Slack channel name. Shared credential groups must use these predicates while
// selecting a bot; applying them only after selecting by channel can route an
// event to the wrong bot and prevent another bot in the group from receiving it.
func (h *SlackBotEventHandler) botMatchesEvent(bot *entities.SlackBot, event *SlackEvent) bool {
	if (!h.assumeActive && bot.Status() != entities.SlackBotStatusActive) || !bot.IsEventTypeAllowed(event.Type) || !bot.IsUserIDAllowed(event.User) {
		return false
	}
	return bot.AllowBotMessages() || (event.BotID == "" && event.SubType != "bot_message")
}

func uniqueMatchingBot(candidates []*entities.SlackBot, channel string) (*entities.SlackBot, error) {
	var matched *entities.SlackBot
	for _, candidate := range candidates {
		if !candidate.IsChannelNameAllowed(channel) {
			continue
		}
		if matched != nil {
			return nil, fmt.Errorf("ambiguous slackbot routing for channel %s: both %s and %s match the event", channel, matched.ID(), candidate.ID())
		}
		matched = candidate
	}
	return matched, nil
}

func (h *SlackBotEventHandler) resolveBotFromReusableSession(ctx context.Context, channelID, threadTS string) *entities.SlackBot {
	if channelID == "" || threadTS == "" {
		return nil
	}
	sessions, _ := telemetry.LoggedOperation(ctx, "slackbot.FindReusableSession", func(context.Context) ([]entities.Session, error) {
		return h.sessionManager.ListSessions(entities.SessionFilter{Tags: map[string]string{
			"slack_channel": channelID, "slack_thread_ts": threadTS,
		}}), nil
	}, telemetry.String("slack.channel", channelID), telemetry.String("slack.thread_ts", threadTS))
	for _, session := range sessions {
		status := strings.ToLower(session.Status())
		if status == "stopped" || status == "failed" || status == "terminated" || status == "terminating" {
			continue
		}
		id := session.Tags()["slackbot_id"]
		if id == "" || id == slackBotDefaultID {
			continue
		}
		bot, err := h.repo.Get(ctx, id)
		if err != nil {
			log.Printf("[SLACKBOT] Failed to resolve bot %s from reusable session %s: %v", id, session.ID(), err)
			continue
		}
		return bot
	}
	return nil
}

// resolveBotByChannel attempts to identify a registered SlackBot by the Slack channel ID.
// It resolves the channel ID to a name using the server-default bot token, then
// searches active bots (those using default credentials) whose AllowedChannelNames matches.
// Returns nil if the bot cannot be identified and an error for ambiguous routes.
func (h *SlackBotEventHandler) resolveBotByChannel(ctx context.Context, event *SlackEvent) (*entities.SlackBot, error) {
	if h.channelResolver == nil || h.defaultBotTokenSecretName == "" {
		return nil, nil
	}
	internalRepo, ok := h.repo.(repositories.SlackBotInternalRepository)
	if !ok {
		log.Printf("[SLACKBOT] resolveBotByChannel: internal slackbot repository is not configured")
		return nil, nil
	}
	allBots, err := h.listAllBots(ctx, internalRepo)
	if err != nil {
		log.Printf("[SLACKBOT] resolveBotByChannel: failed to list bots: %v", err)
		return nil, nil
	}

	candidates := make([]*entities.SlackBot, 0, len(allBots))
	for _, candidate := range allBots {
		// Only match bots that rely on the default bot token
		if candidate.BotTokenSecretName() != "" || candidate.SettingsSecretID() != "" {
			continue
		}
		// Must have at least one AllowedChannelName to be identifiable via the default endpoint
		if len(candidate.AllowedChannelNames()) == 0 {
			continue
		}
		if !h.botMatchesEvent(candidate, event) {
			continue
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	if matched, matchErr := uniqueMatchingBot(candidates, event.Channel); matched != nil || matchErr != nil {
		return matched, matchErr
	}

	botToken, err := h.channelResolver.GetBotToken(
		ctx,
		h.defaultBotTokenSecretName,
		h.defaultBotTokenSecretKey,
	)
	if err != nil {
		log.Printf("[SLACKBOT] resolveBotByChannel: failed to get default bot token: %v", err)
		return nil, nil
	}
	channelName, err := h.channelResolver.ResolveChannelName(ctx, event.Channel, botToken)
	if err != nil {
		log.Printf("[SLACKBOT] resolveBotByChannel: failed to resolve channel name: channelID=%s, err=%v", event.Channel, err)
		return nil, nil
	}
	return uniqueMatchingBot(candidates, channelName)
}

func (h *SlackBotEventHandler) isBotAllowedInChannel(ctx context.Context, bot *entities.SlackBot, channelID string) (bool, error) {
	if bot.IsChannelNameAllowed(channelID) {
		return true, nil
	}

	botToken, err := h.getBotToken(ctx, bot)
	if err != nil {
		return false, err
	}
	channelName, err := h.channelResolver.ResolveChannelName(ctx, channelID, botToken)
	if err != nil {
		return false, err
	}
	return bot.IsChannelNameAllowed(channelName), nil
}

// buildMessage constructs the message to send to the session
func (h *SlackBotEventHandler) buildMessage(bot *entities.SlackBot, payload map[string]interface{}, fallbackText string, isReuse bool) string {
	rendered, err := renderSlackBotMessage(bot, payload, fallbackText, isReuse)
	if err != nil {
		log.Printf("[SLACKBOT] Failed to render message template: %v", err)
		return fallbackText
	}
	return rendered
}

func renderSlackBotMessage(bot *entities.SlackBot, payload map[string]interface{}, fallback string, reuse bool) (string, error) {
	if bot != nil && bot.SessionConfig() != nil {
		tmpl := bot.SessionConfig().InitialMessageTemplate()
		if reuse && bot.SessionConfig().ReuseMessageTemplate() != "" {
			tmpl = bot.SessionConfig().ReuseMessageTemplate()
		}
		if tmpl != "" {
			return configrender.RenderTemplate(tmpl, payload)
		}
	}
	return fallback, nil
}

// getBotToken retrieves the Slack bot token for the given bot.
// Falls back to the default bot token secret when the bot has no custom one.
func (h *SlackBotEventHandler) getBotToken(ctx context.Context, bot *entities.SlackBot) (string, error) {
	if h.channelResolver == nil {
		return "", fmt.Errorf("channel resolver is nil; cannot get bot token")
	}
	secretName := h.defaultBotTokenSecretName
	secretKey := h.defaultBotTokenSecretKey
	if bot != nil {
		if bot.SettingsSecretID() != "" {
			settingsName := bot.UserID()
			if bot.Scope() == entities.ScopeTeam {
				settingsName = bot.TeamID()
			}
			resolver, ok := h.channelResolver.(interface {
				GetSettingsSecretValue(context.Context, string, string, string) (string, error)
			})
			if !ok {
				return "", fmt.Errorf("channel resolver does not support settings secrets")
			}
			return resolver.GetSettingsSecretValue(ctx, settingsName, bot.SettingsSecretID(), bot.SettingsBotTokenKey())
		}
		if bot.BotTokenSecretName() != "" {
			secretName = bot.BotTokenSecretName()
		}
		if bot.BotTokenSecretKey() != "" {
			secretKey = bot.BotTokenSecretKey()
		}
	}
	return h.channelResolver.GetBotToken(ctx, secretName, secretKey)
}

// postErrorToSlack posts an error message to the Slack thread where the triggering event occurred.
// This is a best-effort operation; errors are logged but never propagated.
// In dry-run mode the post is only logged and not sent to Slack.
func (h *SlackBotEventHandler) postErrorToSlack(ctx context.Context, channel, threadTS, message, botToken string) {
	if h.channelResolver == nil {
		return
	}
	if h.dryRun {
		log.Printf("[SLACKBOT] [DRY-RUN] Would post error to Slack: channel=%s, thread=%s, message=%q", channel, threadTS, message)
		return
	}
	if err := h.channelResolver.PostMessage(ctx, channel, threadTS, message, botToken); err != nil {
		log.Printf("[SLACKBOT] Failed to post error message to Slack thread: channel=%s, err=%v", channel, err)
	}
}

// fetchAndFormatThreadContext fetches all messages in the Slack thread rooted at threadTS
// and formats them as a human-readable context string. Only messages with ts <= untilTS
// are included (i.e. messages up to and including the triggering event).
// Returns an empty string when no context is available (resolver not configured, token
// error, API error, or no messages found). Errors are logged but never propagated.
func (h *SlackBotEventHandler) fetchAndFormatThreadContext(ctx context.Context, bot *entities.SlackBot, channel, threadTS, untilTS string) string {
	if h.channelResolver == nil {
		return ""
	}

	botToken, err := h.getBotToken(ctx, bot)
	if err != nil {
		log.Printf("[SLACKBOT] fetchAndFormatThreadContext: failed to get bot token: %v", err)
		return ""
	}

	messages, err := h.channelResolver.FetchThreadReplies(ctx, channel, threadTS, botToken)
	if err != nil {
		log.Printf("[SLACKBOT] fetchAndFormatThreadContext: failed to fetch thread replies: channel=%s, thread=%s, err=%v", channel, threadTS, err)
		return ""
	}

	var lines []string
	for _, msg := range messages {
		// Skip messages that are newer than the triggering event
		if untilTS != "" && msg.Ts > untilTS {
			continue
		}
		sender := msg.User
		if sender == "" && msg.BotID != "" {
			sender = fmt.Sprintf("bot(%s)", msg.BotID)
		}
		if sender == "" {
			sender = "unknown"
		}
		lines = append(lines, fmt.Sprintf("[%s]: %s", sender, msg.Text))
	}

	if len(lines) == 0 {
		return ""
	}

	return strings.Join(lines, "\n")
}

// isStopCommand checks whether the Slack message text is a /stop command.
// It strips any bot mention tokens (<@UXXXXXXX>) from the text before comparing.
func isStopCommand(text string) bool {
	// Remove all Slack mention tokens of the form <@USER_ID> or <@USER_ID|username>
	cleaned := text
	for {
		start := strings.Index(cleaned, "<@")
		if start == -1 {
			break
		}
		end := strings.Index(cleaned[start:], ">")
		if end == -1 {
			break
		}
		cleaned = cleaned[:start] + cleaned[start+end+1:]
	}
	return strings.TrimSpace(cleaned) == "/stop"
}

// liveSlackSessions returns sessions that can still accept Slack follow-up messages.
// A session normally transitions from "active" to "running" once the agent starts,
// so filtering only for "active" loses the session for almost its entire lifetime.
func liveSlackSessions(sessions []entities.Session) []entities.Session {
	live := make([]entities.Session, 0, len(sessions))
	for _, session := range sessions {
		status, valid := entities.NormalizeSessionStatus(session.Status())
		if !valid {
			continue
		}
		switch status {
		case "creating", "starting", "active", "running":
			live = append(live, session)
		}
	}
	return live
}

// handleStopCommand processes a /stop command by finding a live session for the
// given channel+thread and sending a stop signal (Ctrl+C) to its agent.
// The result (success or failure) is posted back to the Slack thread.
func (h *SlackBotEventHandler) handleStopCommand(ctx context.Context, channel, threadKey string, bot *entities.SlackBot) {
	stopFilter := entities.SessionFilter{
		Tags: map[string]string{
			"slack_channel":   channel,
			"slack_thread_ts": threadKey,
		},
	}
	liveSessions := liveSlackSessions(h.sessionManager.ListSessions(stopFilter))
	if len(liveSessions) == 0 {
		log.Printf("[SLACKBOT] /stop: no live session found for channel=%s, thread=%s", channel, threadKey)
		botToken, tokenErr := h.getBotToken(ctx, bot)
		if tokenErr == nil {
			h.postErrorToSlack(ctx, channel, threadKey,
				":warning: 停止するアクティブなセッションが見つかりません。",
				botToken)
		}
		return
	}

	session := liveSessions[0]
	h.runDeferred(func() {
		bgCtx := context.Background()

		if h.dryRun {
			log.Printf("[SLACKBOT] [DRY-RUN] Would stop agent for session %s", session.ID())
			h.postStopConfirmationToSlack(bgCtx, channel, threadKey, bot)
			return
		}

		if err := h.sessionManager.StopAgent(bgCtx, session.ID()); err != nil {
			log.Printf("[SLACKBOT] Failed to stop agent for session %s: %v", session.ID(), err)
			botToken, tokenErr := h.getBotToken(bgCtx, bot)
			if tokenErr == nil {
				h.postErrorToSlack(bgCtx, channel, threadKey,
					fmt.Sprintf(":warning: セッションの停止に失敗しました: %v", err),
					botToken)
			}
			return
		}

		log.Printf("[SLACKBOT] Successfully stopped agent for session %s", session.ID())
		h.postStopConfirmationToSlack(bgCtx, channel, threadKey, bot)
	})
}

// postStopConfirmationToSlack posts a confirmation message to the Slack thread
// after successfully sending the stop signal to the agent.
func (h *SlackBotEventHandler) postStopConfirmationToSlack(ctx context.Context, channel, threadTS string, bot *entities.SlackBot) {
	if h.channelResolver == nil {
		return
	}
	if h.dryRun {
		log.Printf("[SLACKBOT] [DRY-RUN] Would post stop confirmation to Slack: channel=%s, thread=%s", channel, threadTS)
		return
	}

	botToken, err := h.getBotToken(ctx, bot)
	if err != nil {
		log.Printf("[SLACKBOT] Failed to get bot token for stop confirmation: %v", err)
		return
	}

	message := "セッションを停止しました :stop_sign:"
	if err := h.channelResolver.PostMessage(ctx, channel, threadTS, message, botToken); err != nil {
		log.Printf("[SLACKBOT] Failed to post stop confirmation to Slack: %v", err)
	}
}

// postSessionURLToSlack posts the session URL back to the Slack thread.
// This is a best-effort operation; errors are logged but never propagated.
// In dry-run mode the post is only logged and not sent to Slack.
// When repository is non-empty, it is included in the notification message.
func (h *SlackBotEventHandler) postSessionURLToSlack(ctx context.Context, channel, threadTS, sessionID, repository string, bot *entities.SlackBot) {
	// Determine the base URL: prefer NOTIFICATION_BASE_URL env, then h.baseURL
	sessionBaseURL := os.Getenv("NOTIFICATION_BASE_URL")
	if sessionBaseURL == "" {
		sessionBaseURL = h.baseURL
	}
	if sessionBaseURL == "" {
		log.Printf("[SLACKBOT] Skipping session URL notification: no base URL configured (set NOTIFICATION_BASE_URL or webhook.base_url)")
		return
	}

	sessionURL := fmt.Sprintf("%s/sessions/%s", strings.TrimRight(sessionBaseURL, "/"), sessionID)
	var message string
	if repository != "" {
		message = fmt.Sprintf("セッションを作成しました :robot_face: (repository: `%s`)\n%s", repository, sessionURL)
	} else {
		message = fmt.Sprintf("セッションを作成しました :robot_face:\n%s", sessionURL)
	}

	if h.dryRun {
		log.Printf("[SLACKBOT] [DRY-RUN] Would post to Slack: channel=%s, thread=%s, message=%q", channel, threadTS, message)
		return
	}

	if h.channelResolver == nil {
		return
	}

	botToken, err := h.getBotToken(ctx, bot)
	if err != nil {
		log.Printf("[SLACKBOT] Failed to get bot token for Slack notification: %v", err)
		return
	}

	if err := h.channelResolver.PostMessage(ctx, channel, threadTS, message, botToken); err != nil {
		log.Printf("[SLACKBOT] Failed to post session URL to Slack thread: %v", err)
		return
	}

	log.Printf("[SLACKBOT] Posted session URL to Slack thread: sessionID=%s, channel=%s, thread=%s", sessionID, channel, threadTS)
}

// parseRepository searches the entire message text for the first "org/repo" identifier.
// Slack mention tokens (<@UXXXXXXXX>) are removed before searching.
// When multiple matches exist, the first one is returned.
// Returns an empty string if no match is found.
func parseRepository(text string) string {
	cleaned := slackMentionRe.ReplaceAllString(text, "")
	// Pad with spaces so the word-boundary pattern matches at start/end of string.
	m := repoRe.FindStringSubmatch(" " + cleaned + " ")
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}
