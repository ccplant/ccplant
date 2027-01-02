package controllers

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/urlutil"
)

var secretEnvNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type secretSettingRequest struct {
	Tags        []string                    `json:"tags,omitempty"`
	Name        string                      `json:"name"`
	Values      map[string]string           `json:"values"`
	Projections []entities.SecretProjection `json:"projections,omitempty"`
	BaseVersion int64                       `json:"base_version,omitempty"`
}

type secretSettingPatchRequest struct {
	Tags        *[]string                    `json:"tags,omitempty"`
	Name        *string                      `json:"name,omitempty"`
	Projections *[]entities.SecretProjection `json:"projections,omitempty"`
	BaseVersion int64                        `json:"base_version"`
}

type secretValuesRequest struct {
	Values      map[string]string `json:"values"`
	BaseVersion int64             `json:"base_version"`
}

type secretValuesPatchRequest struct {
	Tags        *[]string          `json:"tags,omitempty"`
	Values      map[string]*string `json:"values"`
	BaseVersion int64              `json:"base_version"`
}

type secretSettingResponse struct {
	Tags        []string                    `json:"tags,omitempty"`
	ID          string                      `json:"id"`
	Name        string                      `json:"name"`
	Keys        []string                    `json:"keys"`
	Projections []entities.SecretProjection `json:"projections,omitempty"`
	Version     int64                       `json:"version"`
	CreatedAt   time.Time                   `json:"created_at"`
	UpdatedAt   time.Time                   `json:"updated_at"`
}

type secretSettingsResponse struct {
	Secrets []secretSettingResponse `json:"secrets"`
}

func (c *SettingsController) ListSecrets(ctx echo.Context) error {
	request := ctx.Request().Context()
	owner := urlutil.DecodeSlashParam(ctx.Param("name"))
	grant, ok := auth.AuthorizeSettingsSecretList(request, owner)
	if !ok {
		if _, authenticated := auth.AuthenticatedPrincipalFromContext(request); !authenticated {
			return echo.NewHTTPError(http.StatusUnauthorized)
		}
		return echo.NewHTTPError(http.StatusForbidden)
	}
	reader, ok := c.repo.(repositories.SettingsSecretMetadataReader)
	if !ok {
		return echo.NewHTTPError(http.StatusInternalServerError, "secret metadata unavailable")
	}
	items, err := reader.ListSettingsSecretMetadata(request, owner, grant)
	if errors.Is(err, repositories.ErrSettingsNotFound) {
		return echo.NewHTTPError(http.StatusNotFound, "settings not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list secrets")
	}
	tag := ctx.QueryParam("tag")
	result := make([]secretSettingResponse, 0, len(items))
	for _, secret := range items {
		if tag != "" && !slices.Contains(secret.Tags, tag) {
			continue
		}
		result = append(result, toSecretSettingResponse(secret))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, secretSettingsResponse{Secrets: result})
}

func (c *SettingsController) CreateSecret(ctx echo.Context) error {
	id := "sec_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	settings, grant, err := c.authorizedSecretSettings(ctx, id, entities.PermissionSettingsSecretCreate)
	if err != nil {
		return err
	}
	var req secretSettingRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if strings.TrimSpace(req.Name) == "" || len(req.Values) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "name and at least one value are required")
	}
	if err := validateSecretSetting(req.Values, req.Projections); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	tags, err := normalizeSecretTags(req.Tags)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	secret := entities.SecretSetting{ID: id, Name: strings.TrimSpace(req.Name), Tags: tags, Values: req.Values, Projections: req.Projections, Version: 1, CreatedAt: now, UpdatedAt: now}
	if err := c.commitSecret(ctx, settings.Name(), secret, grant.Observe(secret)); err != nil {
		return err
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusCreated, toSecretSettingResponse(secret))
}

