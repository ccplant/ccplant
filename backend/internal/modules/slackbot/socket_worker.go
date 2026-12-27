package slackbot

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

// SlackSocketWorker manages one Socket Mode WebSocket connection for a Slack App.
// For the "default" group (bots with no custom token), botID is "default".
// For custom bots, botID is the SlackBot entity ID.
type SlackSocketWorker struct {
	// botID is "default" or the SlackBot entity ID for custom-token bots
	botID string
	// appTokenSecretName is the K8s Secret name holding the App-level token (xapp-...)
	appTokenSecretName string
	// appTokenSecretKey is the key within the Secret for the App-level token (default: "app-token")
	appTokenSecretKey string
	// botTokenSecretName is the K8s Secret name holding the bot token (xoxb-...)
	botTokenSecretName string
	// botTokenSecretKey is the key within the Secret for the bot token (default: "bot-token")
	botTokenSecretKey string
	appToken          string
	botToken          string

	channelResolver   *SlackChannelResolver
	eventHandler      *SlackBotEventHandler
	workspaceReporter ManagedSlackWorkspaceReporter

	// botUserID is the Slack user ID of this bot (e.g. "U01234567").
	// Resolved via auth.test during Run() and used to filter incoming events:
	// only app_mention events or messages that explicitly mention <@botUserID>
	// are forwarded to the event handler.
	// A failed auth.test never starts a socket.
	botUserID string
}

type ManagedSlackWorkspaceReporter interface {
	RegisterManagedSlackWorkspace(context.Context, string) error
}

func (w *SlackSocketWorker) WithManagedSlackWorkspaceReporter(reporter ManagedSlackWorkspaceReporter) *SlackSocketWorker {
	w.workspaceReporter = reporter
	return w
}

func NewSlackSocketWorkerWithTokens(botID, appToken, botToken string, channelResolver *SlackChannelResolver, eventHandler *SlackBotEventHandler) *SlackSocketWorker {
	return &SlackSocketWorker{botID: botID, appToken: appToken, botToken: botToken, channelResolver: channelResolver, eventHandler: eventHandler}
}

// NewSlackSocketWorker creates a new SlackSocketWorker
func NewSlackSocketWorker(
	botID string,
	appTokenSecretName string,
	appTokenSecretKey string,
	botTokenSecretName string,
	botTokenSecretKey string,
	channelResolver *SlackChannelResolver,
	eventHandler *SlackBotEventHandler,
) *SlackSocketWorker {
	return &SlackSocketWorker{
		botID:              botID,
		appTokenSecretName: appTokenSecretName,
		appTokenSecretKey:  appTokenSecretKey,
		botTokenSecretName: botTokenSecretName,
		botTokenSecretKey:  botTokenSecretKey,
		channelResolver:    channelResolver,
		eventHandler:       eventHandler,
	}
}

const (
	// reconnectBaseDelay is the initial wait before reconnecting after a failure
	reconnectBaseDelay = 5 * time.Second
	// reconnectMaxDelay is the maximum wait between reconnect attempts
	reconnectMaxDelay = 5 * time.Minute
)

// Run connects to Slack via Socket Mode and processes events until ctx is cancelled.
// If the connection drops unexpectedly, it retries with exponential backoff.
func (w *SlackSocketWorker) Run(ctx context.Context) {
	log.Printf("[SOCKET_WORKER] Starting for botID=%s", w.botID)

	delay := reconnectBaseDelay
	for ctx.Err() == nil {
		w.runOnce(ctx)
		if ctx.Err() != nil {
			// Context was cancelled; stop without retrying.
			break
		}
		log.Printf("[SOCKET_WORKER] Connection lost for botID=%s, reconnecting in %s", w.botID, delay)
		select {
		case <-ctx.Done():
			// Stop if context is cancelled while waiting.
		case <-time.After(delay):
			// Exponential backoff: double the delay up to reconnectMaxDelay.
			delay *= 2
			if delay > reconnectMaxDelay {
				delay = reconnectMaxDelay
			}
		}
	}

	log.Printf("[SOCKET_WORKER] Stopped for botID=%s", w.botID)
}

