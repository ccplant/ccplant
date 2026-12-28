package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

type fakeSystemAddonRepository struct{ addons map[string]*SystemAddon }

func (r *fakeSystemAddonRepository) Create(_ context.Context, addon *SystemAddon, _ mutationGrant[createOp]) error {
	if _, exists := r.addons[addon.Name]; exists {
		return kvstore.ErrConflict
	}
	copy := *addon
	r.addons[addon.Name] = &copy
	return nil
}
func (r *fakeSystemAddonRepository) Get(_ context.Context, g readGrant) (*SystemAddon, error) {
	name := g.id
	addon := r.addons[name]
	if addon == nil {
		return nil, nil
	}
	copy := *addon
	return &copy, nil
}
func (r *fakeSystemAddonRepository) List(context.Context, readGrant) ([]*SystemAddon, error) {
	result := make([]*SystemAddon, 0, len(r.addons))
	for _, addon := range r.addons {
		copy := *addon
		result = append(result, &copy)
	}
	return result, nil
}
func (r *fakeSystemAddonRepository) Update(_ context.Context, addon *SystemAddon, _ mutationGrant[updateOp]) error {
	copy := *addon
	r.addons[addon.Name] = &copy
	return nil
}
func (r *fakeSystemAddonRepository) Delete(_ context.Context, addon *SystemAddon, _ mutationGrant[deleteOp]) error {
	delete(r.addons, addon.Name)
	return nil
}

func systemAddonContext(t *testing.T, method, path string, body interface{}) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	e := echo.New()
	request := httptest.NewRequest(method, path, bytes.NewReader(payload))
	request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(request, recorder)
	user := entities.NewUser("admin", entities.UserTypeRegular, "fixture")
	require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	authenticateAddon(t, ctx, user)
	return ctx, recorder
}

func TestSystemAddonControllerCRUDAndCatalog(t *testing.T) {
	repository := &fakeSystemAddonRepository{addons: map[string]*SystemAddon{}}
	resolver := fakeManifestResolver{capabilities: []string{"schedules.read"}, tagPolicy: &config.AddonTagPolicy{Required: map[string]string{"environment": "staging"}}}
	digest := config.AddonPermissionDigest(resolver.capabilities, resolver.tagPolicy)
	controller := NewSystemAddonController(repository).WithManifestResolver(resolver)
	ctx, recorder := systemAddonContext(t, http.MethodPost, "/admin/system-addons", map[string]interface{}{
		"name": "review", "display_name": "Review", "publisher": "Platform", "ui_origin": "https://review.example.net",
		"access": "authenticated", "manifest_digest": digest,
	})
	require.NoError(t, controller.Create(ctx))
	require.Equal(t, http.StatusCreated, recorder.Code)
	require.Equal(t, "Platform", repository.addons["review"].Publisher)

	catalog := NewCatalog(nil).WithSystemRepository(repository)
	ctx, recorder = teamAddonContext(t, http.MethodGet, "/addon-catalog", nil, map[string]auth.TeamPermissions{})
	require.NoError(t, catalog.List(ctx))
	require.Contains(t, recorder.Body.String(), `"name":"review"`)
	require.Contains(t, recorder.Body.String(), `"scope":"operator"`)

	ctx, _ = systemAddonContext(t, http.MethodPut, "/admin/system-addons/review", map[string]interface{}{
		"name": "review", "display_name": "Review 2", "ui_origin": "https://review.example.net", "access": "admin", "enabled": false, "manifest_digest": digest,
	})
	ctx.SetParamNames("name")
	ctx.SetParamValues("review")
	require.NoError(t, controller.Update(ctx))
	require.False(t, repository.addons["review"].Enabled)

	ctx, recorder = systemAddonContext(t, http.MethodDelete, "/admin/system-addons/review", nil)
	ctx.SetParamNames("name")
	ctx.SetParamValues("review")
	require.NoError(t, controller.Delete(ctx))
	require.Equal(t, http.StatusNoContent, recorder.Code)
	require.Empty(t, repository.addons)
}

