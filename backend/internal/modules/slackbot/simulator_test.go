package slackbot

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type simulationSettingsRepo struct{ settings *entities.Settings }

func (r *simulationSettingsRepo) Save(_ context.Context, settings *entities.Settings) error {
	r.settings = settings
	return nil
}
func (r *simulationSettingsRepo) FindByName(_ context.Context, name string) (*entities.Settings, error) {
	if r.settings == nil || r.settings.Name() != name {
		return nil, errors.New("not found")
	}
	return r.settings, nil
}
func (*simulationSettingsRepo) Delete(context.Context, string) error { return nil }
func (r *simulationSettingsRepo) Exists(_ context.Context, name string) (bool, error) {
	return r.settings != nil && r.settings.Name() == name, nil
}
func (r *simulationSettingsRepo) List(context.Context) ([]*entities.Settings, error) {
	if r.settings == nil {
		return nil, nil
	}
	return []*entities.Settings{r.settings}, nil
}

type simulationDryRunManager struct {
	*mockSessionManager
	response map[string]interface{}
	err      error
}

func newDirectSimulationBot(id, name, owner string) *entities.SlackBot {
	bot := entities.NewSlackBot(id, name, owner)
	// A bot-specific credential is delivered by production with the entity ID.
	// Tests that need default/shared routing configure that explicitly instead.
	bot.SetBotTokenSecretName("simulation-bot-token")
	return bot
}

func (m *simulationDryRunManager) DryRunTriggerSession(context.Context, string, *entities.RunServerRequest, []byte) (map[string]interface{}, error) {
	return m.response, m.err
}

func TestSimulateSlackBotEventBuildsOfflinePlan(t *testing.T) {
	bot := entities.NewSlackBot("bot-1", "debug", "owner")
	bot.SetAllowedEventTypes([]string{"app_mention"})
	bot.SetAllowedChannelNames([]string{"dev"})
	cfg := entities.NewWebhookSessionConfig()
	cfg.SetInitialMessageTemplate("initial: {{.event.text}} {{.thread_messages}}")
	cfg.SetReuseMessageTemplate("reuse: {{.event.text}}")
	cfg.SetTags(map[string]string{"username": "{{.event.user}}", "source": "{{.team_id}}"})
	cfg.SetEnvironment(map[string]string{"PROMPT_SOURCE": "{{.event.channel}}"})
	cfg.SetParams(&entities.SessionParams{AgentType: "codex", Model: "gpt-debug", RepoFullName: "configured/repo"})
	bot.SetSessionConfig(cfg)

	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	result := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, SlackBotSimulationRequest{
		TeamID: "T1", ChannelName: "#dev-tools", ThreadMessages: []SlackMessage{{User: "U0", Text: "earlier context", Ts: "100.0"}},
		Event: SlackEvent{Type: "app_mention", User: "U1", Channel: "C1", Text: "other/repo investigate", Ts: "100.1", ThreadTs: "100.0"},
	})

	require.Equal(t, simulationDecisionCreateOrReuse, result.Decision)
	require.NotNil(t, result.Plan)
	assert.Equal(t, "initial: other/repo investigate [U0]: earlier context", result.Plan.InitialMessage)
	assert.Equal(t, "reuse: other/repo investigate", result.Plan.ReuseMessage)
	assert.Equal(t, "U1", result.Plan.Tags["triggered_user_id"])
	assert.Equal(t, "bot-1", result.Plan.Tags["slackbot_id"], "simulation must resolve the production default credential route back to the bot")
	assert.Equal(t, "T1", result.Plan.Tags["source"])
	assert.Equal(t, "configured/repo", result.Plan.Repository)
	assert.Equal(t, "configured/repo", result.Plan.Tags["repository"])
	assert.Equal(t, "C1", result.Plan.Environment["PROMPT_SOURCE"])
	assert.Equal(t, "codex", result.Plan.Params.AgentType)
	assert.Equal(t, []string{"create_or_reuse_session", "post_message_to_slack"}, result.SideEffects)
}

func TestSimulateSlackBotEventCanAssumePausedBotIsActiveWithoutPersistingStatus(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	bot.SetStatus(entities.SlackBotStatusPaused)
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	req := SlackBotSimulationRequest{
		ChannelName: "dev",
		Event:       SlackEvent{Type: "app_mention", User: "U1", Channel: "C1", Text: "probe", Ts: "100.1"},
	}

	paused := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, req)
	assert.Equal(t, simulationDecisionIgnore, paused.Decision)

	req.AssumeActive = true
	active := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, req)
	assert.Equal(t, simulationDecisionCreateOrReuse, active.Decision)
	assert.Contains(t, active.SideEffects, "create_or_reuse_session")
	assert.Equal(t, entities.SlackBotStatusPaused, bot.Status(), "simulation must not mutate persisted status")
}

