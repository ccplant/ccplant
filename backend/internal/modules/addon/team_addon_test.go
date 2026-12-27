package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type fakeTeamAddonRepository struct {
	addons map[string]*TeamAddon
}

type fakeManifestResolver struct {
	capabilities []string
	tagPolicy    *config.AddonTagPolicy
}

func (r fakeManifestResolver) Resolve(_ context.Context, origin string) (*AddonManifest, error) {
	manifest := &AddonManifest{Version: 1, Permissions: AddonManifestPermission{Capabilities: r.capabilities, TagPolicy: r.tagPolicy}}
	if err := NormalizeAddonManifest(origin, manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

func testManifestResolver() fakeManifestResolver {
	return fakeManifestResolver{capabilities: []string{"schedules.create"}, tagPolicy: &config.AddonTagPolicy{Required: map[string]string{"environment": "staging"}, VisibleKeys: []string{"environment", "repository"}}}
}

func testManifestDigest() string {
	resolver := testManifestResolver()
	return config.AddonPermissionDigest(resolver.capabilities, resolver.tagPolicy)
}

func (r *fakeTeamAddonRepository) Create(_ context.Context, addon *TeamAddon, _ mutationGrant[createOp]) error {
	for _, existing := range r.addons {
		if existing.UIOrigin == addon.UIOrigin {
			return kvstore.ErrConflict
		}
	}
	copy := *addon
	r.addons[addon.ID] = &copy
	return nil
}

func TestTeamAddonRegistrationRejectsDuplicateOriginAndAvoidsIdentityABA(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{}}
	controller := NewTeamAddonController(repository).WithManifestResolver(testManifestResolver())
	permissions := map[string]auth.TeamPermissions{"acme/platform": {TeamID: "acme/platform", CanCreate: true}}
	input := map[string]interface{}{"team_id": "acme/platform", "display_name": "Review", "ui_origin": "https://review.example.net", "manifest_digest": testManifestDigest()}

	ctx, rec := teamAddonContext(t, http.MethodPost, "/team-addons", input, permissions)
	require.NoError(t, controller.Create(ctx))
	var first TeamAddon
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &first))

	ctx, _ = teamAddonContext(t, http.MethodPost, "/team-addons", input, permissions)
	err := controller.Create(ctx)
	require.Equal(t, http.StatusConflict, err.(*echo.HTTPError).Code)

	require.NoError(t, repository.Delete(context.Background(), &first, mutationGrant[deleteOp]{}))
	ctx, rec = teamAddonContext(t, http.MethodPost, "/team-addons", input, permissions)
	require.NoError(t, controller.Create(ctx))
	var second TeamAddon
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &second))
	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, teamAddonRecordName(first.UIOrigin), teamAddonRecordName(second.UIOrigin))
}
func (r *fakeTeamAddonRepository) Get(_ context.Context, g readGrant) (*TeamAddon, error) {
	id := g.id
	addon := r.addons[id]
	if addon == nil {
		return nil, nil
	}
	copy := *addon
	return &copy, nil
}
func (r *fakeTeamAddonRepository) List(ctx context.Context, g readGrant) ([]*TeamAddon, error) {
	teamIDs := g.teams()
	allowAll := g.allows(ctx, entities.PermissionSystemAddonCreate, entities.PermissionSystemAddonUpdate)
	teams := map[string]bool{}
	for _, teamID := range teamIDs {
		teams[teamID] = true
	}
	result := []*TeamAddon{}
	for _, addon := range r.addons {
		if allowAll || teams[addon.TeamID] {
			copy := *addon
			result = append(result, &copy)
		}
	}
	return result, nil
}
func (r *fakeTeamAddonRepository) Update(_ context.Context, addon *TeamAddon, _ mutationGrant[updateOp]) error {
	copy := *addon
	r.addons[addon.ID] = &copy
	return nil
}
func (r *fakeTeamAddonRepository) Delete(_ context.Context, addon *TeamAddon, _ mutationGrant[deleteOp]) error {
	delete(r.addons, addon.ID)
	return nil
}

func teamAddonContext(t *testing.T, method, path string, body interface{}, teams map[string]auth.TeamPermissions) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}
	e := echo.New()
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	teamIDs := make([]string, 0, len(teams))
	for teamID := range teams {
		teamIDs = append(teamIDs, teamID)
	}
	user := entities.NewUser("user-1", entities.UserTypeRegular, "fixture")
	user.SetResolvedTeamIDs(teamIDs)
	perms := []entities.Permission{entities.PermissionSessionRead}
	for _, p := range teams {
		if p.CanCreate {
			perms = append(perms, entities.PermissionSessionCreate)
		}
		if p.CanUpdate {
			perms = append(perms, entities.PermissionSessionUpdate)
		}
		if p.CanDelete {
			perms = append(perms, entities.PermissionSessionDelete)
		}
	}
	user.SetPermissions(perms)
	authenticateAddon(t, ctx, user)
	return ctx, rec
}

