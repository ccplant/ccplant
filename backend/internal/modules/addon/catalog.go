package addon

import (
	"net/http"
	"sort"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

// Catalog exposes only browser-safe addon metadata. Templates, credentials,
// cluster service names, and deployment details never cross this boundary.
type Catalog struct {
	addons map[string]config.AddonConfig
}

type CatalogEntry struct {
	Name         string   `json:"name"`
	DisplayName  string   `json:"display_name"`
	Description  string   `json:"description,omitempty"`
	Publisher    string   `json:"publisher,omitempty"`
	IconURL      string   `json:"icon_url,omitempty"`
	UIOrigin     string   `json:"ui_origin"`
	EntryURL     string   `json:"entry_url"`
	Access       string   `json:"access"`
	Capabilities []string `json:"capabilities"`
}

func NewCatalog(addons map[string]config.AddonConfig) *Catalog {
	return &Catalog{addons: addons}
}

func (c *Catalog) List(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	entries := make([]CatalogEntry, 0, len(c.addons))
	for name, configured := range c.addons {
		if !configured.Enabled {
			continue
		}
		access := configured.Access
		if access == "" {
			access = "authenticated"
		}
		if access == "admin" && (user == nil || !user.IsAdmin()) {
			continue
		}
		capabilities := append([]string(nil), configured.Capabilities...)
		sort.Strings(capabilities)
		entries = append(entries, CatalogEntry{
			Name: name, DisplayName: configured.DisplayName, Description: configured.Description,
			Publisher: configured.Publisher, IconURL: configured.IconURL, UIOrigin: configured.UIOrigin,
			EntryURL: "/addons/" + name, Access: access, Capabilities: capabilities,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return ctx.JSON(http.StatusOK, map[string]interface{}{"addons": entries})
}
