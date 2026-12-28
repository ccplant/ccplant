package slackbot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

const (
	simulationDecisionCreateOrReuse = "create_or_reuse"
	simulationDecisionStop          = "stop"
	simulationDecisionIgnore        = "ignore"
	simulationDecisionError         = "error"
)

// SlackBotSimulationRequest supplies the Socket Mode payload and the Slack API
// responses needed after receipt. No real Slack call is made during simulation.
type SlackBotSimulationRequest struct {
	// DryRun defaults to true. Set it explicitly to false to create or reuse a
	// real session through the production /start API.
	DryRun *bool `json:"dry_run,omitempty"`
	// AssumeActive evaluates a paused bot as active for this request only. This
	// leaves its Socket Mode worker stopped, guaranteeing a fully offline test.
	AssumeActive bool `json:"assume_active,omitempty"`
	// DefaultConnection routes the synthetic event through the managed default
	// Socket Mode connection instead of the selected bot's credential group.
	DefaultConnection bool `json:"default_connection,omitempty"`
	// BotUserID applies the same plain-message mention filter as the production
	// Socket Mode worker. app_mention events do not require this value.
	BotUserID      string         `json:"bot_user_id,omitempty"`
	Type           string         `json:"type,omitempty"`
	TeamID         string         `json:"team_id,omitempty"`
	ChannelName    string         `json:"channel_name,omitempty"`
	ThreadMessages []SlackMessage `json:"thread_messages,omitempty"`
	// BlockInteraction enters through the production session-picker action path.
	// It requires dry_run=false because a successful action persistently moves the
	// selected session attachment to the synthetic root message timestamp.
	BlockInteraction *SlackBotSimulationInteraction `json:"block_interaction,omitempty"`
	// RootMessageTS is the deterministic timestamp returned by the offline Slack
	// recorder when BlockInteraction creates a new top-level message.
	RootMessageTS string     `json:"root_message_ts,omitempty"`
	Event         SlackEvent `json:"event"`
}

type SlackBotSimulationInteraction struct {
	TeamID    string `json:"team_id"`
	ChannelID string `json:"channel_id"`
	UserID    string `json:"user_id"`
	ThreadTS  string `json:"thread_ts,omitempty"`
	MessageTS string `json:"message_ts"`
	ActionID  string `json:"action_id"`
	Value     string `json:"value"`
}

func (r SlackBotSimulationRequest) isDryRun() bool {
	return r.DryRun == nil || *r.DryRun
}

type SlackBotSimulationPlan struct {
	SessionID        string                 `json:"session_id,omitempty"`
	InitialMessage   string                 `json:"initial_message"`
	ReuseMessage     string                 `json:"reuse_message"`
	Tags             map[string]string      `json:"tags"`
	Environment      map[string]string      `json:"environment"`
	Params           *SlackBotSessionParams `json:"params,omitempty"`
	Repository       string                 `json:"repository,omitempty"`
	ReuseMatchTags   map[string]string      `json:"reuse_match_tags"`
	MaxSessions      int                    `json:"max_sessions"`
	WouldPostToSlack bool                   `json:"would_post_to_slack"`
}

type SlackBotSimulationResponse struct {
	DryRun        bool                       `json:"dry_run"`
	Decision      string                     `json:"decision"`
	Reason        string                     `json:"reason,omitempty"`
	Plan          *SlackBotSimulationPlan    `json:"plan,omitempty"`
	SessionDryRun map[string]interface{}     `json:"session_dry_run,omitempty"`
	Session       *SlackBotSimulationSession `json:"session,omitempty"`
	// RelayCursor records the requested start position for offline replay checks.
	// An empty string requests live events, and nil means no relay was requested.
	RelayCursor    *string                    `json:"relay_cursor,omitempty"`
	SideEffects    []string                   `json:"side_effects"`
	PostedMessages []string                   `json:"posted_messages,omitempty"`
	BlockActions   []SlackBotSimulationAction `json:"block_actions,omitempty"`
	Posts          []SlackBotSimulationPost   `json:"posts,omitempty"`
	Errors         []string                   `json:"errors,omitempty"`
}

