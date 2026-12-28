package controllers

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSlackPostingDryRunRecordsAndEnforcesProfile(t *testing.T) {
	const channel = "C0123"
	bot := entities.NewSlackBot("bot", "Test", "alice")
	profile := entities.NewSessionProfile("profile", "Test", "alice")
	config := profile.Config()
	config.SetSlackPosting(&entities.SlackPostingPolicy{SlackBotID: bot.ID(), AllowedChannelIDs: []string{channel}})
	profile.SetConfig(config)
	routes := &runtimeRouteRepo{route: &repositories.SessionRoute{
		SessionID: "session", UserID: "alice", Scope: "user", Generation: 1, RuntimeTokenHash: fmt.Sprintf("%x", sha256.Sum256([]byte("test-runtime-token"))),
		Transport: repositories.SessionRouteTransportDirectRuntime, Status: entities.SessionStatusActive,
	}}
	controller := NewSlackPostingController(fake.NewSimpleClientset().CoreV1().ConfigMaps("test"),
		&slackPostingProfileRepo{profile: profile},
		&triggerSlackBotRepo{bot: bot}, routes, nil, func(context.Context, *entities.SlackBot) (string, error) {
			t.Fatal("dry-run attempted to read the bot token")
			return "", nil
		}, nil, nil)
	require.NoError(t, controller.bind(t.Context(), "session", "alice", entities.StartRequest{Scope: entities.ScopeUser}, profile))
	e := echo.New()
	invoke := func(method, path, payload string) (echo.Context, *httptest.ResponseRecorder) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer test-runtime-token")
		res := httptest.NewRecorder()
		c := e.NewContext(req, res)
		c.SetParamNames("sessionId")
		c.SetParamValues("session")
		return c, res
	}
	post := func(query, payload string) (*httptest.ResponseRecorder, error) {
		c, res := invoke(http.MethodPost, "/slack?generation=1&"+query, payload)
		return res, controller.Post(c)
	}

	res, err := post("dry_run=true", `{"channel":"C0123","blocks":[{"type":"divider"}]}`)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.Code)
	id := res.Header().Get("X-CCPlant-Slack-Delivery-ID")
	require.NotEmpty(t, id)
	c, read := invoke(http.MethodGet, "/delivery?generation=1", "")
	c.SetParamNames("sessionId", "deliveryId")
	c.SetParamValues("session", id)
	require.NoError(t, controller.Get(c))
	require.Contains(t, read.Body.String(), `"status":"dry_run"`)
	require.Contains(t, read.Body.String(), `"slackbot_id":"bot"`)

	for _, payload := range []string{
		`{"channel":"C0123","channel":"C9999"}`,
		`{"channel":"C0123","token":"test"}`,
		`{"channel":"C0123","Channel":"C9999"}`,
	} {
		_, err := post("dry_run=true", payload)
		require.ErrorIs(t, err, echo.ErrBadRequest)
	}
	_, err = post("dry_run=ture", `{"channel":"C0123"}`)
	require.Error(t, err)

	routes.route.UserID = "mallory"
	require.ErrorIs(t, controller.Get(c), echo.ErrForbidden)
	routes.route.UserID = "alice"
	profile.SetVersion(profile.Version() + 1)
	require.ErrorIs(t, controller.Get(c), echo.ErrForbidden)
	_, err = post("dry_run=true", `{"channel":"C0123"}`)
	require.ErrorIs(t, err, echo.ErrForbidden)
	config.SetSlackPosting(&entities.SlackPostingPolicy{SlackBotID: bot.ID(), AllowedChannelIDs: []string{"C9999"}})
	profile.SetConfig(config)
	for _, payload := range []string{`{"channel":"C0123"}`, `{"channel":"C9999"}`} {
		_, err := post("dry_run=true", payload)
		require.ErrorIs(t, err, echo.ErrForbidden)
	}

	config.SetSlackPosting(&entities.SlackPostingPolicy{SlackBotID: bot.ID()})
	profile.SetConfig(config)
	_, err = post("dry_run=true", `{"channel":"C9999"}`)
	require.ErrorIs(t, err, echo.ErrForbidden)
}

type slackPostingProfileRepo struct {
	repositories.SessionProfileRepository
	profile *entities.SessionProfile
}

