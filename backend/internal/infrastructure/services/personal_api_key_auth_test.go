package services_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/apitoken"
	"k8s.io/client-go/kubernetes/fake"
)

func TestPersonalAPIKeyRevocationAcrossReplicas(t *testing.T) {
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "keys.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	repo := repositories.NewKubernetesPersonalAPIKeyRepository(client, "test")
	key := entities.NewPersonalAPIKey("owner", "ap_"+strings.Repeat("a", 64))
	require.NoError(t, repo.Save(ctx, key))

	cached := services.NewSimpleAuthService()
	cached.SetPersonalAPIKeyLookup(repo)
	require.NoError(t, cached.LoadPersonalAPIKey(ctx, key))
	remote := services.NewSimpleAuthService()
	remote.SetPersonalAPIKeyLookup(repo)
	migrated := services.NewSimpleAuthService()
	migrated.SetPersonalAPIKeyLookup(repo)
	token := entities.NewAPIToken(apitoken.MigrationTokenID("personal-owner"), key.APIKey(), "prefix", "migrated", entities.APITokenScopeUser, key.UserID(), "", []entities.Permission{entities.PermissionSessionRead}, nil, key.UserID())
	require.NoError(t, migrated.LoadAPIToken(ctx, token))

	for _, replica := range []*services.SimpleAuthService{cached, remote, migrated} {
		user, err := replica.ValidateAPIKey(ctx, key.APIKey())
		require.NoError(t, err)
		require.Equal(t, key.UserID(), user.ID())
		require.False(t, user.HasPermission(entities.PermissionMemoryRead))
	}
	require.NoError(t, repo.Delete(ctx, key.UserID()))
	for _, replica := range []*services.SimpleAuthService{cached, remote, migrated} {
		_, err := replica.ValidateAPIKey(ctx, key.APIKey())
		require.Error(t, err)
	}
}