// SlackBotSimulationAction exposes only the non-secret interactive controls
// that would be sent to Slack, allowing preview QA without contacting Slack.
type SlackBotSimulationAction struct {
	ActionID string `json:"action_id"`
	Text     string `json:"text"`
	Value    string `json:"value"`
}

type SlackBotSimulationPost struct {
	Channel  string `json:"channel"`
	ThreadTS string `json:"thread_ts,omitempty"`
	Text     string `json:"text"`
}

type SlackBotSimulationSession struct {
	ID     string `json:"id"`
	Status string `json:"status,omitempty"`
	Reused bool   `json:"reused"`
}

type triggerSessionDryRunner interface {
	DryRunTriggerSession(context.Context, string, *entities.RunServerRequest, []byte) (map[string]interface{}, error)
}

// SimulateSlackBotEvent enters through SlackBotEventHandler.ProcessEvent, exactly
// like Socket Mode after payload decoding. Only its Slack and session adapters are
// replaced with recorders, and deferred work is run synchronously for the response.
func SimulateSlackBotEvent(ctx context.Context, repo repositories.SlackBotRepository, sessionManager repositories.SessionManager, profileRepo repositories.SessionProfileRepository, settingsRepo repositories.SettingsRepository, bot *entities.SlackBot, req SlackBotSimulationRequest) SlackBotSimulationResponse {
	dryRun := req.isDryRun()
	target, _ := repo.(*simulationRepo)
	recorder := &simulationSessionManager{target: target, reader: sessionManager, execute: !dryRun}
	if dryRunner, ok := sessionManager.(triggerSessionDryRunner); ok {
		recorder.dryRunner = dryRunner
	}
	slack := &simulationSlackClient{channelName: req.ChannelName, threadMessages: req.ThreadMessages, rootMessageTS: req.RootMessageTS}
	handler := NewSlackBotEventHandler(repo, recorder, "simulation-secret", "bot-token", slack, "https://simulation.invalid", false, profileRepo)
	handler.WithSettingsRepository(settingsRepo)
	if target != nil {
		recorder.home = simulationHome{localSlackHomeControl{repo: settingsRepo}, target}
		handler.WithSlackHomeControl(recorder.home)
	}
	if !dryRun {
		handler.WithSessionRelay(recorder)
	}
	handler.synchronous = true
	handler.assumeActive = req.AssumeActive
	payloadType := req.Type
	if payloadType == "" {
		payloadType = "event_callback"
	}
	botKey := slackBotCredentialGroupKey(bot)
	if req.DefaultConnection {
		botKey = slackBotDefaultID
	}
	ingressReason := ""
	var err error
	if req.BlockInteraction != nil {
		if dryRun {
			err = fmt.Errorf("block_interaction requires dry_run=false")
		} else {
			interaction := req.BlockInteraction
			err = handler.HandleSlackBlockInteraction(ctx, botKey, SlackBlockInteraction{
				TeamID: interaction.TeamID, ChannelID: interaction.ChannelID, UserID: interaction.UserID,
				ThreadTS: interaction.ThreadTS, MessageTS: interaction.MessageTS,
				ActionID: interaction.ActionID, Value: interaction.Value,
			})
		}
	} else {
		ingressReason, err = processSlackEventPayload(ctx, botKey, req.BotUserID, SlackPayload{Type: payloadType, TeamID: req.TeamID, Event: &req.Event}, handler)
	}
	response := SlackBotSimulationResponse{DryRun: dryRun, Decision: handler.eventOutcome(), SideEffects: recorder.sideEffects(), RelayCursor: recorder.relayCursor}
	if response.Decision == "" {
		response.Decision = simulationDecisionIgnore
	}
	if err != nil {
		response.Decision = simulationDecisionError
		response.Errors = []string{err.Error()}
	}
	if recorder.createRequest != nil {
		response.Plan = simulationPlan(recorder.sessionID, recorder.createRequest, len(slack.posts) > 0)
	}
	response.SessionDryRun = recorder.sessionDryRun
	if recorder.session != nil {
		reused := false
		if aware, ok := recorder.session.(interface{ SessionReused() bool }); ok {
			reused = aware.SessionReused()
		}
		response.Session = &SlackBotSimulationSession{ID: recorder.session.ID(), Status: recorder.session.Status(), Reused: reused}
	}
	if slack.normalPosts > 0 {
		response.SideEffects = append(response.SideEffects, "post_message_to_slack")
	}
	response.PostedMessages = append(response.PostedMessages, slack.posts...)
	if len(slack.ephemeral) > 0 {
		response.SideEffects = append(response.SideEffects, "post_ephemeral_message_to_slack")
	}
	for _, messageBlocks := range slack.blocks {
		for _, block := range messageBlocks {
			if block.Accessory == nil || block.Accessory.Text == nil {
				continue
			}
			response.BlockActions = append(response.BlockActions, SlackBotSimulationAction{
				ActionID: block.Accessory.ActionID, Text: block.Accessory.Text.Text, Value: block.Accessory.Value,
			})
		}
	}
	for _, post := range slack.postTargets {
		response.Posts = append(response.Posts, SlackBotSimulationPost{Channel: post.channel, ThreadTS: post.threadTS, Text: post.message})
	}
	if ingressReason != "" {
		response.Reason = ingressReason
	} else if response.Decision == simulationDecisionIgnore {
		response.Reason = "filtered_or_not_actionable"
	}
	return response
}