// runOnce performs a single Socket Mode connection attempt.
// It returns when the connection is lost or ctx is cancelled.
func (w *SlackSocketWorker) runOnce(ctx context.Context) {
	// Load App-level token (xapp-...)
	appToken := w.appToken
	var err error
	if appToken == "" {
		appToken, err = w.channelResolver.GetBotToken(ctx, w.appTokenSecretName, w.appTokenSecretKey)
	}
	if err != nil {
		log.Printf("[SOCKET_WORKER] Failed to load app token for botID=%s: %v", w.botID, err)
		return
	}

	// Load bot token (xoxb-...)
	botToken := w.botToken
	if botToken == "" {
		botToken, err = w.channelResolver.GetBotToken(ctx, w.botTokenSecretName, w.botTokenSecretKey)
	}
	if err != nil {
		log.Printf("[SOCKET_WORKER] Failed to load bot token for botID=%s: %v", w.botID, err)
		return
	}

	api := slack.New(
		botToken,
		slack.OptionAppLevelToken(appToken),
	)

	// Resolve our own Slack user ID so we can filter events to only those
	// that mention this bot, preventing it from reacting to every channel message.
	if authResp, err := api.AuthTestContext(ctx); err != nil {
		log.Printf("[SOCKET_WORKER] auth.test failed for botID=%s", w.botID)
		return
	} else {
		if authResp.TeamID == "" || authResp.UserID == "" {
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		ctx = socketContext(ctx, authResp.TeamID, w.botID, authResp.UserID, botToken)
		if ctx.Value(socketKey{}) == nil {
			return
		}
		w.botUserID = authResp.UserID
		log.Printf("[SOCKET_WORKER] Resolved bot user ID: botID=%s, userID=%s", w.botID, w.botUserID)
		if err := w.reportManagedWorkspace(ctx, authResp.TeamID); err != nil {
			log.Printf("[SOCKET_WORKER] Failed to register managed workspace for botID=%s: %v", w.botID, err)
			return
		}
	}

	client := socketmode.New(api)

	// Dispatch events in a separate goroutine
	go w.handleEvents(ctx, client)

	// RunContext blocks until ctx is cancelled or connection fails
	if err := client.RunContext(ctx); ctx.Err() == nil {
		log.Printf("[SOCKET_WORKER] Socket Mode client exited for botID=%s: %v", w.botID, err)
	}
}

func (w *SlackSocketWorker) reportManagedWorkspace(ctx context.Context, workspaceID string) error {
	if w.workspaceReporter == nil || w.botID != defaultBotKey {
		return nil
	}
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return fmt.Errorf("slack auth.test returned an empty team ID")
	}
	return w.workspaceReporter.RegisterManagedSlackWorkspace(ctx, workspaceID)
}

// handleEvents dispatches Socket Mode events to the event handler
func (w *SlackSocketWorker) handleEvents(ctx context.Context, client *socketmode.Client) {
	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-client.Events:
			if !ok {
				return
			}
			log.Printf("[SOCKET_WORKER] Raw event from Slack: botID=%s type=%s", w.botID, evt.Type)
			w.dispatchEvent(ctx, client, evt)
		}
	}
}

// dispatchEvent handles a single Socket Mode event
func (w *SlackSocketWorker) dispatchEvent(ctx context.Context, client *socketmode.Client, evt socketmode.Event) {
	switch evt.Type {
	case socketmode.EventTypeConnecting:
		log.Printf("[SOCKET_WORKER] Connecting to Slack: botID=%s", w.botID)

	case socketmode.EventTypeConnected:
		log.Printf("[SOCKET_WORKER] Connected to Slack: botID=%s", w.botID)

	case socketmode.EventTypeConnectionError:
		log.Printf("[SOCKET_WORKER] Connection error: botID=%s, data=%v", w.botID, evt.Data)

	case socketmode.EventTypeHello:
		// Hello is sent by Slack after the WebSocket connection is established.
		// It is informational only and must NOT be acknowledged (no envelope_id).
		if evt.Request != nil {
			log.Printf("[SOCKET_WORKER] Hello from Slack: botID=%s num_connections=%d host=%s",
				w.botID, evt.Request.NumConnections, evt.Request.DebugInfo.Host)
		}

	case socketmode.EventTypeEventsAPI:
		log.Printf("[SOCKET_WORKER] EventsAPI event received: botID=%s", w.botID)
		eventsAPIEvent, ok := evt.Data.(slackevents.EventsAPIEvent)
		if !ok {
			log.Printf("[SOCKET_WORKER] Unexpected EventsAPI data type: %T", evt.Data)
			client.Ack(*evt.Request)
			return
		}
		// Acknowledge immediately to prevent Slack from retrying
		client.Ack(*evt.Request)
		// Process asynchronously so we don't block the event loop
		go w.processEventsAPIEvent(ctx, eventsAPIEvent)

	case socketmode.EventTypeInteractive:
		callback, ok := evt.Data.(slack.InteractionCallback)
		if !ok {
			log.Printf("[SOCKET_WORKER] Unexpected interactive data type: %T", evt.Data)
			if evt.Request != nil && evt.Request.EnvelopeID != "" {
				client.Ack(*evt.Request)
			}
			return
		}
		// Slack requires an acknowledgement within three seconds. Perform the
		// authorized attach asynchronously after the envelope has been accepted.
		if evt.Request != nil && evt.Request.EnvelopeID != "" {
			client.Ack(*evt.Request)
		}
		if callback.Type != slack.InteractionTypeBlockActions {
			return
		}
		for _, action := range callback.ActionCallback.BlockActions {
			if action == nil || action.ActionID != slackAttachActionID {
				continue
			}
			threadTS := callback.Container.ThreadTs
			if threadTS == "" {
				threadTS = callback.Message.ThreadTimestamp
			}
			channelID := callback.Channel.ID
			if channelID == "" {
				channelID = callback.Container.ChannelID
			}
			eventCtx, authorized := socketEventContext(ctx, w.botID, callback.Team.ID, channelID)
			if !authorized {
				return
			}
			interaction := SlackBlockInteraction{
				TeamID: callback.Team.ID, ChannelID: channelID, UserID: callback.User.ID,
				ThreadTS: threadTS, MessageTS: callback.Message.Timestamp,
				ActionID: action.ActionID, Value: action.Value,
			}
			go func() {
				if err := w.eventHandler.HandleSlackBlockInteraction(eventCtx, w.botID, interaction); err != nil {
					log.Printf("[SOCKET_WORKER] Failed to process Slack block action: botID=%s action=%s err=%v", w.botID, interaction.ActionID, err)
				}
			}()
			return
		}

	default:
		// For unknown event types, only ack if there is a valid envelope ID.
		// Events like "hello" and "disconnect" have no envelope_id and must not be acked.
		if evt.Request != nil && evt.Request.EnvelopeID != "" {
			client.Ack(*evt.Request)
		}
	}
}