func TestSimulateSlackBotEventIncludesStartAPIDryRunResponse(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	manager := &simulationDryRunManager{mockSessionManager: &mockSessionManager{}, response: map[string]interface{}{
		"dry_run": true, "session_id": "candidate", "decision": "create",
		"placement": map[string]interface{}{"transport": "direct_runtime", "pool": "dev"},
	}}

	result := SimulateSlackBotEvent(t.Context(), repo, manager, nil, nil, bot, SlackBotSimulationRequest{
		ChannelName: "debug",
		Event:       SlackEvent{Type: "message", Text: "investigate", User: "U1", Channel: "C1", Ts: "1"},
	})

	require.Equal(t, simulationDecisionCreateOrReuse, result.Decision)
	require.NotNil(t, result.SessionDryRun)
	assert.Equal(t, true, result.SessionDryRun["dry_run"])
	assert.Equal(t, "create", result.SessionDryRun["decision"])
}

func TestSimulateSlackBotEventIdentityChallengePolicy(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "legacy", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	req := SlackBotSimulationRequest{TeamID: "T1", ChannelName: "dev", Event: SlackEvent{Type: "message", Text: "hello", User: "U1", Channel: "C1", Ts: "1"}}
	settingsRepo := &simulationSettingsRepo{settings: entities.NewSettings("owner")}

	legacy := SimulateSlackBotEvent(t.Context(), repo, nil, nil, settingsRepo, bot, req)
	assert.Equal(t, simulationDecisionCreateOrReuse, legacy.Decision)

	bot.SetPersonalFeaturesEnabled(true)
	strict := SimulateSlackBotEvent(t.Context(), repo, nil, nil, settingsRepo, bot, req)
	assert.Equal(t, simulationDecisionIgnore, strict.Decision)
}

func TestSimulateSlackBotEventCanCreateRealSession(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	manager := &mockSessionManager{}
	dryRun := false

	result := SimulateSlackBotEvent(t.Context(), repo, manager, nil, nil, bot, SlackBotSimulationRequest{
		DryRun:      &dryRun,
		ChannelName: "debug",
		Event:       SlackEvent{Type: "message", Text: "create this", User: "U1", Channel: "C1", Ts: "1"},
	})

	require.Equal(t, simulationDecisionCreateOrReuse, result.Decision)
	assert.False(t, result.DryRun)
	assert.Nil(t, result.SessionDryRun)
	require.NotNil(t, result.Session)
	assert.Equal(t, result.Plan.SessionID, result.Session.ID)
	assert.Equal(t, "active", result.Session.Status)
	assert.False(t, result.Session.Reused)
	require.NotNil(t, result.RelayCursor)
	assert.Equal(t, "-1", *result.RelayCursor)
	assert.Equal(t, 1, manager.createdCount())
}

func TestSimulateSlackBotEventAttachesToNewRootMessage(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	bot.SetBotTokenSecretName("secret")
	bot.SetBotTokenSecretKey("bot-token")
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	manager := &commandSessionManager{
		mockSessionManager: &mockSessionManager{},
		attachResponse:     SlackSessionSummary{ID: "session-1", Status: "active"},
	}
	dryRun := false
	value, err := json.Marshal(slackAttachActionValue{BotID: bot.ID(), SessionID: "session-1", Title: "認証フローの修正"})
	require.NoError(t, err)

	result := SimulateSlackBotEvent(t.Context(), repo, manager, nil, nil, bot, SlackBotSimulationRequest{
		DryRun:        &dryRun,
		RootMessageTS: "900.001",
		BlockInteraction: &SlackBotSimulationInteraction{
			TeamID: "T1", ChannelID: "D1", UserID: "U1", MessageTS: "123.457",
			ActionID: slackAttachActionID, Value: string(value),
		},
		Event: SlackEvent{Type: "message", Text: "sessions", User: "U1", Channel: "D1", Ts: "123.457"},
	})

	require.Empty(t, result.Errors)
	require.Equal(t, "900.001", manager.attached.ThreadTS)
	require.Len(t, result.Posts, 2)
	require.Empty(t, result.Posts[0].ThreadTS)
	require.Contains(t, result.Posts[0].Text, "認証フローの修正")
	require.Equal(t, "900.001", result.Posts[1].ThreadTS)
}