func TestSystemAddonControllerRejectsStaticAndTeamCollisions(t *testing.T) {
	repository := &fakeSystemAddonRepository{addons: map[string]*SystemAddon{}}
	teams := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{"ta-team": {ID: "ta-team", TeamID: "acme/platform", UIOrigin: "https://team.example.net"}}}
	resolver := fakeManifestResolver{}
	digest := config.AddonPermissionDigest(nil, nil)
	controller := NewSystemAddonController(repository).WithManifestResolver(resolver).WithTeamRepository(teams).WithStaticAddons(map[string]config.AddonConfig{
		"static": {Enabled: true, UIOrigin: "https://static.example.net"},
	})
	for _, input := range []map[string]interface{}{
		{"name": "static", "display_name": "Collision", "ui_origin": "https://other.example.net", "manifest_digest": digest},
		{"name": "other", "display_name": "Collision", "ui_origin": "https://team.example.net", "manifest_digest": digest},
	} {
		ctx, _ := systemAddonContext(t, http.MethodPost, "/admin/system-addons", input)
		err := controller.Create(ctx)
		require.Equal(t, http.StatusConflict, err.(*echo.HTTPError).Code)
	}
}

func TestKVSystemAddonRepositoryRoundTrip(t *testing.T) {
	repository := NewKVSystemAddonRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	addon := &SystemAddon{Name: "review", DisplayName: "Review", UIOrigin: "https://review.example.net", Access: "authenticated", Enabled: true, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	ctx, _ := systemAddonContext(t, http.MethodPost, "/admin/system-addons", nil)
	req := ctx.Request().Context()
	grant := func(op entities.Permission) readGrant {
		g, err := authorize(req, op, "review", "")
		require.NoError(t, err)
		return g
	}
	resolver := testManifestResolver()
	addon.Capabilities = resolver.capabilities
	addon.TagPolicy = resolver.tagPolicy
	addon.ManifestDigest = testManifestDigest()
	_, create, err := grant(entities.PermissionSystemAddonCreate).approve(req, resolver, addon.UIOrigin, addon.ManifestDigest)
	require.NoError(t, err)
	require.NoError(t, repository.Create(req, addon, bind[createOp](create, addon, 0)))
	update := grant(entities.PermissionSystemAddonUpdate)
	loaded, err := repository.Get(req, update)
	require.NoError(t, err)
	require.Equal(t, addon.Name, loaded.Name)
	require.NotZero(t, loaded.version)
	loaded.DisplayName = "Updated"
	_, approved, err := update.approve(req, resolver, addon.UIOrigin, addon.ManifestDigest)
	require.NoError(t, err)
	require.NoError(t, repository.Update(req, loaded, bind[updateOp](approved, loaded, loaded.version)))
	listed, err := repository.List(req, grant(entities.PermissionSystemAddonList))
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, "Updated", listed[0].DisplayName)
	del := grant(entities.PermissionSystemAddonDelete)
	require.NoError(t, repository.Delete(req, listed[0], bind[deleteOp](approvalGrant{readGrant: del}, listed[0], listed[0].version)))
	missing, err := repository.Get(req, del)
	require.NoError(t, err)
	require.Nil(t, missing)
}

func TestDeploymentAddonSuppressesStaleManagedOrigin(t *testing.T) {
	repository := &fakeSystemAddonRepository{addons: map[string]*SystemAddon{
		"managed": {Name: "managed", DisplayName: "Managed", UIOrigin: "https://shared.example.net", Access: "authenticated", Enabled: true, ManifestDigest: "approved"},
	}}
	catalog := NewCatalog(map[string]config.AddonConfig{
		"deployment": {Enabled: true, DisplayName: "Deployment", UIOrigin: "https://shared.example.net", Access: "authenticated"},
	}).WithSystemRepository(repository)
	ctx, recorder := teamAddonContext(t, http.MethodGet, "/addon-catalog", nil, map[string]auth.TeamPermissions{})
	require.NoError(t, catalog.List(ctx))
	require.Contains(t, recorder.Body.String(), `"name":"deployment"`)
	require.NotContains(t, recorder.Body.String(), `"name":"managed"`)
}

func (r *fakeSystemAddonRepository) OriginUsed(ctx context.Context, g readGrant, origin string) (bool, error) {
	items, err := r.List(ctx, g)
	for _, a := range items {
		if a.UIOrigin == origin {
			return true, nil
		}
	}
	return false, err
}