func simulationPlan(sessionID string, req *entities.RunServerRequest, posted bool) *SlackBotSimulationPlan {
	params := &SlackBotSessionParams{Pool: req.Pool, ManagerID: req.ManagerID, AgentType: req.AgentType, Model: req.Model, AuthProxy: req.AuthProxy, CredentialSource: req.CredentialSource}
	repository := ""
	if req.RepoInfo != nil {
		repository = req.RepoInfo.FullName
		params.RepoFullName = repository
	}
	return &SlackBotSimulationPlan{SessionID: sessionID, InitialMessage: req.InitialMessage, ReuseMessage: req.ReuseMessage, Tags: req.Tags, Environment: req.Environment, Params: params, Repository: repository, ReuseMatchTags: req.ReuseMatchTags, MaxSessions: req.MaxSessions, WouldPostToSlack: posted}
}

type simulationSlackClient struct {
	channelName    string
	threadMessages []SlackMessage
	posts          []string
	postTargets    []simulationPostTarget
	rootMessageTS  string
	rootMessageErr error
	normalPosts    int
	ephemeral      []simulationEphemeralPost
	blocks         [][]SlackMessageBlock
}

type simulationEphemeralPost struct{ channel, memberID, threadTS, message string }
type simulationPostTarget struct{ channel, threadTS, message string }

