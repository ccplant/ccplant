package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type concurrentTeamConfigRepo struct {
	active atomic.Int32
	max    atomic.Int32
}

func (r *concurrentTeamConfigRepo) FindByTeamID(_ context.Context, teamID string) (*entities.TeamConfig, error) {
	active := r.active.Add(1)
	defer r.active.Add(-1)
	for {
		current := r.max.Load()
		if active <= current || r.max.CompareAndSwap(current, active) {
			break
		}
	}
	time.Sleep(25 * time.Millisecond)
	team := entities.NewTeamConfig(teamID, nil, nil)
	team.SetPrincipalID("principal-" + teamID)
	return team, nil
}
func (*concurrentTeamConfigRepo) Save(context.Context, *entities.TeamConfig) error { return nil }
func (*concurrentTeamConfigRepo) Delete(context.Context, string) error             { return nil }
func (*concurrentTeamConfigRepo) Exists(context.Context, string) (bool, error)     { return true, nil }
func (*concurrentTeamConfigRepo) List(context.Context) ([]*entities.TeamConfig, error) {
	return nil, nil
}
func (*concurrentTeamConfigRepo) ListRelevant(context.Context, []entities.GitHubTeamMembership, string) ([]*entities.TeamConfig, error) {
	return nil, nil
}

func TestGetUserInfoIncludesPrincipalID(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)

	user := entities.NewGitHubUser(
		entities.UserID("6f87bb4e-a1e6-4df9-92fe-40f18bde430d"),
		"alice",
		"alice@example.com",
		entities.NewGitHubUserInfo(1, "alice", "Alice", "alice@example.com", "", "", ""),
	)
	ctx.Set("internal_user", user)

	require.NoError(t, NewUserController().GetUserInfo(ctx))
	require.Equal(t, http.StatusOK, rec.Code)

	var response UserInfoResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Equal(t, string(user.ID()), response.PrincipalID)
	require.Equal(t, "alice", response.Username)
}

func TestGetUserInfoLoadsTeamPrincipalsConcurrentlyInStableOrder(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	user := entities.NewGitHubUser(entities.UserID("user-a"), "alice", "", nil)
	user.SetResolvedTeamIDs([]string{"team-a", "team-b", "team-c"})
	ctx.Set("internal_user", user)
	repo := &concurrentTeamConfigRepo{}

	require.NoError(t, NewUserController(repo).GetUserInfo(ctx))
	require.Greater(t, repo.max.Load(), int32(1))
	var response UserInfoResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Equal(t, []UserTeamResponse{
		{TeamID: "team-a", PrincipalID: "principal-team-a", Name: "team-a"},
		{TeamID: "team-b", PrincipalID: "principal-team-b", Name: "team-b"},
		{TeamID: "team-c", PrincipalID: "principal-team-c", Name: "team-c"},
	}, response.TeamPrincipals)
}

func TestOwnerAuthorizationDoesNotNormalizePrincipalID(t *testing.T) {
	principalID := "acme-platform"
	user := entities.NewGitHubUser(
		entities.UserID(principalID),
		"alice",
		"alice@example.com",
		entities.NewGitHubUserInfo(1, "alice", "Alice", "alice@example.com", "", "", ""),
	)
	user.SetGitHubInfo(user.GitHubInfo(), []entities.GitHubTeamMembership{{Organization: "acme", TeamSlug: "platform"}})

	credentials := NewCredentialsController(nil)
	settings := NewSettingsController(nil, nil)
	require.True(t, credentials.canAccess(user, principalID))
	require.True(t, credentials.canModify(user, principalID))
	require.True(t, settings.canAccess(user, principalID))
	require.True(t, settings.canModify(user, principalID))
	require.True(t, credentials.canAccess(user, "acme/platform"))
	require.True(t, settings.canAccess(user, "acme/platform"))

	// A principal that normalizes to the team name must not gain team access.
	user.SetGitHubInfo(user.GitHubInfo(), nil)
	require.False(t, credentials.canAccess(user, "acme/platform"))
	require.False(t, credentials.canModify(user, "acme/platform"))
	require.False(t, settings.canAccess(user, "acme/platform"))
	require.False(t, settings.canModify(user, "acme/platform"))
}