func TestTeamAddonControllerCreatesOnlyInsideAuthorizedTeam(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{}}
	controller := NewTeamAddonController(repository).WithManifestResolver(testManifestResolver())
	permissions := map[string]auth.TeamPermissions{
		"acme/platform": {TeamID: "acme/platform", CanCreate: true, CanRead: true, CanUpdate: true, CanDelete: true},
	}
	ctx, rec := teamAddonContext(t, http.MethodPost, "/team-addons", map[string]interface{}{
		"team_id": "acme/platform", "display_name": "Review", "ui_origin": "https://review.addons.example.net",
		"manifest_digest": testManifestDigest(),
	}, permissions)
	require.NoError(t, controller.Create(ctx))
	require.Equal(t, http.StatusCreated, rec.Code)
	var created TeamAddon
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.Equal(t, "acme/platform", created.TeamID)
	require.Regexp(t, `^ta-[0-9a-f]{32}$`, created.ID)
	require.Equal(t, map[string]string{"environment": "staging"}, created.TagPolicy.Required)
	require.Equal(t, []string{"environment", "repository"}, created.TagPolicy.VisibleKeys)

	ctx, _ = teamAddonContext(t, http.MethodPost, "/team-addons", map[string]interface{}{
		"team_id": "acme/security", "display_name": "Escape", "ui_origin": "https://escape.addons.example.net",
	}, permissions)
	err := controller.Create(ctx)
	require.Equal(t, http.StatusForbidden, err.(*echo.HTTPError).Code)
}

func TestTeamAddonManifestDiscoveryRequiresTeamCreateAndRegistrationRejectsCallerAuthority(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{}}
	controller := NewTeamAddonController(repository).WithManifestResolver(testManifestResolver())

	ctx, _ := teamAddonContext(t, http.MethodPost, "/team-addons/manifest", map[string]interface{}{
		"team_id": "acme/platform", "ui_origin": "https://review.example.net",
	}, map[string]auth.TeamPermissions{"acme/platform": {TeamID: "acme/platform", CanRead: true}})
	err := controller.DiscoverManifest(ctx)
	require.Equal(t, http.StatusForbidden, err.(*echo.HTTPError).Code)

	ctx, _ = teamAddonContext(t, http.MethodPost, "/team-addons", map[string]interface{}{
		"team_id": "acme/platform", "display_name": "Review", "ui_origin": "https://review.example.net",
		"manifest_digest": testManifestDigest(), "capabilities": []string{"webhooks.delete"},
	}, map[string]auth.TeamPermissions{"acme/platform": {TeamID: "acme/platform", CanCreate: true}})
	err = controller.Create(ctx)
	require.Equal(t, http.StatusBadRequest, err.(*echo.HTTPError).Code)
	require.Empty(t, repository.addons)
}

func TestTeamAddonControllerDoesNotTreatGlobalAdminAsTeamMember(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{
		"ta-private": {ID: "ta-private", TeamID: "acme/private", DisplayName: "Private", UIOrigin: "https://private.example.net", Enabled: true},
	}}
	controller := NewTeamAddonController(repository).WithManifestResolver(testManifestResolver())
	ctx, _ := teamAddonContext(t, http.MethodPost, "/team-addons", map[string]interface{}{
		"team_id": "acme/private", "display_name": "Admin escape", "ui_origin": "https://escape.example.net",
	}, nil)
	authz := auth.GetAuthorizationContext(ctx)
	authz.TeamScope.IsAdmin = true
	err := controller.Create(ctx)
	require.Equal(t, http.StatusForbidden, err.(*echo.HTTPError).Code)

	ctx, rec := teamAddonContext(t, http.MethodGet, "/team-addons", nil, nil)
	authz = auth.GetAuthorizationContext(ctx)
	authz.TeamScope.IsAdmin = true
	require.NoError(t, controller.List(ctx))
	require.NotContains(t, rec.Body.String(), "ta-private")

	catalog := NewCatalog(nil).WithTeamRepository(repository)
	ctx, rec = teamAddonContext(t, http.MethodGet, "/addon-catalog", nil, nil)
	authz = auth.GetAuthorizationContext(ctx)
	authz.TeamScope.IsAdmin = true
	require.NoError(t, catalog.List(ctx))
	require.NotContains(t, rec.Body.String(), "ta-private")
}