func (s *simulationSlackClient) ResolveChannelName(context.Context, string, string) (string, error) {
	if s.channelName == "" {
		return "", fmt.Errorf("channel_name is required to simulate channel resolution")
	}
	return s.channelName, nil
}
func (*simulationSlackClient) GetBotToken(context.Context, string, string) (string, error) {
	return "simulation-token", nil
}
func (*simulationSlackClient) GetSettingsSecretValue(context.Context, string, string, string) (string, error) {
	return "simulation-token", nil
}
func (s *simulationSlackClient) FetchThreadReplies(context.Context, string, string, string) ([]SlackMessage, error) {
	return s.threadMessages, nil
}
func (s *simulationSlackClient) PostMessage(_ context.Context, channel, threadTS, message, _ string) error {
	s.posts = append(s.posts, message)
	s.postTargets = append(s.postTargets, simulationPostTarget{channel: channel, threadTS: threadTS, message: message})
	s.normalPosts++
	return nil
}
func (s *simulationSlackClient) PostRootMessage(_ context.Context, channel, message, _ string) (string, error) {
	if s.rootMessageErr != nil {
		return "", s.rootMessageErr
	}
	threadTS := s.rootMessageTS
	if threadTS == "" {
		threadTS = "simulation-root-ts"
	}
	s.posts = append(s.posts, message)
	s.postTargets = append(s.postTargets, simulationPostTarget{channel: channel, message: message})
	s.normalPosts++
	return threadTS, nil
}
func (s *simulationSlackClient) PostMessageBlocks(_ context.Context, _, _ string, fallback string, blocks []SlackMessageBlock, _ string) error {
	s.posts = append(s.posts, fallback)
	s.blocks = append(s.blocks, blocks)
	s.normalPosts++
	return nil
}
func (s *simulationSlackClient) PostEphemeral(_ context.Context, channel, memberID, threadTS, message, _ string) error {
	s.posts = append(s.posts, message)
	s.ephemeral = append(s.ephemeral, simulationEphemeralPost{channel: channel, memberID: memberID, threadTS: threadTS, message: message})
	return nil
}

type simulationSessionManager struct {
	home          simulationHome
	target        *simulationRepo
	reader        repositories.SessionManager
	dryRunner     triggerSessionDryRunner
	execute       bool
	sessionID     string
	createRequest *entities.RunServerRequest
	sessionDryRun map[string]interface{}
	session       entities.Session
	relayCursor   *string
	stopped       []string
	sent          []string
}

func (s *simulationSessionManager) Ensure(_ context.Context, _ RelayAssignment, _, initialEventID string) {
	s.relayCursor = &initialEventID
}

