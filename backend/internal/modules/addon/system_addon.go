package addon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	systemAddonRecordPrefix = "agentapi-system-addon-"
	systemAddonLabel        = "agentapi.proxy/system-addon"
	systemAddonDataKey      = "addon.json"
)

// SystemAddon is an administrator-managed, system-wide addon registration.
// Deployment artifacts and credentials deliberately do not belong here.
type SystemAddon struct {
	Name           string                 `json:"name"`
	DisplayName    string                 `json:"display_name"`
	Description    string                 `json:"description,omitempty"`
	Publisher      string                 `json:"publisher,omitempty"`
	IconURL        string                 `json:"icon_url,omitempty"`
	UIOrigin       string                 `json:"ui_origin"`
	Access         string                 `json:"access"`
	Capabilities   []string               `json:"capabilities"`
	TagPolicy      *config.AddonTagPolicy `json:"tag_policy,omitempty"`
	ManifestDigest string                 `json:"manifest_digest"`
	Enabled        bool                   `json:"enabled"`
	CreatedBy      string                 `json:"created_by"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
	version        int64
}

func (a *SystemAddon) configuration() config.AddonConfig {
	return config.AddonConfig{
		Enabled: a.Enabled, DisplayName: a.DisplayName, Description: a.Description,
		Publisher: a.Publisher, IconURL: a.IconURL, UIOrigin: a.UIOrigin, Access: a.Access,
		Capabilities: append([]string(nil), a.Capabilities...), TagPolicy: cloneAddonTagPolicy(a.TagPolicy), ManifestDigest: a.ManifestDigest,
	}
}

type SystemAddonRepository interface {
	Create(context.Context, *SystemAddon, mutationGrant[createOp]) error
	Get(context.Context, readGrant) (*SystemAddon, error)
	OriginUsed(context.Context, readGrant, string) (bool, error)
	List(context.Context, readGrant) ([]*SystemAddon, error)
	Update(context.Context, *SystemAddon, mutationGrant[updateOp]) error
	Delete(context.Context, *SystemAddon, mutationGrant[deleteOp]) error
}

type KVSystemAddonRepository struct {
	store     kvstore.Store
	namespace string
}

func NewKVSystemAddonRepository(store kvstore.Store, namespace string) *KVSystemAddonRepository {
	return &KVSystemAddonRepository{store: store, namespace: namespace}
}

func (r *KVSystemAddonRepository) Create(ctx context.Context, addon *SystemAddon, grant mutationGrant[createOp]) error {
	if !grant.matches(ctx, addon) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	record, err := r.record(addon)
	if err != nil {
		return err
	}
	created, err := r.store.Create(ctx, record)
	if err != nil {
		return err
	}
	addon.version = created.Version
	return nil
}

func (r *KVSystemAddonRepository) Get(ctx context.Context, g readGrant) (*SystemAddon, error) {
	if g.id == "" || !g.allows(ctx, entities.PermissionSystemAddonUpdate, entities.PermissionSystemAddonDelete) {
		return nil, echo.NewHTTPError(http.StatusForbidden)
	}
	name := g.id
	record, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, systemAddonRecordPrefix+name)
	if errors.Is(err, kvstore.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSystemAddon(record)
}

func (r *KVSystemAddonRepository) OriginUsed(ctx context.Context, g readGrant, origin string) (bool, error) {
	if !g.allows(ctx, entities.PermissionTeamAddonCreate) {
		return false, echo.NewHTTPError(http.StatusForbidden)
	}
	records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: systemAddonLabel + "=true", KeyPrefix: systemAddonRecordPrefix})
	if err != nil {
		return false, err
	}
	for _, record := range records {
		addon, err := decodeSystemAddon(record)
		if err != nil {
			return false, err
		}
		if addon.UIOrigin == origin {
			return true, nil
		}
	}
	return false, nil
}

func (r *KVSystemAddonRepository) List(ctx context.Context, g readGrant) ([]*SystemAddon, error) {
	if !g.allows(ctx, entities.PermissionSystemAddonList, entities.PermissionAddonCatalogList, entities.PermissionAddonExecute, entities.PermissionSystemAddonCreate, entities.PermissionSystemAddonUpdate) {
		return nil, echo.NewHTTPError(http.StatusForbidden)
	}
	records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: systemAddonLabel + "=true", KeyPrefix: systemAddonRecordPrefix})
	if err != nil {
		return nil, err
	}
	result := make([]*SystemAddon, 0, len(records))
	for _, record := range records {
		addon, decodeErr := decodeSystemAddon(record)
		if decodeErr != nil {
			return nil, decodeErr
		}
		result = append(result, addon)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func (r *KVSystemAddonRepository) Update(ctx context.Context, addon *SystemAddon, grant mutationGrant[updateOp]) error {
	if !grant.matches(ctx, addon) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	record, err := r.record(addon)
	if err != nil {
		return err
	}
	record.Version = addon.version
	updated, err := r.store.Update(ctx, record)
	if err != nil {
		return err
	}
	addon.version = updated.Version
	return nil
}

func (r *KVSystemAddonRepository) Delete(ctx context.Context, addon *SystemAddon, grant mutationGrant[deleteOp]) error {
	if !grant.matches(ctx, addon) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	return r.store.Delete(ctx, kvstore.KindConfigMap, r.namespace, systemAddonRecordPrefix+addon.Name, addon.version)
}

func (r *KVSystemAddonRepository) record(addon *SystemAddon) (kvstore.Record, error) {
	raw, err := json.Marshal(addon)
	if err != nil {
		return kvstore.Record{}, err
	}
	name := systemAddonRecordPrefix + addon.Name
	labels := map[string]string{systemAddonLabel: "true"}
	value, err := json.Marshal(corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: labels}, Data: map[string]string{systemAddonDataKey: string(raw)}})
	if err != nil {
		return kvstore.Record{}, err
	}
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: name, Labels: labels, OwnerScope: "system", Value: value}, nil
}

func decodeSystemAddon(record kvstore.Record) (*SystemAddon, error) {
	var object corev1.ConfigMap
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return nil, fmt.Errorf("decode system addon record %s: %w", record.Key, err)
	}
	var addon SystemAddon
	if err := json.Unmarshal([]byte(object.Data[systemAddonDataKey]), &addon); err != nil {
		return nil, fmt.Errorf("decode system addon %s: %w", record.Key, err)
	}
	if addon.Name == "" || record.Key != systemAddonRecordPrefix+addon.Name || record.Labels[systemAddonLabel] != "true" || !record.MatchesOwnerScope("system") {
		return nil, errors.New("invalid system addon ownership")
	}
	addon.version = record.Version
	return &addon, nil
}

type systemAddonRequest struct {
	Name           string `json:"name"`
	DisplayName    string `json:"display_name"`
	Description    string `json:"description,omitempty"`
	Publisher      string `json:"publisher,omitempty"`
	IconURL        string `json:"icon_url,omitempty"`
	UIOrigin       string `json:"ui_origin"`
	Access         string `json:"access"`
	ManifestDigest string `json:"manifest_digest"`
	Enabled        *bool  `json:"enabled,omitempty"`
}

type SystemAddonController struct {
	repository       SystemAddonRepository
	teamRepository   TeamAddonRepository
	staticAddons     map[string]config.AddonConfig
	now              func() time.Time
	manifestResolver ManifestResolver
}

func NewSystemAddonController(repository SystemAddonRepository) *SystemAddonController {
	return &SystemAddonController{repository: repository, staticAddons: map[string]config.AddonConfig{}, now: time.Now, manifestResolver: NewHTTPManifestResolver()}
}

func (c *SystemAddonController) WithManifestResolver(resolver ManifestResolver) *SystemAddonController {
	c.manifestResolver = resolver
	return c
}

func (c *SystemAddonController) DiscoverManifest(ctx echo.Context) error {
	return discoverManifest(ctx, c.manifestResolver, entities.PermissionSystemAddonDiscover)
}

func (c *SystemAddonController) WithTeamRepository(repository TeamAddonRepository) *SystemAddonController {
	c.teamRepository = repository
	return c
}
func (c *SystemAddonController) WithStaticAddons(addons map[string]config.AddonConfig) *SystemAddonController {
	c.staticAddons = addons
	return c
}

func (c *SystemAddonController) List(ctx echo.Context) error {
	g, err := authorize(ctx.Request().Context(), entities.PermissionSystemAddonList, "", "")
	if err != nil {
		return err
	}
	addons, err := c.repository.List(ctx.Request().Context(), g)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list system addons").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"addons": addons})
}

func (c *SystemAddonController) Create(ctx echo.Context) error {
	request, err := bindSystemAddonRequest(ctx)
	if err != nil {
		return err
	}
	g, err := authorize(ctx.Request().Context(), entities.PermissionSystemAddonCreate, strings.TrimSpace(request.Name), "")
	if err != nil {
		return err
	}
	now := c.now().UTC()
	enabled := true
	if request.Enabled != nil {
		enabled = *request.Enabled
	}
	origin := strings.TrimSpace(request.UIOrigin)
	if err := validateManifestOrigin(origin); err != nil {
		return err
	}
	manifest, approval, manifestErr := g.approve(ctx.Request().Context(), c.manifestResolver, origin, strings.TrimSpace(request.ManifestDigest))
	if manifestErr != nil {
		return manifestErr
	}
	addon := &SystemAddon{Name: strings.TrimSpace(request.Name), DisplayName: strings.TrimSpace(request.DisplayName), Description: strings.TrimSpace(request.Description), Publisher: strings.TrimSpace(request.Publisher), IconURL: strings.TrimSpace(request.IconURL), UIOrigin: origin, Access: strings.TrimSpace(request.Access), Capabilities: append([]string(nil), manifest.Permissions.Capabilities...), TagPolicy: cloneAddonTagPolicy(manifest.Permissions.TagPolicy), ManifestDigest: manifest.Digest, Enabled: enabled, CreatedBy: g.actor.StorageIdentity().ActorID, CreatedAt: now, UpdatedAt: now}
	if addon.Access == "" {
		addon.Access = "authenticated"
	}
	if err := c.validateUnique(ctx.Request().Context(), g, addon, ""); err != nil {
		return err
	}
	if err := c.repository.Create(ctx.Request().Context(), addon, bind[createOp](approval, addon, addon.version)); err != nil {
		if errors.Is(err, kvstore.ErrConflict) {
			return echo.NewHTTPError(http.StatusConflict, "addon name is already registered")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create system addon").SetInternal(err)
	}
	return ctx.JSON(http.StatusCreated, addon)
}

func (c *SystemAddonController) Update(ctx echo.Context) error {
	g, err := authorize(ctx.Request().Context(), entities.PermissionSystemAddonUpdate, ctx.Param("name"), "")
	if err != nil {
		return err
	}
	addon, err := c.repository.Get(ctx.Request().Context(), g)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load system addon").SetInternal(err)
	}
	if addon == nil {
		return echo.NewHTTPError(http.StatusNotFound, "system addon not found")
	}
	request, bindErr := bindSystemAddonRequest(ctx)
	if bindErr != nil {
		return bindErr
	}
	if request.Name != "" && strings.TrimSpace(request.Name) != addon.Name {
		return echo.NewHTTPError(http.StatusBadRequest, "name is immutable")
	}
	origin := strings.TrimSpace(request.UIOrigin)
	if err := validateManifestOrigin(origin); err != nil {
		return err
	}
	manifest, approval, manifestErr := g.approve(ctx.Request().Context(), c.manifestResolver, origin, strings.TrimSpace(request.ManifestDigest))
	if manifestErr != nil {
		return manifestErr
	}
	addon.DisplayName = strings.TrimSpace(request.DisplayName)
	addon.Description = strings.TrimSpace(request.Description)
	addon.Publisher = strings.TrimSpace(request.Publisher)
	addon.IconURL = strings.TrimSpace(request.IconURL)
	addon.UIOrigin = origin
	addon.Access = strings.TrimSpace(request.Access)
	if addon.Access == "" {
		addon.Access = "authenticated"
	}
	addon.Capabilities = append([]string(nil), manifest.Permissions.Capabilities...)
	addon.TagPolicy = cloneAddonTagPolicy(manifest.Permissions.TagPolicy)
	addon.ManifestDigest = manifest.Digest
	if request.Enabled != nil {
		addon.Enabled = *request.Enabled
	}
	addon.UpdatedAt = c.now().UTC()
	if err := c.validateUnique(ctx.Request().Context(), g, addon, addon.Name); err != nil {
		return err
	}
	if err := c.repository.Update(ctx.Request().Context(), addon, bind[updateOp](approval, addon, addon.version)); err != nil {
		if errors.Is(err, kvstore.ErrConflict) {
			return echo.NewHTTPError(http.StatusConflict, "system addon changed concurrently")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update system addon").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, addon)
}

func (c *SystemAddonController) Delete(ctx echo.Context) error {
	g, err := authorize(ctx.Request().Context(), entities.PermissionSystemAddonDelete, ctx.Param("name"), "")
	if err != nil {
		return err
	}
	addon, err := c.repository.Get(ctx.Request().Context(), g)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load system addon").SetInternal(err)
	}
	if addon == nil {
		return echo.NewHTTPError(http.StatusNotFound, "system addon not found")
	}
	if err := c.repository.Delete(ctx.Request().Context(), addon, bind[deleteOp](approvalGrant{readGrant: g}, addon, addon.version)); err != nil && !errors.Is(err, kvstore.ErrNotFound) {
		if errors.Is(err, kvstore.ErrConflict) {
			return echo.NewHTTPError(http.StatusConflict, "system addon changed concurrently")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete system addon").SetInternal(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func bindSystemAddonRequest(ctx echo.Context) (systemAddonRequest, error) {
	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, 64<<10)
	var request systemAddonRequest
	decoder := json.NewDecoder(ctx.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	return request, nil
}

func (c *SystemAddonController) validateUnique(ctx context.Context, g readGrant, addon *SystemAddon, ownName string) error {
	if len(addon.DisplayName) > 120 || len(addon.Description) > 2000 || len(addon.Publisher) > 120 || len(addon.Capabilities) > 16 {
		return echo.NewHTTPError(http.StatusBadRequest, "display_name, description, publisher, or capabilities exceeds its limit")
	}
	if err := config.ValidateAddon(addon.Name, addon.configuration()); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if _, ok := c.staticAddons[addon.Name]; ok {
		return echo.NewHTTPError(http.StatusConflict, "addon name is reserved by deployment configuration")
	}
	for _, configured := range c.staticAddons {
		if configured.Enabled && configured.UIOrigin == addon.UIOrigin {
			return echo.NewHTTPError(http.StatusConflict, "ui_origin is already registered")
		}
	}
	registered, err := c.repository.List(ctx, g)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to validate system addon").SetInternal(err)
	}
	for _, existing := range registered {
		if existing.Name != ownName && (existing.Name == addon.Name || existing.UIOrigin == addon.UIOrigin) {
			return echo.NewHTTPError(http.StatusConflict, "addon name or ui_origin is already registered")
		}
	}
	if c.teamRepository != nil {
		used, err := c.teamRepository.OriginUsed(ctx, g, addon.UIOrigin)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "origin lookup failed").SetInternal(err)
		}
		if used {
			return echo.NewHTTPError(http.StatusConflict, "ui_origin is already registered")
		}
	}
	return nil
}
