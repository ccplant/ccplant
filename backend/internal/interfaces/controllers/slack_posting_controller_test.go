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
		SessionID: "session", Generation: 1, RuntimeTokenHash: fmt.Sprintf("%x", sha256.Sum256([]byte("test-runtime-token"))),
		Transport: repositories.SessionRouteTransportDirectRuntime, Status: entities.SessionStatusActive,
	}}
	controller := NewSlackPostingController(fake.NewSimpleClientset().CoreV1().ConfigMaps("test"),
		&slackPostingProfileRepo{profile: profile},
		&triggerSlackBotRepo{bot: bot}, routes, nil, func(context.Context, *entities.SlackBot) (string, error) {
			t.Fatal("dry-run attempted to read the bot token")
			return "", nil
		}, nil)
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

	config.SetSlackPosting(&entities.SlackPostingPolicy{SlackBotID: bot.ID(), AllowedChannelIDs: []string{"C9999"}})
	profile.SetConfig(config)
	for _, payload := range []string{`{"channel":"C0123"}`, `{"channel":"C9999"}`} {
		_, err := post("dry_run=true", payload)
		require.ErrorIs(t, err, echo.ErrForbidden)
	}
}

type slackPostingProfileRepo struct {
	repositories.SessionProfileRepository
	profile *entities.SessionProfile
}

func (r *slackPostingProfileRepo) Get(_ context.Context, id string) (*entities.SessionProfile, error) {
	if id != r.profile.ID() {
		return nil, nil
	}
	return r.profile, nil
}