func (s *simulationSessionManager) CreateSession(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	if s.target != nil {
		b, err := s.target.Get(ctx, s.target.id)
		if err != nil || req.UserID != b.UserID() || req.Scope != b.Scope() || req.TeamID != b.TeamID() {
			return nil, fmt.Errorf("simulation assignment changed")
		}
		// Home has no persisted bot row. Only preview a verified personal DM;
		// the selected bot's execution grant cannot launch another bot.
		if req.Tags["slackbot_id"] != b.ID() {
			if s.execute || !s.target.home || req.Scope != entities.ScopeUser || req.TeamID != "" ||
				req.Tags["slackbot_id"] != slackHomeBotID(req.UserID) || req.Tags["slackbot_revision"] != "" ||
				!strings.HasPrefix(req.Tags["slack_channel"], "D") || req.Tags["slack_thread_ts"] == "" ||
				req.Tags["slack_delivery_transport"] != "worker-rpc-v1" {
				return nil, fmt.Errorf("simulation assignment changed")
			}
			principal, err := s.home.ResolveSlackHome(ctx, req.Tags["slack_workspace_id"], req.Tags["slack_member_id"])
			if err != nil || principal.Owner != req.UserID {
				return nil, fmt.Errorf("simulation home identity changed")
			}
		} else {
			req.SlackSimulation = true
		}
	}
	s.sessionID, s.createRequest = id, req
	if s.execute {
		if s.reader == nil {
			return nil, fmt.Errorf("session execution is unavailable")
		}
		session, err := s.reader.CreateSession(ctx, id, req, webhookPayload)
		if err != nil {
			return nil, err
		}
		s.session = session
		return session, nil
	}
	if s.dryRunner != nil {
		preview, err := s.dryRunner.DryRunTriggerSession(ctx, id, req, webhookPayload)
		if err != nil {
			return nil, fmt.Errorf("session start dry-run failed: %w", err)
		}
		s.sessionDryRun = preview
	}
	return &simulationSession{id: id, req: req}, nil
}
func (s *simulationSessionManager) GetSession(id string) entities.Session {
	if s.reader != nil {
		session := s.reader.GetSession(id)
		if s.belongs(session) {
			return session
		}
	}
	return nil
}
func (s *simulationSessionManager) ListSessions(filter entities.SessionFilter) []entities.Session {
	if s.reader != nil {
		return s.visible(s.reader.ListSessions(filter))
	}
	return nil
}
func (s *simulationSessionManager) ListSessionsContext(ctx context.Context, filter entities.SessionFilter) ([]entities.Session, error) {
	if s.target != nil && s.execute && filter.SlackReplyMemberID != "" && s.target.routes != nil {
		bot, err := s.target.Get(ctx, s.target.id)
		if err != nil {
			return nil, err
		}
		if bot.Status() == entities.SlackBotStatusPaused {
			return s.target.simulatedReplies(ctx, bot, filter)
		}
	}
	if reader, ok := s.reader.(interface {
		ListSessionsContext(context.Context, entities.SessionFilter) ([]entities.Session, error)
	}); ok {
		sessions, err := reader.ListSessionsContext(ctx, filter)
		return s.visible(sessions), err
	}
	return s.ListSessions(filter), nil
}
func (s *simulationSessionManager) ListAttachableSlackSessions(ctx context.Context, assignment SlackSessionAssignment) ([]SlackSessionSummary, error) {
	control, ok := s.reader.(SlackSessionControl)
	ok = ok && s.canAttach(ctx, assignment)
	if !ok {
		return nil, fmt.Errorf("session attachments are not supported by the simulation target")
	}
	return control.ListAttachableSlackSessions(ctx, assignment)
}
func (s *simulationSessionManager) AttachSlackSession(ctx context.Context, sessionID string, assignment SlackSessionAssignment) (SlackSessionSummary, error) {
	control, ok := s.reader.(SlackSessionControl)
	ok = ok && s.canAttach(ctx, assignment)
	if !ok {
		return SlackSessionSummary{}, fmt.Errorf("session attachments are not supported by the simulation target")
	}
	return control.AttachSlackSession(ctx, sessionID, assignment)
}
func (*simulationSessionManager) DeleteSession(string) error { return nil }
func (s *simulationSessionManager) SendMessage(_ context.Context, id, _ string) error {
	s.sent = append(s.sent, id)
	return nil
}
func (s *simulationSessionManager) StopAgent(_ context.Context, id string) error {
	s.stopped = append(s.stopped, id)
	return nil
}
func (s *simulationSessionManager) GetMessages(ctx context.Context, id string) ([]repositories.Message, error) {
	if s.reader != nil {
		if s.target != nil && s.GetSession(id) == nil {
			return nil, fmt.Errorf("simulation target mismatch")
		}
		return s.reader.GetMessages(ctx, id)
	}
	return nil, nil
}
func (*simulationSessionManager) Shutdown(time.Duration) error { return nil }
func (s *simulationSessionManager) sideEffects() []string {
	effects := []string{}
	if s.createRequest != nil {
		effects = append(effects, "create_or_reuse_session")
	}
	if len(s.stopped) > 0 {
		effects = append(effects, "stop_session")
	}
	if len(s.sent) > 0 {
		effects = append(effects, "send_message_to_session")
	}
	return effects
}

type simulationSession struct {
	id  string
	req *entities.RunServerRequest
}

func (s *simulationSession) ID() string                    { return s.id }
func (*simulationSession) Addr() string                    { return "" }
func (s *simulationSession) UserID() string                { return s.req.UserID }
func (s *simulationSession) Scope() entities.ResourceScope { return s.req.Scope }
func (s *simulationSession) TeamID() string                { return s.req.TeamID }
func (s *simulationSession) Tags() map[string]string       { return s.req.Tags }
func (*simulationSession) Status() string                  { return "active" }
func (*simulationSession) StartedAt() time.Time            { return time.Time{} }
func (*simulationSession) UpdatedAt() time.Time            { return time.Time{} }
func (*simulationSession) LastMessageAt() time.Time        { return time.Time{} }
func (s *simulationSession) Description() string           { return s.req.InitialMessage }
func (*simulationSession) Cancel()                         {}

