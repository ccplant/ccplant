package controllers

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
)

func TestAPITokenRoleCatalogAdministrationAndIssuance(t *testing.T) {
	store, err := kvstore.NewLibSQLStore(t.Context(), "file:"+filepath.Join(t.TempDir(), "roles.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	catalog := apitoken.NewRoleCatalog(repositories.NewAPITokenRoleCatalogRepository(store, "default"))
	ctrl, repo, tokenAuth := setupAPITokenController()
	ctrl.WithRoleCatalog(catalog, "default")
	ctrl.createUC = apitoken.NewCreateAPITokenUseCase(repo, tokenAuth).WithRoleCatalog(catalog)

	regular := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	request, _ := makeAPITokenEchoContext(t, http.MethodGet, "/admin/api-token-roles", nil, regular)
	assertHTTPError(t, ctrl.GetRoleCatalog(request), http.StatusForbidden)
	team := entities.NewServiceAccountUser("sa-team", "org/team", append(entities.SystemSettingsPermissions(), entities.PermissionAdmin))
	team.MarkNamedAPIToken()
	request, _ = makeAPITokenEchoContext(t, http.MethodGet, "/admin/api-token-roles", nil, team)
	assertHTTPError(t, ctrl.GetRoleCatalog(request), http.StatusForbidden)

	body := `{"revision":"0","roles":[{"id":"workspace-ops","label":"Workspace operations","roles":["browse-workspace"],"permissions":["workspace:update"]},{"id":"browse-workspace","label":"Browse workspace","roles":["workspace-viewer"]}]}`
	request, _ = makeAPITokenEchoContext(t, http.MethodPut, "/admin/api-token-roles", nil, regular)
	assertHTTPError(t, ctrl.PutRoleCatalog(request), http.StatusForbidden)

	e := echo.New()
	request, recorder := adminSettingsRequest(t, e, http.MethodPut, "/admin/api-token-roles", body)
	require.NoError(t, ctrl.PutRoleCatalog(request))
	var saved apitoken.RoleCatalogDocument
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &saved))
	require.NotEqual(t, "0", saved.Revision)
	require.Len(t, saved.Roles, 2)

	updated := strings.Replace(body, `"revision":"0"`, `"revision":"`+saved.Revision+`"`, 1)
	request, _ = adminSettingsRequest(t, e, http.MethodPut, "/admin/api-token-roles", updated)
	require.NoError(t, ctrl.PutRoleCatalog(request))
	request, _ = adminSettingsRequest(t, e, http.MethodPut, "/admin/api-token-roles", updated)
	assertHTTPError(t, ctrl.PutRoleCatalog(request), http.StatusConflict)

	request, recorder = adminSettingsRequest(t, e, http.MethodGet, "/admin/api-token-roles", "")
	require.NoError(t, ctrl.GetRoleCatalog(request))
	require.Contains(t, recorder.Body.String(), "browse-workspace")
	var current apitoken.RoleCatalogDocument
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &current))

	regular.SetPermissions([]entities.Permission{entities.PermissionWorkspaceList, entities.PermissionWorkspaceRead})
	payload := CreateAPITokenRequest{Name: "nested", Roles: []string{"workspace-ops"}}
	request, _ = makeAPITokenEchoContext(t, http.MethodPost, "/api-tokens", payload, regular)
	assertHTTPError(t, ctrl.Create(request), http.StatusForbidden)
	require.Empty(t, repo.byID)

	regular.AddPermission(entities.PermissionWorkspaceUpdate)
	request, recorder = makeAPITokenEchoContext(t, http.MethodPost, "/api-tokens", payload, regular)
	require.NoError(t, ctrl.Create(request))
	require.Equal(t, http.StatusCreated, recorder.Code)
	require.Len(t, tokenAuth.loaded, 1)
	expanded := []entities.Permission{
		entities.PermissionWorkspaceList, entities.PermissionWorkspaceRead, entities.PermissionWorkspaceUpdate,
	}
	require.ElementsMatch(t, expanded, tokenAuth.loaded[0].Permissions())

	request, recorder = makeAPITokenEchoContext(t, http.MethodGet, "/api-tokens/roles", nil, regular)
	require.NoError(t, ctrl.ListRoles(request))
	var listed struct {
		Items []entities.APITokenRoleDefinition
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &listed))
	var preview []entities.Permission
	for _, role := range listed.Items {
		if role.ID == "workspace-ops" {
			preview = role.Permissions
		}
	}
	require.ElementsMatch(t, expanded, preview)

	request, _ = adminSettingsRequest(t, e, http.MethodPut, "/admin/api-token-roles", `{"revision":"`+current.Revision+`","roles":[]}`)
	require.NoError(t, ctrl.PutRoleCatalog(request))
	request, _ = makeAPITokenEchoContext(t, http.MethodPost, "/api-tokens", payload, regular)
	assertHTTPError(t, ctrl.Create(request), http.StatusBadRequest)
	require.ElementsMatch(t, expanded, tokenAuth.loaded[0].Permissions())
}

func TestAPITokenRoleCatalogRejectsInvalidGraphs(t *testing.T) {
	for _, defs := range []string{
		`[{"id":"a","label":"A","roles":["b"]},{"id":"b","label":"B","roles":["a"]}]`,
		`[{"id":"a","label":"A","roles":["missing"]}]`,
		`[{"id":"workspace-viewer","label":"Collision","permissions":["workspace:read"]}]`,
		`[{"id":"a","label":"A","permissions":["workspace:typo"]}]`,
	} {
		_, store := newAdminSettingsTestController()
		ctrl, _, _ := setupAPITokenController()
		ctrl.WithRoleCatalog(apitoken.NewRoleCatalog(repositories.NewAPITokenRoleCatalogRepository(store, "default")), "default")
		request, _ := adminSettingsRequest(t, echo.New(), http.MethodPut, "/admin/api-token-roles", `{"revision":"0","roles":`+defs+`}`)
		assertHTTPError(t, ctrl.PutRoleCatalog(request), http.StatusBadRequest)
		doc, err := ctrl.roleCatalog.Load(t.Context())
		require.NoError(t, err)
		require.Empty(t, doc.Roles)
	}
}