// processEventsAPIEvent converts a Slack SDK event to our internal payload format
// and delegates to the event handler
func (w *SlackSocketWorker) processEventsAPIEvent(ctx context.Context, eventsAPIEvent slackevents.EventsAPIEvent) {
	// Marshal eventsAPIEvent.Data (which is *EventsAPICallbackEvent for event_callback type)
	// rather than eventsAPIEvent itself.
	//
	// EventsAPIEvent has Data and InnerEvent fields with NO json tags, so they would
	// serialize as "Data" and "InnerEvent" (Go field names). EventsAPICallbackEvent,
	// on the other hand, has InnerEvent *json.RawMessage `json:"event"` which is
	// the "event" key that our SlackPayload struct expects.
	if eventsAPIEvent.Data == nil {
		log.Printf("[SOCKET_WORKER] EventsAPI event has no data: botID=%s, type=%s", w.botID, eventsAPIEvent.Type)
		return
	}
	raw, err := json.Marshal(eventsAPIEvent.Data)
	if err != nil {
		log.Printf("[SOCKET_WORKER] Failed to marshal Slack event: botID=%s, err=%v", w.botID, err)
		return
	}

	var payload SlackPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		log.Printf("[SOCKET_WORKER] Failed to unmarshal Slack event: botID=%s, err=%v", w.botID, err)
		return
	}

	if payload.Event == nil {
		log.Printf("[SOCKET_WORKER] No inner event found: botID=%s, type=%s", w.botID, payload.Type)
		return
	}

	if eventsAPIEvent.TeamID != "" && eventsAPIEvent.TeamID != payload.TeamID {
		return
	}
	eventCtx, authorized := socketEventContext(ctx, w.botID, payload.TeamID, payload.Event.Channel)
	if !authorized {
		return
	}
	log.Printf("[SOCKET_WORKER] Received event: botID=%s, type=%s, eventType=%s, channel=%s",
		w.botID, payload.Type, payload.Event.Type, payload.Event.Channel)

	if _, err := processSlackEventPayload(eventCtx, w.botID, eventCtx.Value(socketKey{}).(*socketIdentity).user, payload, w.eventHandler); err != nil {
		log.Printf("[SOCKET_WORKER] Failed to process event: botID=%s, err=%v", w.botID, err)
	}
}

const (
	slackIngressReasonSelfMessage           = "message_from_authenticated_bot"
	slackIngressReasonMessageWithoutMention = "message_does_not_mention_bot"
)

// processSlackEventPayload is the common post-decode ingress for production
// Socket Mode delivery and offline simulation. It deliberately owns filters
// that happen before SlackBotEventHandler so simulation cannot bypass them.
func processSlackEventPayload(ctx context.Context, botID, botUserID string, payload SlackPayload, handler *SlackBotEventHandler) (string, error) {
	// Slack can deliver a bot-authored post both with bot_id and as a plain
	// message whose user is the authenticated bot. The handler rejects the first
	// form; reject the second here, where auth.test's authoritative user ID is
	// available, or an error reply can trigger itself indefinitely.
	if botUserID != "" && payload.Event != nil && payload.Event.User == botUserID {
		log.Printf("[SOCKET_WORKER] Skipping message from authenticated bot: botID=%s userID=%s", botID, botUserID)
		return slackIngressReasonSelfMessage, nil
	}
	// Slack already guarantees app_mention is directed at this bot. Plain message
	// events must explicitly mention the authenticated bot user. If auth.test did
	// not return an ID, production retains its existing fallback behavior.
	if botUserID != "" && payload.Event != nil && payload.Event.Type == "message" && payload.Event.ChannelType != "im" && !strings.Contains(payload.Event.Text, "<@"+botUserID+">") {
		if handled, err := handler.ProcessAttachedThreadEvent(ctx, botID, payload); handled || err != nil {
			return "", err
		}
		log.Printf("[SOCKET_WORKER] Skipping message without mention: botID=%s userID=%s", botID, botUserID)
		return slackIngressReasonMessageWithoutMention, nil
	}
	return "", handler.ProcessEvent(ctx, botID, payload)
}
