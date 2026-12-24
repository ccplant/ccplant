package addon

import (
	"context"
	"net"
	"net/http"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestAddonManifestDigestCoversCapabilitiesAndTags(t *testing.T) {
	first := &AddonManifest{Version: 1, Permissions: AddonManifestPermission{
		Capabilities: []string{"webhooks.create", "schedules.read"},
		TagPolicy:    &config.AddonTagPolicy{Required: map[string]string{"environment": "staging"}, VisibleKeys: []string{"repository", "environment"}},
	}}
	second := &AddonManifest{Version: 1, Permissions: AddonManifestPermission{
		Capabilities: []string{"schedules.read", "webhooks.create"},
		TagPolicy:    &config.AddonTagPolicy{Required: map[string]string{"environment": "staging"}, VisibleKeys: []string{"environment", "repository"}},
	}}
	require.NoError(t, NormalizeAddonManifest("https://addon.example.test", first))
	require.NoError(t, NormalizeAddonManifest("https://addon.example.test", second))
	require.Equal(t, first.Digest, second.Digest)

	second.Permissions.TagPolicy.Required["environment"] = "production"
	require.NoError(t, NormalizeAddonManifest("https://addon.example.test", second))
	require.NotEqual(t, first.Digest, second.Digest)
}

func TestAddonManifestRejectsUnsupportedAuthority(t *testing.T) {
	manifest := &AddonManifest{Version: 1, Permissions: AddonManifestPermission{Capabilities: []string{"admin"}}}
	require.ErrorContains(t, NormalizeAddonManifest("https://addon.example.test", manifest), "unsupported capability")

	manifest = &AddonManifest{Version: 1, Permissions: AddonManifestPermission{TagPolicy: &config.AddonTagPolicy{VisibleKeys: []string{"ccplant.io/addon"}}}}
	require.ErrorContains(t, NormalizeAddonManifest("https://addon.example.test", manifest), "invalid tag key")
}

func TestAddonManifestNetworkBoundaryRejectsPrivateAddresses(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "10.0.0.1", "169.254.1.1", "::1", "fc00::1"} {
		require.False(t, publicAddonManifestIP(net.ParseIP(address)), address)
	}
	require.True(t, publicAddonManifestIP(net.ParseIP("203.0.113.10")))
}

func TestCatalogRefusesChangedPermissionManifest(t *testing.T) {
	approved := fakeManifestResolver{capabilities: []string{"schedules.read"}}
	approvedManifest, err := approved.Resolve(context.Background(), "https://review.example.net")
	require.NoError(t, err)
	repository := &fakeSystemAddonRepository{addons: map[string]*SystemAddon{
		"review": {Name: "review", DisplayName: "Review", UIOrigin: "https://review.example.net", Access: "authenticated", Enabled: true, Capabilities: approvedManifest.Permissions.Capabilities, ManifestDigest: approvedManifest.Digest},
	}}
	changed := fakeManifestResolver{capabilities: []string{"schedules.read", "schedules.delete"}}
	catalog := NewCatalog(nil).WithSystemRepository(repository).WithManifestResolver(changed)
	ctx, recorder := teamAddonContext(t, http.MethodGet, "/addon-catalog/review/validate-manifest", nil, map[string]auth.TeamPermissions{})
	ctx.SetParamNames("name")
	ctx.SetParamValues("review")
	require.NoError(t, catalog.ValidateManifest(ctx))
	require.Equal(t, http.StatusConflict, recorder.Code)
	require.Contains(t, recorder.Body.String(), "must be approved again")

	catalog.WithManifestResolver(approved)
	ctx, recorder = teamAddonContext(t, http.MethodGet, "/addon-catalog/review/validate-manifest", nil, map[string]auth.TeamPermissions{})
	ctx.SetParamNames("name")
	ctx.SetParamValues("review")
	require.NoError(t, catalog.ValidateManifest(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)
}

func TestManifestDiscoveryRejectsUnreviewedDigest(t *testing.T) {
	resolver := fakeManifestResolver{capabilities: []string{"schedules.read"}}
	_, err := approveManifest(context.Background(), resolver, "https://review.example.net", config.AddonPermissionDigest([]string{"schedules.delete"}, nil))
	var httpError *echo.HTTPError
	require.ErrorAs(t, err, &httpError)
	require.Equal(t, http.StatusConflict, httpError.Code)
}
