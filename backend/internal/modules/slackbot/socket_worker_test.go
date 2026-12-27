package slackbot

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/slack-go/slack/slackevents"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type managedWorkspaceReporterStub struct {
	workspaceID string
	err         error
}

func (r *managedWorkspaceReporterStub) RegisterManagedSlackWorkspace(_ context.Context, workspaceID string) error {
	r.workspaceID = workspaceID
	return r.err
}

func TestSocketWorkerReportsAuthenticatedManagedWorkspace(t *testing.T) {
	reporter := &managedWorkspaceReporterStub{}
	worker := NewSlackSocketWorkerWithTokens(defaultBotKey, "xapp-test", "xoxb-test", nil, nil).
		WithManagedSlackWorkspaceReporter(reporter)

	require.NoError(t, worker.reportManagedWorkspace(t.Context(), " T12345 "))
	require.Equal(t, "T12345", reporter.workspaceID)
	reporter.err = errors.New("registration failed")
	require.ErrorContains(t, worker.reportManagedWorkspace(t.Context(), "T12345"), "registration failed")
	require.Error(t, worker.reportManagedWorkspace(t.Context(), ""))
}

func TestSocketWorkerAndSimulationShareMentionIngress(t *testing.T) {
	bot := newDirectSimulationBot("bot-1", "production", "owner")
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	manager := &mockSessionManager{}
	handler := NewSlackBotEventHandler(repo, manager, "simulation-secret", "bot-token", &simulationSlackClient{}, "", false, nil)
	handler.synchronous = true
	worker := NewSlackSocketWorkerWithTokens(bot.ID(), "xapp-test", "xoxb-test", nil, handler)
	worker.botUserID = "UBOT"

	deliver := func(ts, text string) {
		t.Helper()
		inner := json.RawMessage(`{"type":"message","user":"U1","text":` + mustJSONText(t, text) + `,"channel":"C1","ts":"` + ts + `"}`)
		worker.processEventsAPIEvent(socketContext(t.Context(), "T1", bot.ID(), "UBOT", worker.botToken), slackevents.EventsAPIEvent{
			Type:   slackevents.CallbackEvent,
			TeamID: "T1",
			Data:   &slackevents.EventsAPICallbackEvent{Type: slackevents.CallbackEvent, TeamID: "T1", InnerEvent: &inner},
		})
	}

	deliver("1", "start a session")
	assert.Equal(t, 0, manager.createdCount())

	deliver("2", "<@UBOT> start a session")
	assert.Equal(t, 1, manager.createdCount())
}

func TestSocketWorkerDropsAuthenticatedBotMessageWithoutBotID(t *testing.T) {
	client := &simulationSlackClient{}
	handler := NewSlackBotEventHandler(newMockSlackBotRepository(), &mockSessionManager{}, "simulation-secret", "bot-token", client, "", false, nil)
	payload := SlackPayload{Type: "event_callback", TeamID: "T1", Event: &SlackEvent{
		Type: "message", User: "UBOT", Text: "warning posted by this bot", Channel: "D1", Ts: "1",
	}}

	reason, err := processSlackEventPayload(t.Context(), slackBotDefaultID, "UBOT", payload, handler)
	require.NoError(t, err)
	require.Equal(t, slackIngressReasonSelfMessage, reason)
	require.Empty(t, client.posts, "self-authored messages must not reach unmatched-bot warning handling")
}

func mustJSONText(t *testing.T, value string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return string(raw)
}
