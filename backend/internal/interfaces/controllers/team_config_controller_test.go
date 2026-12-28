package controllers

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type teamConfigControllerRepo struct {
	teams map[string]*entities.TeamConfig
}

func (r *teamConfigControllerRepo) Save(_ context.Context, team *entities.TeamConfig) error {
	if team.PrincipalID() == "" {
		principalID, err := entities.NewTeamPrincipalID()
		if err != nil {
			return err
		}
		team.SetPrincipalID(principalID)
	}
	r.teams[team.TeamID()] = team
	return nil
}

func (r *teamConfigControllerRepo) FindByTeamID(_ context.Context, teamID string) (*entities.TeamConfig, error) {
	team, ok := r.teams[teamID]
	if !ok {
		return nil, errors.New("not found")
	}
	return team, nil
}

func (r *teamConfigControllerRepo) Delete(_ context.Context, teamID string) error {
	delete(r.teams, teamID)
	return nil
}

func (r *teamConfigControllerRepo) Exists(_ context.Context, teamID string) (bool, error) {
	_, ok := r.teams[teamID]
	return ok, nil
}

func (r *teamConfigControllerRepo) List(_ context.Context) ([]*entities.TeamConfig, error) {
	teams := make([]*entities.TeamConfig, 0, len(r.teams))
	for _, team := range r.teams {
		teams = append(teams, team)
	}
	return teams, nil
}
func (r *teamConfigControllerRepo) ListRelevant(context.Context, []entities.GitHubTeamMembership, string) ([]*entities.TeamConfig, error) {
	return r.List(context.Background())
}

func TestTeamConfigControllerCreateRequiresAuthentication(t *testing.T) {
	controller := NewTeamConfigController(&teamConfigControllerRepo{teams: map[string]*entities.TeamConfig{}})
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/teams", bytes.NewBufferString(`{"name":"platform"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx := e.NewContext(req, httptest.NewRecorder())
	ctx.Set("authz_context", &auth.AuthorizationContext{TeamScope: auth.TeamScopeAuth{}})

	err := controller.Create(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.Code)
}

