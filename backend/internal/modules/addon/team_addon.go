package addon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"

	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	teamAddonRecordPrefix = "agentapi-team-addon-"
	teamAddonLabel        = "agentapi.proxy/team-addon"
	teamAddonTeamLabel    = "agentapi.proxy/team-id"
	teamAddonDataKey      = "addon.json"
)

// TeamAddon is a team-owned registration for an independently deployed UI.
// It intentionally has no credential, artifact, icon, or template fields.
type TeamAddon struct {
	ID             string                 `json:"id"`
	TeamID         string                 `json:"team_id"`
	DisplayName    string                 `json:"display_name"`
	Description    string                 `json:"description,omitempty"`
	UIOrigin       string                 `json:"ui_origin"`
	Capabilities   []string               `json:"capabilities"`
	TagPolicy      *config.AddonTagPolicy `json:"tag_policy,omitempty"`
	ManifestDigest string                 `json:"manifest_digest"`
	Enabled        bool                   `json:"enabled"`
	CreatedBy      string                 `json:"created_by"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
	version        int64
}

type TeamAddonRepository interface {
	Create(context.Context, *TeamAddon, mutationGrant[createOp]) error
	Get(context.Context, readGrant) (*TeamAddon, error)
	OriginUsed(context.Context, readGrant, string) (bool, error)
	List(context.Context, readGrant) ([]*TeamAddon, error)
	Update(context.Context, *TeamAddon, mutationGrant[updateOp]) error
	Delete(context.Context, *TeamAddon, mutationGrant[deleteOp]) error
}

type KVTeamAddonRepository struct {
	store     kvstore.Store
	namespace string
}

func NewKVTeamAddonRepository(store kvstore.Store, namespace string) *KVTeamAddonRepository {
	return &KVTeamAddonRepository{store: store, namespace: namespace}
}

func (r *KVTeamAddonRepository) Create(ctx context.Context, addon *TeamAddon, grant mutationGrant[createOp]) error {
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

func (r *KVTeamAddonRepository) Get(ctx context.Context, g readGrant) (*TeamAddon, error) {
	if g.id == "" || !g.allows(ctx, entities.PermissionTeamAddonUpdate, entities.PermissionTeamAddonDelete) {
		return nil, echo.NewHTTPError(http.StatusForbidden)
	}
	id := g.id
	records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: teamAddonLabel + "=true", KeyPrefix: teamAddonRecordPrefix})
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		addon, decodeErr := decodeTeamAddon(record)
		if decodeErr != nil {
			return nil, decodeErr
		}
		if addon.ID == id {
			if !g.member(addon.TeamID) {
				return nil, echo.NewHTTPError(http.StatusForbidden)
			}
			return addon, nil
		}
	}
	return nil, nil
}

func (r *KVTeamAddonRepository) OriginUsed(ctx context.Context, g readGrant, origin string) (bool, error) {
	if !g.allows(ctx, entities.PermissionSystemAddonCreate, entities.PermissionSystemAddonUpdate) {
		return false, echo.NewHTTPError(http.StatusForbidden)
	}
	records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: teamAddonLabel + "=true", KeyPrefix: teamAddonRecordPrefix})
	if err != nil {
		return false, err
	}
	for _, record := range records {
		addon, err := decodeTeamAddon(record)
		if err != nil {
			return false, err
		}
		if addon.UIOrigin == origin {
			return true, nil
		}
	}
	return false, nil
}

func (r *KVTeamAddonRepository) List(ctx context.Context, g readGrant) ([]*TeamAddon, error) {
	if !g.allows(ctx, entities.PermissionTeamAddonList, entities.PermissionAddonCatalogList, entities.PermissionAddonExecute) {
		return nil, echo.NewHTTPError(http.StatusForbidden)
	}
	teamIDs := g.teams()
	records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace, LabelSelector: teamAddonLabel + "=true", KeyPrefix: teamAddonRecordPrefix})
	if err != nil {
		return nil, err
	}
	teams := make(map[string]struct{}, len(teamIDs))
	for _, teamID := range teamIDs {
		teams[teamID] = struct{}{}
	}
	result := make([]*TeamAddon, 0, len(records))
	for _, record := range records {
		addon, decodeErr := decodeTeamAddon(record)
		if decodeErr != nil {
			return nil, decodeErr
		}
		if _, ok := teams[addon.TeamID]; !ok {
			continue
		}
		result = append(result, addon)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].TeamID == result[j].TeamID {
			return result[i].ID < result[j].ID
		}
		return result[i].TeamID < result[j].TeamID
	})
	return result, nil
}

func (r *KVTeamAddonRepository) Update(ctx context.Context, addon *TeamAddon, grant mutationGrant[updateOp]) error {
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

func (r *KVTeamAddonRepository) Delete(ctx context.Context, addon *TeamAddon, grant mutationGrant[deleteOp]) error {
	if !grant.matches(ctx, addon) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	return r.store.Delete(ctx, kvstore.KindConfigMap, r.namespace, teamAddonRecordName(addon.UIOrigin), addon.version)
}

func (r *KVTeamAddonRepository) record(addon *TeamAddon) (kvstore.Record, error) {
	raw, err := json.Marshal(addon)
	if err != nil {
		return kvstore.Record{}, err
	}
	name := teamAddonRecordName(addon.UIOrigin)
	digest := sha256.Sum256([]byte(addon.TeamID))
	labels := map[string]string{teamAddonLabel: "true", teamAddonTeamLabel: hex.EncodeToString(digest[:])[:16]}
	value, err := json.Marshal(corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: labels}, Data: map[string]string{teamAddonDataKey: string(raw)}})
	if err != nil {
		return kvstore.Record{}, err
	}
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: name, Labels: labels, OwnerScope: "team:" + addon.TeamID, Value: value}, nil
}

func teamAddonRecordName(origin string) string {
	digest := sha256.Sum256([]byte(origin))
	return teamAddonRecordPrefix + hex.EncodeToString(digest[:])[:32]
}

func decodeTeamAddon(record kvstore.Record) (*TeamAddon, error) {
	var object corev1.ConfigMap
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return nil, fmt.Errorf("decode team addon record %s: %w", record.Key, err)
	}
	var addon TeamAddon
	if err := json.Unmarshal([]byte(object.Data[teamAddonDataKey]), &addon); err != nil {
		return nil, fmt.Errorf("decode team addon %s: %w", record.Key, err)
	}
	digest := sha256.Sum256([]byte(addon.TeamID))
	if addon.TeamID == "" || addon.ID == "" || record.Key != teamAddonRecordName(addon.UIOrigin) || record.Labels[teamAddonLabel] != "true" || record.Labels[teamAddonTeamLabel] != hex.EncodeToString(digest[:])[:16] || !record.MatchesOwnerScope("team:"+addon.TeamID) {
		return nil, errors.New("invalid team addon ownership")
	}
	addon.version = record.Version
	return &addon, nil
}

type TeamAddonController struct {
	repository       TeamAddonRepository
	systemRepository SystemAddonRepository
	reservedOrigins  map[string]struct{}
	now              func() time.Time
	manifestResolver ManifestResolver
}

func (c *TeamAddonController) WithSystemRepository(repository SystemAddonRepository) *TeamAddonController {
	c.systemRepository = repository
	return c
}

type teamAddonRequest struct {
	TeamID         string `json:"team_id"`
	DisplayName    string `json:"display_name"`
	Description    string `json:"description,omitempty"`
	UIOrigin       string `json:"ui_origin"`
	ManifestDigest string `json:"manifest_digest"`
	Enabled        *bool  `json:"enabled,omitempty"`
}

func NewTeamAddonController(repository TeamAddonRepository) *TeamAddonController {
	return &TeamAddonController{repository: repository, reservedOrigins: map[string]struct{}{}, now: time.Now, manifestResolver: NewHTTPManifestResolver()}
}

func (c *TeamAddonController) WithManifestResolver(resolver ManifestResolver) *TeamAddonController {
	c.manifestResolver = resolver
	return c
}

func (c *TeamAddonController) DiscoverManifest(ctx echo.Context) error {
	return discoverManifest(ctx, c.manifestResolver, entities.PermissionTeamAddonDiscover)
}

func (c *TeamAddonController) WithOperatorAddons(addons map[string]config.AddonConfig) *TeamAddonController {
	for _, addon := range addons {
		if addon.Enabled {
			c.reservedOrigins[addon.UIOrigin] = struct{}{}
		}
	}
	return c
}

func (c *TeamAddonController) List(ctx echo.Context) error {

	g, err := authorize(ctx.Request().Context(), entities.PermissionTeamAddonList, "", strings.TrimSpace(ctx.QueryParam("team_id")))
	if err != nil {
		return err
	}
	addons, err := c.repository.List(ctx.Request().Context(), g)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list team addons").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"addons": addons})
}

func (c *TeamAddonController) Create(ctx echo.Context) error {

	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, 64<<10)
	var request teamAddonRequest
	decoder := json.NewDecoder(ctx.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	request.TeamID = strings.TrimSpace(request.TeamID)
	if request.TeamID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "team_id is required")
	}
	g, err := authorize(ctx.Request().Context(), entities.PermissionTeamAddonCreate, "ta-"+strings.ReplaceAll(uuid.NewString(), "-", ""), request.TeamID)
	if err != nil {
		return echo.NewHTTPError(http.StatusForbidden, "team creation denied")
	}
	now := c.now().UTC()
	origin := strings.TrimSpace(request.UIOrigin)
	if err := validateManifestOrigin(origin); err != nil {
		return err
	}
	manifest, approval, manifestErr := g.approve(ctx.Request().Context(), c.manifestResolver, origin, strings.TrimSpace(request.ManifestDigest))
	if manifestErr != nil {
		return manifestErr
	}
	addon := &TeamAddon{ID: g.id, TeamID: request.TeamID, DisplayName: strings.TrimSpace(request.DisplayName), Description: strings.TrimSpace(request.Description), UIOrigin: origin, Capabilities: append([]string(nil), manifest.Permissions.Capabilities...), TagPolicy: cloneAddonTagPolicy(manifest.Permissions.TagPolicy), ManifestDigest: manifest.Digest, Enabled: true, CreatedBy: g.actor.StorageIdentity().ActorID, CreatedAt: now, UpdatedAt: now}
	if err := validateTeamAddon(addon); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if _, reserved := c.reservedOrigins[addon.UIOrigin]; reserved {
		return echo.NewHTTPError(http.StatusConflict, "ui_origin is already registered")
	}
	if c.systemRepository != nil {
		used, err := c.systemRepository.OriginUsed(ctx.Request().Context(), g, addon.UIOrigin)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "origin lookup failed").SetInternal(err)
		}
		if used {
			return echo.NewHTTPError(http.StatusConflict, "ui_origin is already registered")
		}
	}
	if err := c.repository.Create(ctx.Request().Context(), addon, bind[createOp](approval, addon, addon.version)); err != nil {
		if errors.Is(err, kvstore.ErrConflict) {
			return echo.NewHTTPError(http.StatusConflict, "ui_origin is already registered")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create team addon").SetInternal(err)
	}
	return ctx.JSON(http.StatusCreated, addon)
}

func (c *TeamAddonController) Update(ctx echo.Context) error {
	g, err := authorize(ctx.Request().Context(), entities.PermissionTeamAddonUpdate, ctx.Param("id"), "")
	if err != nil {
		return err
	}
	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, 64<<10)
	addon, err := c.repository.Get(ctx.Request().Context(), g)
	if err != nil {
		var denied *echo.HTTPError
		if errors.As(err, &denied) {
			return denied
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load team addon").SetInternal(err)
	}
	if addon == nil {
		return echo.NewHTTPError(http.StatusNotFound, "team addon not found")
	}
	if !g.member(addon.TeamID) || addon.ID != g.id {
		return echo.NewHTTPError(http.StatusForbidden, "team update denied")
	}
	g.team = addon.TeamID
	var request teamAddonRequest
	decoder := json.NewDecoder(ctx.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if request.TeamID != "" && strings.TrimSpace(request.TeamID) != addon.TeamID {
		return echo.NewHTTPError(http.StatusBadRequest, "team_id is immutable")
	}
	if strings.TrimSpace(request.UIOrigin) != addon.UIOrigin {
		return echo.NewHTTPError(http.StatusBadRequest, "ui_origin is immutable; create a new registration")
	}
	manifest, approval, manifestErr := g.approve(ctx.Request().Context(), c.manifestResolver, addon.UIOrigin, strings.TrimSpace(request.ManifestDigest))
	if manifestErr != nil {
		return manifestErr
	}
	addon.DisplayName = strings.TrimSpace(request.DisplayName)
	addon.Description = strings.TrimSpace(request.Description)
	addon.Capabilities = append([]string(nil), manifest.Permissions.Capabilities...)
	addon.TagPolicy = cloneAddonTagPolicy(manifest.Permissions.TagPolicy)
	addon.ManifestDigest = manifest.Digest
	if request.Enabled != nil {
		addon.Enabled = *request.Enabled
	}
	addon.UpdatedAt = c.now().UTC()
	if err := validateTeamAddon(addon); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := c.repository.Update(ctx.Request().Context(), addon, bind[updateOp](approval, addon, addon.version)); err != nil {
		if errors.Is(err, kvstore.ErrConflict) {
			return echo.NewHTTPError(http.StatusConflict, "team addon changed concurrently")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update team addon").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, addon)
}

func (c *TeamAddonController) Delete(ctx echo.Context) error {
	g, err := authorize(ctx.Request().Context(), entities.PermissionTeamAddonDelete, ctx.Param("id"), "")
	if err != nil {
		return err
	}
	addon, err := c.repository.Get(ctx.Request().Context(), g)
	if err != nil {
		var denied *echo.HTTPError
		if errors.As(err, &denied) {
			return denied
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load team addon").SetInternal(err)
	}
	if addon == nil {
		return echo.NewHTTPError(http.StatusNotFound, "team addon not found")
	}
	if !g.member(addon.TeamID) || addon.ID != g.id {
		return echo.NewHTTPError(http.StatusForbidden, "team deletion denied")
	}
	g.team = addon.TeamID
	if err := c.repository.Delete(ctx.Request().Context(), addon, bind[deleteOp](approvalGrant{readGrant: g}, addon, addon.version)); err != nil && !errors.Is(err, kvstore.ErrNotFound) {
		if errors.Is(err, kvstore.ErrConflict) {
			return echo.NewHTTPError(http.StatusConflict, "team addon changed concurrently")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete team addon").SetInternal(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func validateTeamAddon(addon *TeamAddon) error {
	if len(addon.DisplayName) > 120 || len(addon.Description) > 2000 {
		return errors.New("display_name or description is too long")
	}
	if len(addon.Capabilities) > 16 {
		return errors.New("too many capabilities")
	}
	configuration := config.AddonConfig{Enabled: true, DisplayName: addon.DisplayName, Description: addon.Description, UIOrigin: addon.UIOrigin, Access: "authenticated", Capabilities: addon.Capabilities, TagPolicy: addon.TagPolicy}
	return config.ValidateAddon(addon.ID, configuration)
}

func cloneAddonTagPolicy(policy *config.AddonTagPolicy) *config.AddonTagPolicy {
	if policy == nil {
		return nil
	}
	clone := &config.AddonTagPolicy{VisibleKeys: append([]string(nil), policy.VisibleKeys...)}
	if policy.Required != nil {
		clone.Required = make(map[string]string, len(policy.Required))
		for key, value := range policy.Required {
			clone.Required[key] = value
		}
	}
	return clone
}
