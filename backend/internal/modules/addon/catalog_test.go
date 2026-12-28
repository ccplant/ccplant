package addon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestCatalogListFiltersAndSorts(t *testing.T) {
	catalog := NewCatalog(map[string]config.AddonConfig{
		"z-disabled": {Enabled: false, DisplayName: "Disabled"},
		"b-admin":    {Enabled: true, DisplayName: "Admin", UIOrigin: "https://admin.addons.example.net", Access: "admin"},
		"a-review": {Enabled: true, DisplayName: "Review", UIOrigin: "https://review.addons.example.net", Capabilities: []string{"webhooks.read", "schedules.read"},
			Artifact: config.AddonArtifactConfig{Image: "registry.internal/review@sha256:secret", Signer: "internal-signer"}},
	})

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/addon-catalog", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	user := entities.NewUser("user-1", entities.UserTypeRegular, "user")
	user.SetPermissions([]entities.Permission{entities.PermissionAddonCatalogList})
	authenticateAddon(t, ctx, user)
	require.NoError(t, catalog.List(ctx))

	var response struct {
		Addons []CatalogEntry `json:"addons"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Len(t, response.Addons, 1)
	require.Equal(t, "a-review", response.Addons[0].Name)
	require.Equal(t, []string{"schedules.read", "webhooks.read"}, response.Addons[0].Capabilities)
	require.NotContains(t, rec.Body.String(), "registry.internal")
	require.NotContains(t, rec.Body.String(), "internal-signer")
}

func TestCatalogListIncludesAdminEntriesForAdmin(t *testing.T) {
	catalog := NewCatalog(map[string]config.AddonConfig{
		"admin": {Enabled: true, DisplayName: "Admin", UIOrigin: "https://admin.addons.example.net", Access: "admin"},
	})
	user := entities.NewUser("admin-1", entities.UserTypeAdmin, "admin")
	require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))

	e := echo.New()
	rec := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/addon-catalog", nil), rec)
	authenticateAddon(t, ctx, user)
	require.NoError(t, catalog.List(ctx))
	require.Contains(t, rec.Body.String(), `"name":"admin"`)
}