func TestTeamConfigControllerCreateAndListAsRegularUser(t *testing.T) {
	repo := &teamConfigControllerRepo{teams: map[string]*entities.TeamConfig{}}
	controller := NewTeamConfigController(repo)
	e := echo.New()
	authz := &auth.AuthorizationContext{User: entities.NewUser("user-1", entities.UserTypeRegular, "alice")}

	req := httptest.NewRequest(http.MethodPost, "/teams", bytes.NewBufferString(`{"name":"Platform / コア"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(req, recorder)
	authenticateTeamRequest(t, ctx, authz.User)
	require.NoError(t, controller.Create(ctx))
	require.Equal(t, http.StatusCreated, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"team_id":"team-`)
	require.Contains(t, recorder.Body.String(), `"principal_id":"team-`)
	require.Contains(t, recorder.Body.String(), `"name":"Platform / コア"`)

	listRecorder := httptest.NewRecorder()
	listCtx := e.NewContext(httptest.NewRequest(http.MethodGet, "/teams", nil), listRecorder)
	authenticateTeamRequest(t, listCtx, authz.User)
	require.NoError(t, controller.List(listCtx))
	require.Contains(t, listRecorder.Body.String(), `"name":"Platform / コア"`)

	duplicateRecorder := httptest.NewRecorder()
	duplicateCtx := e.NewContext(httptest.NewRequest(http.MethodPost, "/teams", bytes.NewBufferString(`{"name":"Platform / コア"}`)), duplicateRecorder)
	duplicateCtx.Request().Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	authenticateTeamRequest(t, duplicateCtx, authz.User)
	err := controller.Create(duplicateCtx)
	require.Error(t, err)
	require.Equal(t, http.StatusConflict, err.(*echo.HTTPError).Code)
	require.Len(t, repo.teams, 1)
}

func TestTeamConfigControllerListIncludesTeamBoundToGitHubTeam(t *testing.T) {
	team := entities.NewTeamConfig("team-01ARZ3NDEKTSV4RRFFQ69G5FAV", nil, nil)
	team.SetPrincipalID(team.TeamID())
	team.SetName("Platform")
	team.SetExternalTeams([]entities.ExternalTeamBinding{{Organization: "Example", TeamSlug: "Platform"}})
	repo := &teamConfigControllerRepo{teams: map[string]*entities.TeamConfig{team.TeamID(): team}}
	controller := NewTeamConfigController(repo)
	e := echo.New()
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetGitHubInfo(entities.NewGitHubUserInfo(1, "alice", "", "", "", "", ""), []entities.GitHubTeamMembership{{Organization: "example", TeamSlug: "platform"}})
	authz := &auth.AuthorizationContext{User: user}

	recorder := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/teams", nil), recorder)
	authenticateTeamRequest(t, ctx, authz.User)
	require.NoError(t, controller.List(ctx))
	require.Contains(t, recorder.Body.String(), `"name":"Platform"`)
}

func TestTeamConfigControllerRenameAndDelete(t *testing.T) {
	team := entities.NewTeamConfig("team-01ARZ3NDEKTSV4RRFFQ69G5FAV", nil, nil)
	team.SetPrincipalID(team.TeamID())
	team.SetName("Before")
	team.SetOwnerIDs([]string{"user-1"})
	repo := &teamConfigControllerRepo{teams: map[string]*entities.TeamConfig{team.TeamID(): team}}
	controller := NewTeamConfigController(repo)
	e := echo.New()
	authz := &auth.AuthorizationContext{User: entities.NewUser("user-1", entities.UserTypeRegular, "alice")}

	renameRecorder := httptest.NewRecorder()
	renameCtx := e.NewContext(httptest.NewRequest(http.MethodPatch, "/teams/"+team.TeamID(), bytes.NewBufferString(`{"name":"After"}`)), renameRecorder)
	renameCtx.SetParamNames("team")
	renameCtx.SetParamValues(team.TeamID())
	renameCtx.Request().Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	authenticateTeamRequest(t, renameCtx, authz.User)
	require.NoError(t, controller.Rename(renameCtx))
	require.Equal(t, "After", team.Name())

	deleteRecorder := httptest.NewRecorder()
	deleteCtx := e.NewContext(httptest.NewRequest(http.MethodDelete, "/teams/"+team.TeamID(), nil), deleteRecorder)
	deleteCtx.SetParamNames("team")
	deleteCtx.SetParamValues(team.TeamID())
	authenticateTeamRequest(t, deleteCtx, authz.User)
	require.NoError(t, controller.Delete(deleteCtx))
	require.Equal(t, http.StatusNoContent, deleteRecorder.Code)
	require.Empty(t, repo.teams)
}

func TestTeamConfigControllerUpdateRequiresExternalTeamMembership(t *testing.T) {
	team := entities.NewTeamConfig("team-test", nil, nil)
	team.SetPrincipalID(team.TeamID())
	team.SetOwnerIDs([]string{"owner"})
	repo := &teamConfigControllerRepo{teams: map[string]*entities.TeamConfig{team.TeamID(): team}}
	controller := NewTeamConfigController(repo)
	e := echo.New()

	owner := entities.NewUser("owner", entities.UserTypeRegular, "owner")
	authz := &auth.AuthorizationContext{User: owner}
	req := httptest.NewRequest(http.MethodPut, "/teams/team-test/config", bytes.NewBufferString(`{"github_teams":["example/platform"]}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx := e.NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("team")
	ctx.SetParamValues(team.TeamID())
	authenticateTeamRequest(t, ctx, authz.User)
	err := controller.Update(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.Code)

	owner.SetGitHubInfo(entities.NewGitHubUserInfo(1, "owner", "", "", "", "", ""),
		[]entities.GitHubTeamMembership{{Organization: "example", TeamSlug: "platform"}})
	recorder := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/teams/team-test/config", bytes.NewBufferString(`{"github_teams":["example/platform"]}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx = e.NewContext(req, recorder)
	ctx.SetParamNames("team")
	ctx.SetParamValues(team.TeamID())
	authenticateTeamRequest(t, ctx, authz.User)
	require.NoError(t, controller.Update(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)
}

func TestOwnedTeamAccess(t *testing.T) {
	team := entities.NewTeamConfig("team-test", nil, nil)
	team.SetOwnerIDs([]string{"creator"})
	creator := &auth.AuthorizationContext{User: entities.NewUser("creator", entities.UserTypeRegular, "creator")}
	member := &auth.AuthorizationContext{
		User:      entities.NewUser("member", entities.UserTypeRegular, "member"),
		TeamScope: auth.TeamScopeAuth{Teams: []string{team.TeamID()}},
	}
	require.True(t, canManageTeam(creator, team))
	require.True(t, canAccessTeamConfig(member, team))
	require.False(t, canManageTeam(member, team))
	require.False(t, canManageTeam(creator, entities.NewTeamConfig("other-team", nil, nil)))
}

func TestTeamMembershipResponseIncludesOwnersAcrossSyncs(t *testing.T) {
	team := entities.NewTeamConfig("team-test", nil, nil)
	team.SetOwnerIDs([]string{"creator"})
	snapshot := &entities.TeamMembershipSnapshot{}
	initial := membershipResponse(team, snapshot)
	require.Len(t, initial.Members, 1)
	require.Equal(t, "creator", initial.Members[0].PrincipalID)
	require.Equal(t, "admin", initial.Members[0].Role)
	require.Equal(t, "never", initial.Sync.Status)

	snapshot.Members = []entities.TeamMember{
		{PrincipalID: "creator", Login: "octocat"},
		{PrincipalID: "member", Login: "member"},
	}
	synced := membershipResponse(team, snapshot)
	require.Len(t, synced.Members, 2)
	require.Equal(t, "octocat", synced.Members[0].Login)
	require.Equal(t, "admin", synced.Members[0].Role)
	require.Equal(t, "member", synced.Members[1].Role)
}

func authenticateTeamRequest(t *testing.T, ctx echo.Context, user *entities.User) {
	t.Helper()
	user.SetPermissions(entities.TeamPermissions())
	authenticateSecretRequest(t, ctx, user)
}

func (r *teamConfigControllerRepo) CommitTeam(ctx context.Context, m auth.TeamMutation, t *entities.TeamConfig) error {
	if !m.Allows(ctx, m.Operation(), t) {
		return errors.New("invalid grant")
	}
	if m.Operation() == entities.PermissionTeamDelete {
		return r.Delete(ctx, t.TeamID())
	}
	return r.Save(ctx, t)
}
func canManageTeam(authz *auth.AuthorizationContext, team *entities.TeamConfig) bool {
	if len(team.OwnerIDs()) == 0 {
		return canAccessTeamConfig(authz, team)
	}
	return authz != nil && (authz.TeamScope.IsAdmin ||
		(authz.User != nil && team.IsOwner(string(authz.User.ID()))))
}

func canAccessTeamConfig(authz *auth.AuthorizationContext, team *entities.TeamConfig) bool {
	if authz == nil {
		return false
	}
	principalID := strings.TrimSpace(team.PrincipalID())
	if authz.TeamScope.IsAdmin || authz.CanAccessTeam(team.TeamID()) || (principalID != "" && authz.CanAccessTeam(principalID)) ||
		(authz.User != nil && team.IsOwner(string(authz.User.ID()))) {
		return true
	}
	for _, binding := range team.ExternalTeams() {
		for _, memberTeam := range authz.TeamScope.Teams {
			if strings.EqualFold(strings.TrimSpace(memberTeam), binding.GitHubTeam()) {
				return true
			}
		}
	}
	return false
}

func TestTeamMembershipScopeParity(t *testing.T) {
	for _, owners := range [][]string{nil, {"owner"}} {
		team := entities.NewTeamConfig("team-test", nil, nil)
		team.SetPrincipalID("team-test")
		team.SetOwnerIDs(owners)
		team.SetExternalTeams([]entities.ExternalTeamBinding{{Organization: "org", TeamSlug: "team"}})
		for _, tc := range []struct {
			id    string
			teams []string
			admin bool
		}{
			{"owner", nil, false}, {"outsider", nil, false}, {"member", []string{"team-test"}, false}, {"mapped", []string{"org/team"}, false}, {"admin", nil, true},
		} {
			user := entities.NewUser(entities.UserID(tc.id), entities.UserTypeRegular, tc.id)
			user.SetResolvedTeamIDs(tc.teams)
			if tc.admin {
				require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
			}
			ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
			authenticateSecretRequest(t, ctx, user)
			prev := auth.GetAuthorizationContext(ctx)
			_, read := auth.AuthorizeMembership[auth.MembershipRead](ctx.Request().Context(), team, nil)
			_, syncOK := auth.AuthorizeMembership[auth.MembershipSync](ctx.Request().Context(), team, nil)
			require.Equal(t, canAccessTeamConfig(prev, team), read, tc.id)
			require.Equal(t, canManageTeam(prev, team), syncOK, tc.id)
		}
	}
}