func TestSimulateSlackBotEventExplainsIgnoredAndInvalidEvents(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	bot.SetAllowedChannelNames([]string{"production"})

	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	missingName := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, SlackBotSimulationRequest{Event: SlackEvent{Type: "message"}})
	assert.Equal(t, simulationDecisionError, missingName.Decision)
	assert.NotEmpty(t, missingName.Errors)
	assert.Equal(t, []string{"post_message_to_slack"}, missingName.SideEffects)

	notAllowed := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, SlackBotSimulationRequest{ChannelName: "development", Event: SlackEvent{Type: "message"}})
	assert.Equal(t, simulationDecisionIgnore, notAllowed.Decision)
	assert.Equal(t, "filtered_or_not_actionable", notAllowed.Reason)
	assert.Empty(t, notAllowed.SideEffects)
}

func TestSimulateSlackBotEventStopHasNoActualSideEffects(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	result := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, SlackBotSimulationRequest{Event: SlackEvent{Type: "message", Text: "<@UBOT> /stop"}})
	assert.Equal(t, simulationDecisionStop, result.Decision)
	assert.True(t, result.DryRun)
	assert.Equal(t, []string{"post_message_to_slack"}, result.SideEffects)
}

func TestSimulateSlackBotEventReturnsTemplateError(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	cfg := entities.NewWebhookSessionConfig()
	cfg.SetInitialMessageTemplate("{{")
	bot.SetSessionConfig(cfg)
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	result := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, SlackBotSimulationRequest{Event: SlackEvent{Type: "message", Text: "hello", User: "U1", Channel: "C1", Ts: "1"}})
	// Production logs an invalid message template and falls back to the event text;
	// simulation deliberately follows that same behavior.
	assert.Equal(t, simulationDecisionCreateOrReuse, result.Decision)
	require.NotNil(t, result.Plan)
	assert.Equal(t, "hello", result.Plan.InitialMessage)
}

func TestSimulateSlackBotEventAppliesProductionMentionFilter(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "debug", "owner")
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	req := SlackBotSimulationRequest{
		BotUserID: "UBOT",
		Event:     SlackEvent{Type: "message", Text: "start a session", User: "U1", Channel: "C1", Ts: "1"},
	}

	ignored := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, req)
	assert.Equal(t, simulationDecisionIgnore, ignored.Decision)
	assert.Equal(t, slackIngressReasonMessageWithoutMention, ignored.Reason)
	assert.Empty(t, ignored.SideEffects)

	req.Event.Text = "<@UBOT> start a session"
	req.Event.Ts = "2"
	accepted := SimulateSlackBotEvent(t.Context(), repo, nil, nil, nil, bot, req)
	assert.Equal(t, simulationDecisionCreateOrReuse, accepted.Decision)
	assert.Contains(t, accepted.SideEffects, "create_or_reuse_session")
}

func TestSlackHomeSimulationChecksSyntheticAssignment(t *testing.T) {
	ctx := t.Context()
	b := entities.NewSlackBot("selected", "test", "owner")
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(ctx, b))
	target := &simulationRepo{SlackBotRepository: repo, id: b.ID(), owner: b.UserID(), scope: b.Scope(), home: true, valid: func(bot *entities.SlackBot) bool { return bot.ID() == b.ID() }}
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: "managed", Assurance: "dm_verified", WorkspaceID: "T1", MemberID: "U1"})
	settings.SetSlackHomeChannelEnabled(true)
	home := simulationHome{localSlackHomeControl{repo: &simulationSettingsRepo{settings: settings}}, target}
	m := &simulationSessionManager{target: target, home: home}
	tags := map[string]string{"slackbot_id": "slack-home:owner", "slack_workspace_id": "T1", "slack_member_id": "U1", "slack_channel": "D1", "slack_thread_ts": "1.1", "slack_delivery_transport": "worker-rpc-v1"}
	req := &entities.RunServerRequest{UserID: "owner", Scope: entities.ScopeUser, Tags: tags}
	run := func() error { _, err := m.CreateSession(ctx, "session", req, nil); return err }
	require.NoError(t, run())
	require.False(t, req.SlackSimulation)
	for k, v := range map[string]string{"slackbot_id": "slack-home:other", "slack_member_id": "U2", "slack_workspace_id": "T2", "slack_channel": "C1", "slack_thread_ts": ""} {
		orig := tags[k]
		tags[k] = v
		require.Error(t, run(), k)
		tags[k] = orig
	}
	m.execute = true
	require.ErrorContains(t, run(), "assignment changed")
	m.execute = false
	settings.SetSlackHomeChannelEnabled(false)
	require.Error(t, run())
}
