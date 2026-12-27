package addon

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"sort"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

// Catalog exposes only browser-safe addon metadata. Templates, credentials,
// cluster service names, and deployment details never cross this boundary.
type Catalog struct {
	addons           map[string]config.AddonConfig
	systemRepository SystemAddonRepository
	teamRepository   TeamAddonRepository
	manifestResolver ManifestResolver
}

type CatalogEntry struct {
	Revision     string                 `json:"revision"`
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
	return &Catalog{addons: addons, manifestResolver: NewHTTPManifestResolver()}
}

func (c *Catalog) WithManifestResolver(resolver ManifestResolver) *Catalog {
	c.manifestResolver = resolver
	return c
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
	g, err := authorize(ctx.Request().Context(), entities.PermissionAddonCatalogList, "", "")
	if err != nil {
		return err
	}
	admin := g.actor.StorageIdentity().Admin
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
		if access == "admin" && !admin {
			continue
		}
		capabilities := append([]string(nil), configured.Capabilities...)
		sort.Strings(capabilities)
		entries = append(entries, CatalogEntry{
			Revision: executionTarget{scope: "static", origin: configured.UIOrigin, digest: configured.ManifestDigest}.revision(name), Name: name, DisplayName: configured.DisplayName, Description: configured.Description,
			Publisher: configured.Publisher, IconURL: configured.IconURL, UIOrigin: configured.UIOrigin,
			EntryURL: "/addons/" + name, Access: access, Capabilities: capabilities, TagPolicy: configured.TagPolicy, Scope: "operator",
		})
	}
	if c.systemRepository != nil {
		registered, err := c.systemRepository.List(ctx.Request().Context(), g)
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
			if !addon.Enabled || addon.ManifestDigest == "" || (addon.Access == "admin" && !admin) {
				continue
			}
			capabilities := append([]string(nil), addon.Capabilities...)
			sort.Strings(capabilities)
			entries = append(entries, CatalogEntry{
				Revision: systemTarget(addon).revision(addon.Name), Name: addon.Name, DisplayName: addon.DisplayName, Description: addon.Description,
				Publisher: addon.Publisher, IconURL: addon.IconURL, UIOrigin: addon.UIOrigin,
				EntryURL: "/addons/" + addon.Name, Access: addon.Access, Capabilities: capabilities,
				TagPolicy: addon.TagPolicy, Scope: "operator", Manageable: admin && (g.actor.HasPermission(entities.PermissionSystemAddonUpdate) || g.actor.HasPermission(entities.PermissionSystemAddonDelete)),
			})
		}
	}
	if c.teamRepository != nil {
		registered, err := c.teamRepository.List(ctx.Request().Context(), g)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to list team addons").SetInternal(err)
		}
		for _, addon := range registered {
			if !addon.Enabled || addon.ManifestDigest == "" || !g.member(addon.TeamID) {
				continue
			}
			if _, operatorOwned := operatorOrigins[addon.UIOrigin]; operatorOwned {
				continue
			}
			capabilities := append([]string(nil), addon.Capabilities...)
			sort.Strings(capabilities)
			entries = append(entries, CatalogEntry{
				Revision: teamTarget(addon).revision(addon.ID), Name: addon.ID, DisplayName: addon.DisplayName, Description: addon.Description,
				Publisher: addon.TeamID, UIOrigin: addon.UIOrigin, EntryURL: "/addons/" + addon.ID,
				Access: "authenticated", Capabilities: capabilities, TagPolicy: addon.TagPolicy, Scope: "team", TeamID: addon.TeamID,
				Manageable: g.actor.HasPermission(entities.PermissionTeamAddonUpdate) || g.actor.HasPermission(entities.PermissionTeamAddonDelete),
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return ctx.JSON(http.StatusOK, map[string]interface{}{"addons": entries})
}

// ValidateManifest is the execution-time fence. The trusted shell calls it
// immediately before loading addon code; a changed declaration cannot retain
// authority from an older approval.
func (c *Catalog) ValidateManifest(ctx echo.Context) error {
	name := ctx.Param("name")
	g, err := authorize(ctx.Request().Context(), entities.PermissionAddonExecute, name, "")
	if err != nil {
		return err
	}
	target, err := c.approvedManifest(ctx, g)
	if err != nil {
		return err
	}
	if target.digest == "" {
		return echo.NewHTTPError(http.StatusNotFound, "addon is unavailable or has no approved permission manifest")
	}
	manifest, err := c.manifestResolver.Resolve(ctx.Request().Context(), target.origin)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadGateway, err.Error())
	}
	current, err := c.approvedManifest(ctx, g)
	if err != nil {
		return err
	}
	if current != target {
		return echo.NewHTTPError(http.StatusConflict, "addon changed during validation")
	}
	if manifest.Digest != target.digest {
		return ctx.JSON(http.StatusConflict, map[string]any{"message": "addon permissions changed and must be approved again", "manifest": manifest})
	}
	return ctx.JSON(http.StatusOK, map[string]any{"valid": true, "manifest_digest": target.digest, "revision": target.revision(name)})
}

type executionTarget struct {
	scope, team, origin, digest string
	version                     int64
}

func (c *Catalog) approvedManifest(ctx echo.Context, g readGrant) (executionTarget, error) {
	if !g.allows(ctx.Request().Context(), entities.PermissionAddonExecute) || g.id == "" {
		return executionTarget{}, echo.NewHTTPError(http.StatusForbidden)
	}
	admin := g.actor.StorageIdentity().Admin
	if a, ok := c.addons[g.id]; ok {
		if a.Enabled && (a.Access != "admin" || admin) {
			return executionTarget{scope: "static", origin: a.UIOrigin, digest: a.ManifestDigest}, nil
		}
		return executionTarget{}, nil
	}
	origins := map[string]bool{}
	for _, a := range c.addons {
		if a.Enabled {
			origins[a.UIOrigin] = true
		}
	}
	if c.systemRepository != nil {
		registered, err := c.systemRepository.List(ctx.Request().Context(), g)
		if err != nil {
			return executionTarget{}, echo.NewHTTPError(http.StatusInternalServerError, "failed to load system addon").SetInternal(err)
		}
		for _, a := range registered {
			if _, reserved := c.addons[a.Name]; reserved || origins[a.UIOrigin] {
				continue
			}
			origins[a.UIOrigin] = true
			if a.Name == g.id {
				if a.Enabled && (a.Access != "admin" || admin) {
					return systemTarget(a), nil
				}
				return executionTarget{}, nil
			}
		}
	}
	if c.teamRepository != nil {
		registered, err := c.teamRepository.List(ctx.Request().Context(), g)
		if err != nil {
			return executionTarget{}, echo.NewHTTPError(http.StatusInternalServerError, "failed to load team addon").SetInternal(err)
		}
		for _, a := range registered {
			if a.ID == g.id && a.Enabled && !origins[a.UIOrigin] && g.member(a.TeamID) {
				return teamTarget(a), nil
			}
		}
	}
	return executionTarget{}, nil
}

func systemTarget(a *SystemAddon) executionTarget {
	return executionTarget{scope: "system", origin: a.UIOrigin, digest: a.ManifestDigest, version: a.version}
}
func teamTarget(a *TeamAddon) executionTarget {
	return executionTarget{scope: "team", team: a.TeamID, origin: a.UIOrigin, digest: a.ManifestDigest, version: a.version}
}

// The shell must load exactly the registration it saw in the catalog.
func (t executionTarget) revision(name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q:%q:%q:%q:%q:%d", name, t.scope, t.team, t.origin, t.digest, t.version))))
}
