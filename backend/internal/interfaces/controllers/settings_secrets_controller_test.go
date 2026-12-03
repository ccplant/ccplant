package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestListSecretsDecodesTeamNameSlash(t *testing.T) {
	repo := newMockSettingsRepository()
	require.NoError(t, repo.Save(context.Background(), entities.NewSettings("ccplant/developers")))

	user := createTestUser("member", false)
	user.SetGitHubInfo(&entities.GitHubUserInfo{}, []entities.GitHubTeamMembership{{
		Organization: "ccplant",
		TeamSlug:     "developers",
	}})

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/settings/ccplant%2Fdevelopers/secrets", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name")
	ctx.SetParamValues("ccplant\x01developers")
	ctx.Set("internal_user", user)

	require.NoError(t, NewSettingsController(repo, nil).ListSecrets(ctx))
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"secrets":[]}`, rec.Body.String())
}

func TestValidateSecretSettingFileProjectionUsesSessionFilePathRules(t *testing.T) {
	values := map[string]string{"credential": "secret"}

	for _, test := range []struct {
		path string
		want string
	}{
		{path: ".config/service/credential", want: "/home/agentapi/.config/service/credential"},
		{path: "/home/agentapi/.config/service/credential", want: "/home/agentapi/.config/service/credential"},
		{path: "/tmp/service-credential", want: "/tmp/service-credential"},
		{path: "/opt/service/credential", want: "/opt/service/credential"},
	} {
		t.Run(test.path, func(t *testing.T) {
			projections := []entities.SecretProjection{{
				Key: "credential", Type: "file", Path: test.path, Permissions: "0600",
			}}
			require.NoError(t, validateSecretSetting(values, projections))
			require.Equal(t, test.want, projections[0].Path)
		})
	}

	for _, path := range []string{"", "/", "../credential", "config/../credential", "/tmp/../credential"} {
		t.Run("invalid "+path, func(t *testing.T) {
			require.ErrorContains(t, validateSecretSetting(values, []entities.SecretProjection{{
				Key: "credential", Type: "file", Path: path, Permissions: "0600",
			}}), "invalid secret file path")
		})
	}
}

func TestCreateSecretNormalizesRelativeFilePath(t *testing.T) {
	repo := newMockSettingsRepository()
	user := createTestUser("alice", false)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/settings/alice/secrets", strings.NewReader(`{
		"name":"service credential",
		"values":{"credential":"secret-value"},
		"projections":[{"key":"credential","type":"file","path":".config/service/credential","permissions":"0600"}]
	}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name")
	ctx.SetParamValues("alice")
	ctx.Set("internal_user", user)

	require.NoError(t, NewSettingsController(repo, nil).CreateSecret(ctx))
	require.Equal(t, http.StatusCreated, rec.Code)
	var response secretSettingResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Equal(t, "service credential", response.Name)
	require.Equal(t, []string{"credential"}, response.Keys)
	require.Equal(t, []entities.SecretProjection{{
		Key: "credential", Type: "file", Path: "/home/agentapi/.config/service/credential", Permissions: "0600",
	}}, response.Projections)
	require.NotContains(t, rec.Body.String(), "secret-value")
}
