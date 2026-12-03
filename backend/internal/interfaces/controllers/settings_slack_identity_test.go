package controllers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

type slackChallengeStub struct{ memberID, code string }

func (s *slackChallengeStub) SendSlackIdentityChallenge(memberID, code string) error {
	s.memberID, s.code = memberID, code
	return nil
}
func (*slackChallengeStub) ManagedSlackWorkspaceID() (string, error) { return "T12345", nil }

func TestSlackIdentityDMChallengeIsSingleUseAndWriteOnly(t *testing.T) {
	repo := newMockSettingsRepository()
	controller := NewSettingsController(repo, nil)
	challenger := &slackChallengeStub{}
	controller.SetSlackIdentityChallenger(challenger)
	controller.SetSlackIdentityChallengeRequired(true)
	e := echo.New()

	beginBody, _ := json.Marshal(map[string]string{"member_id": "U12345"})
	beginReq := httptest.NewRequest(http.MethodPost, "/settings/user-1/slack-identity/challenge", bytes.NewReader(beginBody))
	beginReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	beginRec := httptest.NewRecorder()
	beginCtx := e.NewContext(beginReq, beginRec)
	beginCtx.SetParamNames("name")
	beginCtx.SetParamValues("user-1")
	beginCtx.Set("internal_user", createTestUser("user-1", false))
	require.NoError(t, controller.BeginSlackIdentityChallenge(beginCtx))
	require.Equal(t, http.StatusAccepted, beginRec.Code)
	require.Equal(t, "U12345", challenger.memberID)
	require.Len(t, challenger.code, 6)
	require.NotContains(t, beginRec.Body.String(), challenger.code)
	require.NotContains(t, strings.ToLower(beginRec.Body.String()), "hash")

	verifyBody, _ := json.Marshal(map[string]string{"code": challenger.code})
	verifyReq := httptest.NewRequest(http.MethodPost, "/settings/user-1/slack-identity/verify", bytes.NewReader(verifyBody))
	verifyReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	verifyRec := httptest.NewRecorder()
	verifyCtx := e.NewContext(verifyReq, verifyRec)
	verifyCtx.SetParamNames("name")
	verifyCtx.SetParamValues("user-1")
	verifyCtx.Set("internal_user", createTestUser("user-1", false))
	require.NoError(t, controller.VerifySlackIdentityChallenge(verifyCtx))
	require.Equal(t, http.StatusOK, verifyRec.Code)
	settings, err := repo.FindByName(verifyReq.Context(), "user-1")
	require.NoError(t, err)
	require.Nil(t, settings.SlackChallenge())
	require.Equal(t, "dm_verified", settings.SlackIdentity().Assurance)
	require.Equal(t, "T12345", settings.SlackIdentity().WorkspaceID)
	encodedResponse := strings.ToLower(verifyRec.Body.String())
	require.NotContains(t, encodedResponse, "attempts_remaining")
	require.NotContains(t, encodedResponse, "\"hash\"")
	require.NotContains(t, encodedResponse, "\"salt\"")

	replayReq := httptest.NewRequest(http.MethodPost, "/settings/user-1/slack-identity/verify", bytes.NewReader(verifyBody))
	replayReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	replayCtx := e.NewContext(replayReq, httptest.NewRecorder())
	replayCtx.SetParamNames("name")
	replayCtx.SetParamValues("user-1")
	replayCtx.Set("internal_user", createTestUser("user-1", false))
	err = controller.VerifySlackIdentityChallenge(replayCtx)
	require.Error(t, err)
	require.Equal(t, http.StatusConflict, err.(*echo.HTTPError).Code)
}

func TestSlackIdentityDMChallengeIsDisabledByDefault(t *testing.T) {
	controller := NewSettingsController(newMockSettingsRepository(), nil)
	e := echo.New()
	body, _ := json.Marshal(map[string]string{"member_id": "U12345"})
	req := httptest.NewRequest(http.MethodPost, "/settings/user-1/slack-identity/challenge", bytes.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name")
	ctx.SetParamValues("user-1")
	ctx.Set("internal_user", createTestUser("user-1", false))

	err := controller.BeginSlackIdentityChallenge(ctx)
	require.Error(t, err)
	require.Equal(t, http.StatusConflict, err.(*echo.HTTPError).Code)
}
