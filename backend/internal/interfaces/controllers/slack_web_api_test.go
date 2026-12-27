package controllers

import (
	"crypto/sha256"
	"fmt"
	"io"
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

type slackWebAPITestTransport func(*http.Request) (*http.Response, error)

func (f slackWebAPITestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSlackWebAPIProxy(t *testing.T) {
	const token = "xoxb-test-broker-token"
	const form = "filename=test.html&length=10"
	const upstream = `{"ok":true,"upload_url":"https://files.slack.com/upload/test","file_id":"F123"}`
	settings := entities.NewSettings("alice")
	settings.SetSecretSettings([]entities.SecretSetting{{
		ID: "secret", Tags: []string{entities.SlackPostingSecretTag},
		Values: map[string]string{entities.SlackPostingSecretKey: token},
	}})
	profile := entities.NewSessionProfile("profile", "Test", "alice")
	cfg := profile.Config()
	cfg.SetSlackPosting(&entities.SlackPostingPolicy{SecretID: "secret", AllowWebAPI: true})
	profile.SetConfig(cfg)
	routes := &runtimeRouteRepo{route: &repositories.SessionRoute{
		SessionID: "session", UserID: "alice", Scope: "user", Generation: 1, RuntimeTokenHash: fmt.Sprintf("%x", sha256.Sum256([]byte("test-runtime-token"))),
		Transport: repositories.SessionRouteTransportDirectRuntime, Status: entities.SessionStatusActive,
	}}
	controller := NewSlackPostingController(fake.NewSimpleClientset().CoreV1().ConfigMaps("test"),
		&slackPostingProfileRepo{profile: profile}, nil, routes, nil, nil, nil,
		secretSettingsRepoStub{byName: map[string]*entities.Settings{"alice": settings}})
	require.NoError(t, controller.bind(t.Context(), "session", "alice", entities.StartRequest{Scope: entities.ScopeUser}, profile))

	client := slackPostingHTTPClient
	t.Cleanup(func() { slackPostingHTTPClient = client })
	calls := 0
	slackPostingHTTPClient = &http.Client{Transport: slackWebAPITestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "https://slack.com/api/files.getUploadURLExternal?example=a&example=b", r.URL.String())
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
		require.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.Equal(t, form, string(body))
		return &http.Response{
			StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(upstream)),
			Header: http.Header{"Content-Type": {"application/json"}, "X-Slack-Req-Id": {"request-id"}},
		}, nil
	})}
	invoke := func() (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest(http.MethodPost, "/slack?generation=1&example=a&example=b", strings.NewReader(form))
		req.Header.Set("Authorization", "Bearer test-runtime-token")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		c := echo.New().NewContext(req, recorder)
		c.SetParamNames("sessionId", "method")
		c.SetParamValues("session", "files.getUploadURLExternal")
		return recorder, controller.Proxy(c)
	}
	recorder, err := invoke()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, upstream, recorder.Body.String())
	require.Equal(t, "request-id", recorder.Header().Get("X-Slack-Req-Id"))

	cfg.SetSlackPosting(&entities.SlackPostingPolicy{SecretID: "secret", AllowedChannelIDs: []string{"C0123"}})
	profile.SetConfig(cfg)
	_, err = invoke()
	require.ErrorIs(t, err, echo.ErrForbidden)
	require.Equal(t, 1, calls)
}
