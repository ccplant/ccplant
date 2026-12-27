package app

import (
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/addon"
)

func TestAddonPreviewManifest(t *testing.T) {
	for _, tc := range []struct {
		version, method, path string
		status                int
	}{
		{"preview.pr-1.sha", "GET", addon.AddonManifestPath, 200},
		{"preview.pr-1.sha", "POST", addon.AddonManifestPath, 404},
		{"preview.pr-1.sha", "GET", "/team-addons", 404},
		{"v1", "GET", addon.AddonManifestPath, 404},
	} {
		e := echo.New()
		registerAddonPreview(e, tc.version)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, tc.status, w.Code)
		if tc.status == 200 {
			require.JSONEq(t, `{"version":1,"permissions":{"capabilities":["schedules.read"]}}`, w.Body.String())
		}
	}
}