func (c *SettingsController) UpdateSecret(ctx echo.Context) error {
	settings, grant, err := c.authorizedSecretSettings(ctx, ctx.Param("secretId"), entities.PermissionSettingsSecretUpdate)
	if err != nil {
		return err
	}
	var req secretSettingPatchRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	values := settings.SecretSettings()
	index := findSecretSetting(values, ctx.Param("secretId"))
	if index < 0 {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	secret := values[index]
	if req.BaseVersion != secret.Version {
		return echo.NewHTTPError(http.StatusConflict, "secret version conflict")
	}
	if req.Name != nil {
		if strings.TrimSpace(*req.Name) == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "name must not be empty")
		}
		secret.Name = strings.TrimSpace(*req.Name)
	}
	if req.Tags != nil {
		secret.Tags, err = normalizeSecretTags(*req.Tags)
		if err != nil {
			return err
		}
	}
	if req.Projections != nil {
		if err := validateSecretSetting(secret.Values, *req.Projections); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		secret.Projections = *req.Projections
	}
	secret.Version++
	secret.UpdatedAt = time.Now().UTC()
	if err := c.commitSecret(ctx, settings.Name(), secret, grant.Observe(values[index])); err != nil {
		return err
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, toSecretSettingResponse(secret))
}

func (c *SettingsController) UpdateSecretValues(ctx echo.Context) error {
	settings, grant, err := c.authorizedSecretSettings(ctx, ctx.Param("secretId"), entities.PermissionSettingsSecretValues)
	if err != nil {
		return err
	}
	var req secretValuesRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	values := settings.SecretSettings()
	index := findSecretSetting(values, ctx.Param("secretId"))
	if index < 0 {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	secret := values[index]
	if req.BaseVersion != secret.Version {
		return echo.NewHTTPError(http.StatusConflict, "secret version conflict")
	}
	if len(req.Values) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one value is required")
	}
	if err := validateSecretSetting(req.Values, secret.Projections); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	secret.Values = req.Values
	secret.Version++
	secret.UpdatedAt = time.Now().UTC()
	if err := c.commitSecret(ctx, settings.Name(), secret, grant.Observe(values[index])); err != nil {
		return err
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, toSecretSettingResponse(secret))
}

// PatchSecretValues updates only the supplied keys. A string value adds or
// replaces a key, while null deletes it. Values are intentionally omitted from
// the response so callers can mutate a secret without ever reading it back.
func (c *SettingsController) PatchSecretValues(ctx echo.Context) error {
	settings, grant, err := c.authorizedSecretSettings(ctx, ctx.Param("secretId"), entities.PermissionSettingsSecretValues)
	if err != nil {
		return err
	}
	var req secretValuesPatchRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if len(req.Values) == 0 && req.Tags == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one value change is required")
	}
	values := settings.SecretSettings()
	index := findSecretSetting(values, ctx.Param("secretId"))
	if index < 0 {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	secret := values[index]
	if req.BaseVersion != secret.Version {
		return echo.NewHTTPError(http.StatusConflict, "secret version conflict")
	}

	merged := make(map[string]string, len(secret.Values)+len(req.Values))
	for key, value := range secret.Values {
		merged[key] = value
	}
	for key, value := range req.Values {
		if value == nil {
			delete(merged, key)
			continue
		}
		merged[key] = *value
	}
	if len(merged) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one value is required")
	}

	projections := make([]entities.SecretProjection, 0, len(secret.Projections))
	for _, projection := range secret.Projections {
		if _, exists := merged[projection.Key]; exists {
			projections = append(projections, projection)
		}
	}
	if err := validateSecretSetting(merged, projections); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if req.Tags != nil {
		secret.Tags, err = normalizeSecretTags(*req.Tags)
		if err != nil {
			return err
		}
	}
	secret.Values = merged
	secret.Projections = projections
	secret.Version++
	secret.UpdatedAt = time.Now().UTC()
	if err := c.commitSecret(ctx, settings.Name(), secret, grant.Observe(values[index])); err != nil {
		return err
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, toSecretSettingResponse(secret))
}

