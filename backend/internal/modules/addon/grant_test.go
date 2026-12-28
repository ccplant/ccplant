package addon

import (
	"context"
	"encoding/base64"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

func TestAddonGrantRejectsReplayAndReplacement(t *testing.T) {
	backend, err := kvstore.NewLibSQLStore(t.Context(), "file://"+filepath.Join(t.TempDir(), "fixture.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, backend.Close()) })
	ring, err := kvstore.NewLocalKeyring("test", map[string]string{"test": base64.StdEncoding.EncodeToString(make([]byte, 32))})
	require.NoError(t, err)
	store, err := kvstore.NewEncryptedStore(backend, ring)
	require.NoError(t, err)
	r := NewKVTeamAddonRepository(store, "test")
	request := func() context.Context {
		c, _ := teamAddonContext(t, http.MethodPost, "/team-addons", nil, map[string]auth.TeamPermissions{"team": {CanCreate: true, CanUpdate: true, CanDelete: true}})
		return c.Request().Context()
	}
	ctx := request()
	a := &TeamAddon{ID: "ta-one", TeamID: "team", UIOrigin: "https://fixture.invalid", CreatedAt: time.Now().UTC(), Enabled: true, DisplayName: "fixture"}
	resolver := testManifestResolver()
	a.Capabilities, a.TagPolicy, a.ManifestDigest = resolver.capabilities, resolver.tagPolicy, testManifestDigest()
	g, err := authorize(ctx, entities.PermissionTeamAddonCreate, a.ID, a.TeamID)
	require.NoError(t, err)
	_, approval, err := g.approve(ctx, resolver, a.UIOrigin, a.ManifestDigest)
	require.NoError(t, err)
	create := bind[createOp](approval, a, 0)
	require.Error(t, r.Create(request(), a, create))
	require.Error(t, r.Create(ctx, a, mutationGrant[createOp]{}))
	altered := *a
	altered.TeamID = "other"
	require.Error(t, r.Create(ctx, &altered, create))
	altered = *a
	altered.Capabilities = []string{"schedules.delete"}
	require.Error(t, r.Create(ctx, &altered, create))
	require.NoError(t, r.Create(ctx, a, create))
	del, err := authorize(ctx, entities.PermissionTeamAddonDelete, a.ID, a.TeamID)
	require.NoError(t, err)
	loaded, err := r.Get(ctx, del)
	require.NoError(t, err)
	require.NotNil(t, loaded)
	destroy := bind[deleteOp](approvalGrant{readGrant: del}, loaded, loaded.version)
	require.Error(t, r.Delete(request(), loaded, destroy))
	require.NoError(t, r.Delete(ctx, loaded, destroy))
	a.version = 0
	require.NoError(t, r.Create(ctx, a, create))
	require.NotEqual(t, loaded.version, a.version)
	require.Error(t, r.Delete(ctx, loaded, destroy))
	current, err := r.Get(ctx, del)
	require.NoError(t, err)
	require.Equal(t, a.version, current.version)
}

type changingResolver struct{ before func() }

func (r changingResolver) Resolve(ctx context.Context, origin string) (*AddonManifest, error) {
	r.before()
	return testManifestResolver().Resolve(ctx, origin)
}
func TestAddonExecutionRechecksGeneration(t *testing.T) {
	a := &SystemAddon{Name: "fixture", Enabled: true, UIOrigin: "https://fixture.invalid", ManifestDigest: testManifestDigest(), version: 1}
	repo := &fakeSystemAddonRepository{addons: map[string]*SystemAddon{a.Name: a}}
	catalog := NewCatalog(nil).WithSystemRepository(repo).WithManifestResolver(changingResolver{before: func() { a.version++ }})
	c, _ := teamAddonContext(t, http.MethodGet, "/addon-catalog/fixture/validate-manifest", nil, nil)
	c.SetParamNames("name")
	c.SetParamValues(a.Name)
	err := catalog.ValidateManifest(c)
	require.Error(t, err)
	require.Contains(t, err.Error(), "changed during validation")
}