func TestSlackPostingOmittedBotAndChannels(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Test", "alice")
	cfg := profile.Config()
	policy := &entities.SlackPostingPolicy{}
	require.NoError(t, policy.Validate())
	cfg.SetSlackPosting(policy)
	profile.SetConfig(cfg)
	routes := &runtimeRouteRepo{route: &repositories.SessionRoute{
		SessionID: "session", UserID: "alice", Scope: "user", Generation: 1, RuntimeTokenHash: fmt.Sprintf("%x", sha256.Sum256([]byte("test-runtime-token"))),
		Transport: repositories.SessionRouteTransportDirectRuntime, Status: entities.SessionStatusActive,
	}}
	controller := NewSlackPostingController(fake.NewSimpleClientset().CoreV1().ConfigMaps("test"),
		&slackPostingProfileRepo{profile: profile}, nil, routes, nil,
		func(_ context.Context, bot *entities.SlackBot) (string, error) {
			require.Nil(t, bot)
			return "xoxb-fixture-token", nil
		}, nil, nil)
	require.NoError(t, controller.bind(t.Context(), "session", "alice", entities.StartRequest{Scope: entities.ScopeUser}, profile))

	e := echo.New()
	post := func(channel string) error {
		req := httptest.NewRequest(http.MethodPost, "/slack?generation=1&dry_run=true", strings.NewReader(fmt.Sprintf(`{"channel":%q}`, channel)))
		req.Header.Set("Authorization", "Bearer test-runtime-token")
		c := e.NewContext(req, httptest.NewRecorder())
		c.SetParamNames("sessionId")
		c.SetParamValues(routes.route.SessionID)
		return controller.Post(c)
	}
	require.NoError(t, post("C0123"))
	require.NoError(t, post("C9999"))

	policy.SlackBotID = entities.DefaultSlackPostingBotID
	policy.AllowedChannelIDs = []string{"C0123"}
	cfg.SetSlackPosting(policy)
	profile.SetConfig(cfg)
	// Changed policies invalidate the previous binding, even for an allowed channel.
	require.ErrorIs(t, post("C0123"), echo.ErrForbidden)
	routes.route.SessionID = "restricted"
	require.NoError(t, controller.bind(t.Context(), routes.route.SessionID, "alice", entities.StartRequest{Scope: entities.ScopeUser}, profile))
	require.NoError(t, post("C0123"))
	require.ErrorIs(t, post("C9999"), echo.ErrForbidden)
}

func (r *slackPostingProfileRepo) Get(_ context.Context, id string) (*entities.SessionProfile, error) {
	if id != r.profile.ID() {
		return nil, nil
	}
	return r.profile, nil
}

func TestSlackPostingProfileCredentials(t *testing.T) {
	const token = "xoxb-fixture-token"
	profile := entities.NewSessionProfile("profile", "Test", "alice")
	settings := entities.NewSettings("alice")
	settings.SetSecretSettings([]entities.SecretSetting{{
		ID: "secret", Tags: []string{entities.SlackPostingSecretTag},
		Values: map[string]string{entities.SlackPostingSecretKey: token},
	}})
	controller := NewSlackPostingController(fake.NewSimpleClientset().CoreV1().ConfigMaps("test"),
		nil, nil, nil, nil, func(_ context.Context, bot *entities.SlackBot) (string, error) {
			require.Nil(t, bot)
			return token, nil
		}, nil, secretSettingsRepoStub{byName: map[string]*entities.Settings{"alice": settings}})
	ctx := t.Context()
	cfg := profile.Config()
	policy := &entities.SlackPostingPolicy{SecretID: "secret", AllowedChannelIDs: []string{"C0123"}}
	cfg.SetSlackPosting(policy)
	profile.SetConfig(cfg)
	require.NoError(t, controller.bind(ctx, "secret-session", "alice", entities.StartRequest{Scope: entities.ScopeUser}, profile))
	require.ErrorIs(t, controller.bind(ctx, "other-user", "bob", entities.StartRequest{Scope: entities.ScopeUser}, profile), echo.ErrForbidden)
	require.ErrorIs(t, controller.bind(ctx, "team-session", "alice", entities.StartRequest{Scope: entities.ScopeTeam}, profile), echo.ErrForbidden)

	grant := slackPostingGrant{Principal: "alice", SettingsOwner: "alice", Policy: policy}
	got, err := controller.profileToken(ctx, grant, profile)
	require.NoError(t, err)
	require.Equal(t, token, got)
	cfg.SetSettingsTeamID("other-team")
	profile.SetConfig(cfg)
	_, err = controller.profileToken(ctx, grant, profile)
	require.ErrorIs(t, err, echo.ErrForbidden)
	cfg.SetSettingsTeamID("")
	profile.SetConfig(cfg)
	settings.SetSecretSettings(nil)
	_, err = controller.profileToken(ctx, grant, profile)
	require.ErrorIs(t, err, echo.ErrForbidden)

	cfg.SetSlackPosting(&entities.SlackPostingPolicy{SlackBotID: entities.DefaultSlackPostingBotID, AllowedChannelIDs: []string{"C0123"}})
	profile.SetConfig(cfg)
	require.NoError(t, controller.bind(ctx, "default-session", "alice", entities.StartRequest{Scope: entities.ScopeUser}, profile))
}