func (c *SettingsController) DeleteSecret(ctx echo.Context) error {
	settings, grant, err := c.authorizedSecretSettings(ctx, ctx.Param("secretId"), entities.PermissionSettingsSecretDelete)
	if err != nil {
		return err
	}
	requestCtx := ctx.Request().Context()
	owner, id := settings.Name(), ctx.Param("secretId")
	detach, allowed := auth.AuthorizeProfileSecretDetach(requestCtx, owner, id)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	writer, ok := c.repo.(repositories.SettingsSecretWriter)
	if !ok || c.profileSecrets == nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "secret cleanup unavailable")
	}
	// Record the pending detach in the same CAS as removing the values. A
	// failed CAS cannot modify profiles, and retrying DELETE resumes cleanup.
	values := settings.SecretSettings()
	if index := findSecretSetting(values, id); index >= 0 {
		if err := c.commitSecret(ctx, owner, values[index], grant.Observe(values[index])); err != nil {
			return err
		}
	} else if !slices.Contains(settings.PendingSecretDetaches(), id) {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	if err := c.profileSecrets.DetachSettingsSecret(requestCtx, owner, id, detach); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to detach secret from session profiles").SetInternal(err)
	}
	if err := writer.CompleteSecretDetach(requestCtx, owner, id, detach); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to complete secret cleanup").SetInternal(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SettingsController) authorizedSecretSettings(ctx echo.Context, id string, op entities.Permission) (*entities.Settings, auth.SettingsSecretGrant, error) {
	request := ctx.Request().Context()
	owner := urlutil.DecodeSlashParam(ctx.Param("name"))
	grant, ok := auth.AuthorizeSettingsSecret(request, owner, id, op)
	if !ok {
		if _, authenticated := auth.AuthenticatedPrincipalFromContext(request); !authenticated {
			return nil, grant, echo.NewHTTPError(http.StatusUnauthorized)
		}
		return nil, grant, echo.NewHTTPError(http.StatusForbidden)
	}
	if op == entities.PermissionSettingsSecretCreate {
		return entities.NewSettings(owner), grant, nil
	}
	settings, err := c.repo.FindByName(settingsaccess.Secret(request, owner), owner)
	if err != nil || settings == nil || !grant.Matches(request, settings.Name(), id, op) {
		return nil, grant, echo.NewHTTPError(http.StatusNotFound, "settings not found")
	}
	return settings, grant, nil
}

func (c *SettingsController) commitSecret(ctx echo.Context, owner string, next entities.SecretSetting, mutation auth.SettingsSecretMutation) error {
	writer, ok := c.repo.(repositories.SettingsSecretWriter)
	if !ok {
		return echo.NewHTTPError(http.StatusInternalServerError, "secret storage unavailable")
	}
	err := writer.CommitSettingsSecret(ctx.Request().Context(), owner, next, mutation)
	if errors.Is(err, repositories.ErrSettingsSecretConflict) {
		return echo.NewHTTPError(http.StatusConflict, "secret version conflict")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save secret").SetInternal(err)
	}
	return nil
}

func findSecretSetting(values []entities.SecretSetting, id string) int {
	for i := range values {
		if values[i].ID == id {
			return i
		}
	}
	return -1
}

func toSecretSettingResponse(secret entities.SecretSetting) secretSettingResponse {
	keys := make([]string, 0, len(secret.Values))
	for key := range secret.Values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return secretSettingResponse{ID: secret.ID, Name: secret.Name, Tags: secret.Tags, Keys: keys, Projections: secret.Projections, Version: secret.Version, CreatedAt: secret.CreatedAt, UpdatedAt: secret.UpdatedAt}
}

func normalizeSecretTags(tags []string) ([]string, error) {
	if len(tags) > 32 {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "at most 32 secret tags are allowed")
	}
	result := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || len(tag) > 64 || strings.Contains(tag, ",") || strings.IndexFunc(tag, unicode.IsControl) >= 0 {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "invalid secret tag")
		}
		if !slices.Contains(result, tag) {
			result = append(result, tag)
		}
	}
	return result, nil
}

