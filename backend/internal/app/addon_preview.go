package app

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/addon"
)

// The resolver fetches this fixed document over public HTTPS just as it
// would a publisher's manifest. No credentials or registrations are served.
func registerAddonPreview(e *echo.Echo, version string) {
	if !strings.HasPrefix(version, "preview.pr-") {
		return
	}
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			r := c.Request()
			if r.Method == http.MethodGet && r.URL.Path == addon.AddonManifestPath {
				return c.JSON(http.StatusOK, addon.AddonManifest{Version: 1, Permissions: addon.AddonManifestPermission{Capabilities: []string{"schedules.read"}}})
			}
			return next(c)
		}
	})
}
