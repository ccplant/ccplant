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
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAPITokenRevocationCAS(t *testing.T) {
	system := context.Background()
	store, err := kvstore.NewLibSQLStore(system, "file://"+filepath.Join(t.TempDir(), "tokens.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	repo := repositories.NewKubernetesAPITokenRepository(kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store), "test")
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetPermissions([]entities.Permission{entities.PermissionAPITokenRevoke})
	ec := echo.New().NewContext(httptest.NewRequest("DELETE", "/api-tokens/id", nil), httptest.NewRecorder())
	ec.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: user})(func(echo.Context) error { return nil })(ec))
	ctx := ec.Request().Context()
	token := entities.NewAPIToken("id", "fixture", "prefix", "one", entities.APITokenScopeUser, user.ID(), "", []entities.Permission{entities.PermissionSessionRead}, nil, user.ID())
	require.NoError(t, repo.Create(system, token))
	grant, err := auth.GrantAPIToken(ctx, entities.PermissionAPITokenRevoke, "", "", "id")
	require.NoError(t, err)
	old, err := repo.GetByID(ctx, "id")
	require.NoError(t, err)
	revoke, ok := grant.Revoke(ctx, old)
	require.True(t, ok)
	require.NoError(t, repo.Delete(system, "id"))
	require.NoError(t, repo.Create(system, token))
	require.ErrorIs(t, repo.DeleteGranted(ctx, revoke, old), entities.ErrAPITokenConflict)
	current, err := repo.GetByID(ctx, "id")
	require.NoError(t, err)
	revoke, ok = grant.Revoke(ctx, current)
	require.True(t, ok)
	require.NoError(t, repo.DeleteGranted(ctx, revoke, current))
}
