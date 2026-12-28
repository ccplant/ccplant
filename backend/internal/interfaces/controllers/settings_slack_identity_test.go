package controllers

import (
	"context"
	"encoding/json"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/slackidentity"
)

type slackChallengeStub struct{}

func (*slackChallengeStub) ManagedSlackWorkspaceID(context.Context) (string, error) {
	return "T12345", nil
}

func TestSlackIdentityChallengeGetsMemberFromSlackDM(t *testing.T) {
	repo := newMockSettingsRepository()
	controller := NewSettingsController(repo, nil)
	controller.SetSlackIdentityChallenger(&slackChallengeStub{})
	e := echo.New()

	beginReq := httptest.NewRequest(http.MethodPost, "/settings/user-1/slack-identity/challenge", strings.NewReader(`{}`))
	beginReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	beginRec := httptest.NewRecorder()
	beginCtx := e.NewContext(beginReq, beginRec)
	beginCtx.SetParamNames("name")
	beginCtx.SetParamValues("user-1")
	authenticateSecretRequest(t, beginCtx, createTestUser("user-1", false))
	require.NoError(t, controller.BeginSlackIdentityChallenge(beginCtx))
	require.Equal(t, http.StatusAccepted, beginRec.Code)
	var response struct {
		Code        string `json:"code"`
		WorkspaceID string `json:"workspace_id"`
	}
	require.NoError(t, json.Unmarshal(beginRec.Body.Bytes(), &response))
	require.Len(t, strings.ReplaceAll(response.Code, "-", ""), 16)
	require.Equal(t, "T12345", response.WorkspaceID)
	require.NotContains(t, strings.ToLower(beginRec.Body.String()), "member_id")

	owner, err := slackidentity.Complete(beginReq.Context(), repo, "T12345", "U_FROM_SLACK", response.Code)
	require.NoError(t, err)
	require.Equal(t, "user-1", owner)
	settings, err := repo.FindByName(beginReq.Context(), owner)
	require.NoError(t, err)
	require.Nil(t, settings.SlackChallenge())
	require.Equal(t, "U_FROM_SLACK", settings.SlackIdentity().MemberID)
	require.Equal(t, "dm_verified", settings.SlackIdentity().Assurance)
	require.True(t, settings.SlackHomeChannelEnabled())

	_, err = slackidentity.Complete(beginReq.Context(), repo, "T12345", "U_FROM_SLACK", response.Code)
	require.ErrorIs(t, err, slackidentity.ErrInvalidCode)
}

func TestSlackIdentityChallengeRejectsWrongWorkspace(t *testing.T) {
	repo := newMockSettingsRepository()
	controller := NewSettingsController(repo, nil)
	controller.SetSlackIdentityChallenger(&slackChallengeStub{})
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/settings/user-1/slack-identity/challenge", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name")
	ctx.SetParamValues("user-1")
	authenticateSecretRequest(t, ctx, createTestUser("user-1", false))
	require.NoError(t, controller.BeginSlackIdentityChallenge(ctx))
	var response struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	_, err := slackidentity.Complete(req.Context(), repo, "T_OTHER", "U1", response.Code)
	require.ErrorIs(t, err, slackidentity.ErrInvalidCode)
}

func (m *mockSettingsRepository) SaveSlackIdentity(ctx context.Context, s *entities.Settings, _ auth.SlackIdentityMutation) error {
	return m.Save(ctx, s)
}
