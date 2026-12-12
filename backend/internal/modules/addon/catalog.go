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
	addons           map[string]config.AddonConfig
	systemRepository SystemAddonRepository
	teamRepository   TeamAddonRepository
}

type CatalogEntry struct {
	Name         string                 `json:"name"`
	DisplayName  string                 `json:"display_name"`
	Description  string                 `json:"description,omitempty"`
	Publisher    string                 `json:"publisher,omitempty"`
	IconURL      string                 `json:"icon_url,omitempty"`
	UIOrigin     string                 `json:"ui_origin"`
	EntryURL     string                 `json:"entry_url"`
	Access       string                 `json:"access"`
	Capabilities []string               `json:"capabilities"`
	TagPolicy    *config.AddonTagPolicy `json:"tag_policy,omitempty"`
	Scope        string                 `json:"scope"`
	TeamID       string                 `json:"team_id,omitempty"`
	Manageable   bool                   `json:"manageable,omitempty"`
}

func NewCatalog(addons map[string]config.AddonConfig) *Catalog {
	return &Catalog{addons: addons}
}

func (c *Catalog) WithTeamRepository(repository TeamAddonRepository) *Catalog {
	c.teamRepository = repository
	return c
}

func (c *Catalog) WithSystemRepository(repository SystemAddonRepository) *Catalog {
	c.systemRepository = repository
	return c
}

func (c *Catalog) List(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	entries := make([]CatalogEntry, 0, len(c.addons))
	operatorOrigins := make(map[string]struct{}, len(c.addons))
	for name, configured := range c.addons {
		if !configured.Enabled {
			continue
		}
		operatorOrigins[configured.UIOrigin] = struct{}{}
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
			EntryURL: "/addons/" + name, Access: access, Capabilities: capabilities, TagPolicy: configured.TagPolicy, Scope: "operator",
		})
	}
	if c.systemRepository != nil {
		registered, err := c.systemRepository.List(ctx.Request().Context())
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to list system addons").SetInternal(err)
		}
		for _, addon := range registered {
			// A deployment-configured registration remains authoritative if a
			// stale managed record with the same name exists.
			if _, configured := c.addons[addon.Name]; configured {
				continue
			}
			if _, reserved := operatorOrigins[addon.UIOrigin]; reserved {
				continue
			}
			operatorOrigins[addon.UIOrigin] = struct{}{}
			if !addon.Enabled || (addon.Access == "admin" && (user == nil || !user.IsAdmin())) {
				continue
			}
			capabilities := append([]string(nil), addon.Capabilities...)
			sort.Strings(capabilities)
			entries = append(entries, CatalogEntry{
				Name: addon.Name, DisplayName: addon.DisplayName, Description: addon.Description,
				Publisher: addon.Publisher, IconURL: addon.IconURL, UIOrigin: addon.UIOrigin,
				EntryURL: "/addons/" + addon.Name, Access: addon.Access, Capabilities: capabilities,
				TagPolicy: addon.TagPolicy, Scope: "operator", Manageable: user != nil && user.IsAdmin(),
			})
		}
	}
	if c.teamRepository != nil {
		authz := auth.GetAuthorizationContext(ctx)
		if authz == nil {
			return echo.NewHTTPError(http.StatusUnauthorized)
		}
		registered, err := c.teamRepository.List(ctx.Request().Context(), authz.TeamScope.Teams, false)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to list team addons").SetInternal(err)
		}
		for _, addon := range registered {
			if !addon.Enabled || !canReadTeamAddon(authz, addon.TeamID) {
				continue
			}
			if _, operatorOwned := operatorOrigins[addon.UIOrigin]; operatorOwned {
				continue
			}
			capabilities := append([]string(nil), addon.Capabilities...)
			sort.Strings(capabilities)
			entries = append(entries, CatalogEntry{
				Name: addon.ID, DisplayName: addon.DisplayName, Description: addon.Description,
				Publisher: addon.TeamID, UIOrigin: addon.UIOrigin, EntryURL: "/addons/" + addon.ID,
				Access: "authenticated", Capabilities: capabilities, TagPolicy: addon.TagPolicy, Scope: "team", TeamID: addon.TeamID,
				Manageable: canUpdateTeamAddon(authz, addon.TeamID) || canDeleteTeamAddon(authz, addon.TeamID),
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return ctx.JSON(http.StatusOK, map[string]interface{}{"addons": entries})
}