func (s *simulationSessionManager) belongs(session entities.Session) bool {
	if s.target == nil {
		return true
	}
	return session != nil && (session.Tags()["slackbot_id"] == s.target.id || s.target.home && session.Tags()["slackbot_id"] == slackHomeBotID(s.target.owner)) && session.Scope() == s.target.scope && session.TeamID() == s.target.team && session.UserID() == s.target.owner
}
func (s *simulationSessionManager) visible(sessions []entities.Session) []entities.Session {
	var result []entities.Session
	for _, session := range sessions {
		if s.belongs(session) {
			result = append(result, session)
		}
	}
	return result
}

// A synthetic event cannot complete a DM challenge. Only the authenticated
// owner's independently verified managed identity can use a personal picker.
type simulationHome struct {
	localSlackHomeControl
	target *simulationRepo
}

func (s simulationHome) CompleteSlackIdentity(context.Context, string, string, string, string) error {
	return fmt.Errorf("identity linking requires a Slack event")
}
func (s simulationHome) ResolveSlackHome(ctx context.Context, workspace, member string) (SlackHomePrincipal, error) {
	if _, err := s.target.Get(ctx, s.target.id); err != nil {
		return SlackHomePrincipal{}, err
	}
	principal, err := s.localSlackHomeControl.ResolveSlackHome(ctx, workspace, member)
	if err != nil || principal.Owner != s.target.owner || s.target.scope != entities.ScopeUser || !s.target.home {
		return SlackHomePrincipal{}, fmt.Errorf("simulation identity mismatch")
	}
	return principal, nil
}
func (s *simulationSessionManager) canAttach(ctx context.Context, a SlackSessionAssignment) bool {
	if s.target == nil {
		return true
	}
	if a.BotID != slackHomeBotID(s.target.owner) {
		return false
	}
	_, err := s.home.ResolveSlackHome(ctx, a.WorkspaceID, a.MemberID)
	return err == nil
}

// Paused bots cannot use Worker RPC. For an explicitly authorized offline
// simulation, project only routing metadata of this revision's shared thread.
// No message content or credentials are loaded, and SendMessage is a recorder.
func (r *simulationRepo) simulatedReplies(ctx context.Context, b *entities.SlackBot, f entities.SessionFilter) ([]entities.Session, error) {
	if b.Revision() == "" || !r.valid(b) || b.PersonalFeaturesEnabled() || !b.IsUserIDAllowed(f.SlackReplyMemberID) || b.SettingsSecretID() == "" {
		return nil, nil
	}
	tags := map[string]string{"slackbot_id": b.ID(), "slackbot_revision": b.Revision(), "slack_delivery_transport": "worker-rpc-v1"}
	for _, k := range []string{"slack_channel", "slack_thread_ts", "slack_workspace_id"} {
		if f.Tags[k] == "" {
			return nil, nil
		}
		tags[k] = f.Tags[k]
	}
	routes, err := r.routes.ListFiltered(ctx, repositories.SessionRouteFilter{UserID: b.UserID(), Scope: string(b.Scope()), TeamID: b.TeamID(), Tags: tags})
	if err != nil {
		return nil, fmt.Errorf("simulation thread unavailable")
	}
	if _, err := r.Get(ctx, b.ID()); err != nil {
		return nil, err
	}
	var sessions []entities.Session
	for _, route := range routes {
		if route == nil || route.DeletionRequestID != "" || route.SessionID == "" || route.UserID != b.UserID() || route.Scope != string(b.Scope()) || route.TeamID != b.TeamID() {
			continue
		}
		member := route.Tags["slack_member_id"]
		if member == "" || !b.IsUserIDAllowed(member) {
			continue
		}
		matched := true
		for k, v := range tags {
			if route.Tags[k] != v {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		projected := map[string]string{"slack_member_id": member}
		for k, v := range tags {
			projected[k] = v
		}
		sessions = append(sessions, entities.NewProxySessionWithStatus(route.SessionID, route.UserID, b.Scope(), route.TeamID, projected, route.StartedAt, route.Status))
	}
	return sessions, nil
}
