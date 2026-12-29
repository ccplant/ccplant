package controllers_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes/fake"
)

func TestTeamCommitConflicts(t *testing.T) {
	system := context.Background()
	store, err := kvstore.NewLibSQLStore(system, "file://"+filepath.Join(t.TempDir(), "team.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	repo := repositories.NewKubernetesTeamConfigRepository(client, "test")
	settingsRepo := repositories.NewKubernetesSettingsRepository(client, "test")
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	id, err := entities.NewTeamPrincipalID()
	require.NoError(t, err)
	user.SetResolvedTeamIDs([]string{id})
	user.SetPermissions([]entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate})
	user.MarkNamedAPIToken()
	authenticate := func() context.Context {
		ec := echo.New().NewContext(httptest.NewRequest("GET", "/teams", nil), httptest.NewRecorder())
		ec.Request().Header.Set("X-API-Key", "fixture")
		require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: user})(func(echo.Context) error { return nil })(ec))
		return ec.Request().Context()
	}
	generic := authenticate()
	user.SetPermissions(entities.TeamPermissions())
	ctx := authenticate()
	for _, op := range entities.TeamPermissions() {
		target := id
		if op == entities.PermissionTeamCreate || op == entities.PermissionTeamList {
			target = ""
		}
		_, ok := auth.IssueTeamGrant(generic, op, target)
		require.False(t, ok)
	}
	team := entities.NewTeamConfig(id, nil, nil)
	team.SetPrincipalID(id)
	team.SetOwnerIDs([]string{"alice"})
	create, _ := auth.IssueTeamGrant(ctx, entities.PermissionTeamCreate, "")
	mutation, ok := create.Mutation(ctx, entities.PermissionTeamCreate, team)
	require.True(t, ok)
	require.NoError(t, repo.CommitTeam(ctx, mutation, team))
	settings, err := settingsRepo.FindByName(settingsaccess.Launch(ctx, id), id)
	require.NoError(t, err)
	require.Equal(t, id, settings.Name())
	require.NotEmpty(t, settings.SettingsRevision())
	err = repo.CommitTeam(ctx, mutation, team)
	require.True(t, apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err))
	unchanged, err := settingsRepo.FindByName(settingsaccess.Launch(ctx, id), id)
	require.NoError(t, err)
	require.Equal(t, settings.SettingsRevision(), unchanged.SettingsRevision())
	initial, err := repo.FindByTeamID(ctx, id)
	require.NoError(t, err)
	grant, _ := auth.IssueTeamGrant(ctx, entities.PermissionTeamDelete, id)
	stale, ok := grant.Mutation(ctx, entities.PermissionTeamDelete, initial)
	require.True(t, ok)
	require.NoError(t, repo.Delete(system, id))
	require.NoError(t, repo.Save(system, team))
	require.True(t, apierrors.IsConflict(repo.CommitTeam(ctx, stale, initial)))
	current, err := repo.FindByTeamID(ctx, id)
	require.NoError(t, err)
	rename, _ := auth.IssueTeamGrant(ctx, entities.PermissionTeamRename, id)
	change, ok := rename.Mutation(ctx, entities.PermissionTeamRename, current)
	require.True(t, ok)
	team.SetRevision(current.Revision())
	team.SetOwnerIDs([]string{"bob"})
	require.NoError(t, repo.Save(system, team))
	current.SetName("stale")
	require.True(t, apierrors.IsConflict(repo.CommitTeam(ctx, change, current)))
	persisted, err := repo.FindByTeamID(system, id)
	require.NoError(t, err)
	require.Equal(t, []string{"bob"}, persisted.OwnerIDs())
	require.NotEqual(t, "stale", persisted.Name())
}