func validateSecretSetting(values map[string]string, projections []entities.SecretProjection) error {
	const maxSecretValueBytes = 64 * 1024
	const maxSecretTotalBytes = 768 * 1024
	const maxSecretValues = 64
	if len(values) > maxSecretValues {
		return echo.NewHTTPError(http.StatusRequestEntityTooLarge, "too many secret values")
	}
	totalBytes := 0
	for key, value := range values {
		if strings.TrimSpace(key) == "" || len(key) > 128 {
			return echo.NewHTTPError(http.StatusBadRequest, "secret keys must be between 1 and 128 characters")
		}
		if len(value) > maxSecretValueBytes {
			return echo.NewHTTPError(http.StatusRequestEntityTooLarge, "secret value is too large")
		}
		totalBytes += len(key) + len(value)
	}
	if totalBytes > maxSecretTotalBytes {
		return echo.NewHTTPError(http.StatusRequestEntityTooLarge, "secret values are too large")
	}
	seen := make(map[string]bool)
	for i := range projections {
		projection := &projections[i]
		if _, ok := values[projection.Key]; !ok {
			return echo.NewHTTPError(http.StatusBadRequest, "projection references an unknown key")
		}
		if seen[projection.Key] {
			return echo.NewHTTPError(http.StatusBadRequest, "a key may only have one projection")
		}
		seen[projection.Key] = true
		switch projection.Type {
		case "env":
			if !secretEnvNamePattern.MatchString(projection.EnvName) {
				return echo.NewHTTPError(http.StatusBadRequest, "invalid environment variable name")
			}
		case "file":
			normalized, err := normalizeSecretFilePath(projection.Path)
			if err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, "invalid secret file path")
			}
			projection.Path = normalized
			if projection.Permissions != "" && projection.Permissions != "0400" && projection.Permissions != "0600" {
				return echo.NewHTTPError(http.StatusBadRequest, "secret file permissions must be 0400 or 0600")
			}
		default:
			return echo.NewHTTPError(http.StatusBadRequest, "projection type must be env or file")
		}
	}
	return nil
}

func normalizeSecretFilePath(value string) (string, error) {
	const sessionHome = "/home/agentapi"
	value = strings.TrimSpace(value)
	for _, segment := range strings.Split(filepath.ToSlash(value), "/") {
		if segment == "." || segment == ".." {
			return "", fmt.Errorf("secret file path must not contain traversal segments")
		}
	}
	if value == "" {
		return "", fmt.Errorf("secret file path is required")
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(sessionHome, value)
	}
	value = filepath.Clean(value)
	if value == string(filepath.Separator) {
		return "", fmt.Errorf("secret file path must not be root")
	}
	return value, nil
}

// ComposeSecrets creates all outputs together without loading resolved settings.
func (c *SettingsController) ComposeSecrets(ctx echo.Context) error {
	var req struct {
		Outputs []struct {
			Name        string                               `json:"name"`
			Tags        []string                             `json:"tags"`
			Keys        map[string]repositories.SecretSource `json:"keys"`
			Projections []entities.SecretProjection          `json:"projections"`
		} `json:"outputs"`
	}
	if err := ctx.Bind(&req); err != nil || len(req.Outputs) == 0 || len(req.Outputs) > 64 {
		return echo.ErrBadRequest
	}
	owner := urlutil.DecodeSlashParam(ctx.Param("name"))
	request := ctx.Request().Context()
	now := time.Now().UTC()
	var batch []repositories.SecretComposition
	var result []secretSettingResponse
	for _, out := range req.Outputs {
		id := "sec_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, ok := auth.AuthorizeSettingsSecret(request, owner, id, entities.PermissionSettingsSecretCreate); !ok {
			return echo.ErrForbidden
		}
		if strings.TrimSpace(out.Name) == "" || len(out.Keys) == 0 {
			return echo.ErrBadRequest
		}
		tags, err := normalizeSecretTags(out.Tags)
		if err != nil {
			return err
		}
		names := make(map[string]string, len(out.Keys))
		for key, source := range out.Keys {
			if source.SecretID == "" || source.Key == "" || source.Version < 1 {
				return echo.ErrBadRequest
			}
			if _, ok := auth.AuthorizeSettingsSecret(request, owner, source.SecretID, entities.PermissionSettingsSecretUse); !ok {
				return echo.ErrForbidden
			}
			names[key] = ""
		}
		if err := validateSecretSetting(names, out.Projections); err != nil {
			return err
		}
		meta := entities.SecretSetting{ID: id, Name: strings.TrimSpace(out.Name), Tags: tags, Projections: out.Projections, Version: 1, CreatedAt: now, UpdatedAt: now}
		batch = append(batch, repositories.SecretComposition{Metadata: meta, Sources: out.Keys})
		meta.Values = names
		result = append(result, toSecretSettingResponse(meta))
	}
	store, ok := c.repo.(repositories.SettingsSecretComposer)
	if !ok {
		return echo.ErrInternalServerError
	}
	if err := store.ComposeSettingsSecrets(request, owner, batch); err != nil {
		if errors.Is(err, repositories.ErrSettingsSecretConflict) {
			return echo.NewHTTPError(http.StatusConflict, "secret source, version or size conflict")
		}
		return echo.ErrInternalServerError
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusCreated, map[string]any{"secrets": result})
}