func TestTeamAddonControllerRejectsUnsafeOriginAndTeamTransfer(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{}}
	controller := NewTeamAddonController(repository).WithManifestResolver(testManifestResolver())
	permissions := map[string]auth.TeamPermissions{
		"acme/platform": {TeamID: "acme/platform", CanCreate: true, CanRead: true, CanUpdate: true, CanDelete: true},
	}
	ctx, _ := teamAddonContext(t, http.MethodPost, "/team-addons", map[string]interface{}{
		"team_id": "acme/platform", "display_name": "Unsafe", "ui_origin": "http://unsafe.example.net",
	}, permissions)
	err := controller.Create(ctx)
	require.Equal(t, http.StatusBadRequest, err.(*echo.HTTPError).Code)

	repository.addons["ta-existing"] = &TeamAddon{ID: "ta-existing", TeamID: "acme/platform", DisplayName: "Existing", UIOrigin: "https://existing.example.net", Enabled: true}
	ctx, _ = teamAddonContext(t, http.MethodPut, "/team-addons/ta-existing", map[string]interface{}{
		"team_id": "acme/security", "display_name": "Moved", "ui_origin": "https://existing.example.net",
	}, permissions)
	ctx.SetParamNames("id")
	ctx.SetParamValues("ta-existing")
	err = controller.Update(ctx)
	require.Equal(t, http.StatusBadRequest, err.(*echo.HTTPError).Code)
	require.Equal(t, "acme/platform", repository.addons["ta-existing"].TeamID)

	ctx, _ = teamAddonContext(t, http.MethodPut, "/team-addons/ta-existing", map[string]interface{}{
		"display_name": "Swapped", "ui_origin": "https://replacement.example.net",
	}, permissions)
	ctx.SetParamNames("id")
	ctx.SetParamValues("ta-existing")
	err = controller.Update(ctx)
	require.Equal(t, http.StatusBadRequest, err.(*echo.HTTPError).Code)
	require.Equal(t, "https://existing.example.net", repository.addons["ta-existing"].UIOrigin)
}

func TestTeamAddonControllerRejectsOperatorOrigin(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{}}
	controller := NewTeamAddonController(repository).WithManifestResolver(testManifestResolver()).WithOperatorAddons(map[string]config.AddonConfig{
		"operator-review": {Enabled: true, UIOrigin: "https://review.example.net"},
	})
	ctx, _ := teamAddonContext(t, http.MethodPost, "/team-addons", map[string]interface{}{
		"team_id": "acme/platform", "display_name": "Impersonator", "ui_origin": "https://review.example.net", "manifest_digest": testManifestDigest(),
	}, map[string]auth.TeamPermissions{
		"acme/platform": {TeamID: "acme/platform", CanCreate: true},
	})
	err := controller.Create(ctx)
	require.Equal(t, http.StatusConflict, err.(*echo.HTTPError).Code)
}

func TestCatalogIncludesOnlyAuthorizedTeamAddons(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{
		"ta-platform": {ID: "ta-platform", TeamID: "acme/platform", DisplayName: "Platform", UIOrigin: "https://platform.example.net", Enabled: true, Capabilities: []string{"schedules.read"}, TagPolicy: &config.AddonTagPolicy{Required: map[string]string{"environment": "staging"}, VisibleKeys: []string{"repository"}}, ManifestDigest: "approved"},
		"ta-security": {ID: "ta-security", TeamID: "acme/security", DisplayName: "Security", UIOrigin: "https://security.example.net", Enabled: true},
	}}
	catalog := NewCatalog(nil).WithTeamRepository(repository)
	ctx, rec := teamAddonContext(t, http.MethodGet, "/addon-catalog", nil, map[string]auth.TeamPermissions{
		"acme/platform": {TeamID: "acme/platform", CanRead: true, CanUpdate: true},
	})
	require.NoError(t, catalog.List(ctx))
	require.Contains(t, rec.Body.String(), `"name":"ta-platform"`)
	require.Contains(t, rec.Body.String(), `"scope":"team"`)
	require.Contains(t, rec.Body.String(), `"team_id":"acme/platform"`)
	require.Contains(t, rec.Body.String(), `"tag_policy":{"required":{"environment":"staging"},"visible_keys":["repository"]}`)
	require.NotContains(t, rec.Body.String(), "ta-security")
}

func TestCatalogLetsOperatorRegistrationReserveOriginAcrossAccessLevels(t *testing.T) {
	repository := &fakeTeamAddonRepository{addons: map[string]*TeamAddon{
		"ta-team": {ID: "ta-team", TeamID: "acme/platform", DisplayName: "Team", UIOrigin: "https://shared.example.net", Enabled: true},
	}}
	catalog := NewCatalog(map[string]config.AddonConfig{
		"operator": {Enabled: true, DisplayName: "Operator", UIOrigin: "https://shared.example.net", Access: "admin"},
	}).WithTeamRepository(repository)
	ctx, rec := teamAddonContext(t, http.MethodGet, "/addon-catalog", nil, map[string]auth.TeamPermissions{
		"acme/platform": {TeamID: "acme/platform", CanRead: true},
	})
	require.NoError(t, catalog.List(ctx))
	require.NotContains(t, rec.Body.String(), "ta-team")
	require.NotContains(t, rec.Body.String(), `"name":"operator"`)
}

type addonAuthService struct {
	services.AuthService
	user *entities.User
}

func (a addonAuthService) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}
func authenticateAddon(t *testing.T, c echo.Context, user *entities.User) {
	t.Helper()
	c.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, addonAuthService{user: user})(func(echo.Context) error { return nil })(c))
}

func (r *fakeTeamAddonRepository) OriginUsed(ctx context.Context, g readGrant, origin string) (bool, error) {
	items, err := r.List(ctx, g)
	for _, a := range items {
		if a.UIOrigin == origin {
			return true, nil
		}
	}
	return false, err
}
