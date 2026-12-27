package controllers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// CredentialsController handles credentials-related HTTP requests
type CredentialsController struct {
	repo repositories.CredentialsRepository
}

// NewCredentialsController creates a new CredentialsController
func NewCredentialsController(repo repositories.CredentialsRepository) *CredentialsController {
	return &CredentialsController{
		repo: repo,
	}
}

// GetName returns the name of this controller for logging
func (c *CredentialsController) GetName() string {
	return "CredentialsController"
}

// CredentialsFileInfo holds per-file-type metadata in a CredentialsResponse.
type CredentialsFileInfo struct {
	Type    string `json:"type"`     // e.g. "codex_auth" or "claude_credentials"
	Path    string `json:"path"`     // absolute path inside the agent container
	HasData bool   `json:"has_data"` // whether content has been uploaded
}

// CredentialsResponse is the response body for credentials (raw data is never returned).
type CredentialsResponse struct {
	Version   string                `json:"version,omitempty"`
	Name      string                `json:"name"`
	HasData   bool                  `json:"has_data"` // true if any file has been uploaded
	Files     []CredentialsFileInfo `json:"files"`    // per-file-type status
	CreatedAt string                `json:"created_at"`
	UpdatedAt string                `json:"updated_at"`
}

// ListCredentialsResponse is the response for listing credentials
type ListCredentialsResponse struct {
	Credentials []CredentialsResponse `json:"credentials"`
}

// GetCredentials handles GET /credentials/:name
// Returns metadata only — the raw credential data is never exposed via the API
func (c *CredentialsController) GetCredentials(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	name := ctx.Param("name")
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Name is required")
	}

	grant, allowed := auth.AuthorizeCredentials(ctx.Request().Context(), name, entities.PermissionCredentialsRead)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "Access denied")
	}

	creds, err := c.repo.FindByName(grant.Bind(ctx.Request().Context()), name)
	if err != nil {
		if errors.Is(err, entities.ErrCredentialConflict) || apierrors.IsConflict(err) {
			return echo.NewHTTPError(http.StatusConflict, "Credentials changed")
		}
		if strings.Contains(err.Error(), "not found") {
			return echo.NewHTTPError(http.StatusNotFound, "Credentials not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get credentials")
	}

	return ctx.JSON(http.StatusOK, c.toResponse(creds))
}

// UploadCredentials handles PUT /credentials/:name?type=<file_type>
// Accepts raw JSON body as credential data.
// The optional `type` query parameter selects which file to update:
//   - "codex_auth"         → ~/.codex/auth.json  (default)
//   - "claude_credentials" → ~/.claude/.credentials.json
//   - "antigravity_auth"   → portable Antigravity Business SSO bundle
//   - "google_adc"         → ~/.config/gcloud/application_default_credentials.json
func (c *CredentialsController) UploadCredentials(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	name := ctx.Param("name")
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Name is required")
	}

	grant, allowed := auth.AuthorizeCredentials(ctx.Request().Context(), name, entities.PermissionCredentialsWrite)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "Access denied")
	}

	// Resolve file type; default to codex_auth for backward compatibility.
	fileType := ctx.QueryParam("type")
	if fileType == "" {
		fileType = sessionsettings.FileTypeCodexAuth
	}
	if _, ok := sessionsettings.ManagedFileTypes[fileType]; !ok {
		return echo.NewHTTPError(http.StatusBadRequest, "Unknown credential file type")
	}

	// Read raw body as JSON.
	var rawData json.RawMessage
	if err := ctx.Bind(&rawData); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid JSON body")
	}
	if len(rawData) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "Request body must not be empty")
	}
	var tmp interface{}
	if err := json.Unmarshal(rawData, &tmp); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Request body must be valid JSON")
	}
	if fileType == sessionsettings.FileTypeGoogleADC && !validGoogleADC(rawData) {
		return echo.NewHTTPError(http.StatusBadRequest, "Request body must be a valid ADC credential JSON")
	}

	creds := entities.NewCredentials(name, rawData)
	creds.SetFileType(fileType)

	if err := c.repo.Save(grant.AtVersion(ctx.QueryParam("expected_version")).Bind(ctx.Request().Context()), creds); err != nil {
		if errors.Is(err, entities.ErrCredentialConflict) || apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
			return echo.NewHTTPError(http.StatusConflict, "Credentials changed")
		}
		log.Printf("[CREDENTIALS] Failed to save credentials %s (type=%s): %v", name, fileType, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to save credentials")
	}

	// Return the aggregate view so the caller sees the full per-file status.
	updated, err := c.repo.FindByName(grant.Bind(ctx.Request().Context()), name)
	if err != nil {
		// Fallback: return what we know.
		return ctx.JSON(http.StatusOK, c.toResponse(creds))
	}
	return ctx.JSON(http.StatusOK, c.toResponse(updated))
}

func validGoogleADC(raw json.RawMessage) bool {
	var document map[string]json.RawMessage
	if json.Unmarshal(raw, &document) != nil {
		return false
	}
	var credentialType string
	if json.Unmarshal(document["type"], &credentialType) != nil {
		return false
	}
	switch credentialType {
	case "authorized_user":
		return len(document["client_id"]) > 0 && len(document["client_secret"]) > 0 && len(document["refresh_token"]) > 0
	case "external_account", "external_account_authorized_user", "impersonated_service_account", "service_account":
		return true
	default:
		return false
	}
}

// DeleteCredentials handles DELETE /credentials/:name
func (c *CredentialsController) DeleteCredentials(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	name := ctx.Param("name")
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Name is required")
	}

	grant, allowed := auth.AuthorizeCredentials(ctx.Request().Context(), name, entities.PermissionCredentialsDelete)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "Access denied")
	}

	err := c.repo.Delete(grant.AtVersion(ctx.QueryParam("expected_version")).Bind(ctx.Request().Context()), name)
	if err != nil {
		if errors.Is(err, entities.ErrCredentialConflict) || apierrors.IsConflict(err) {
			return echo.NewHTTPError(http.StatusConflict, "Credentials changed")
		}
		if strings.Contains(err.Error(), "not found") {
			return echo.NewHTTPError(http.StatusNotFound, "Credentials not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete credentials")
	}

	return ctx.JSON(http.StatusOK, map[string]bool{
		"success": true,
	})
}

// toResponse converts a Credentials entity to a response (raw data is never exposed).
func (c *CredentialsController) toResponse(creds *entities.Credentials) *CredentialsResponse {
	// Build per-file-type status from the stored ManagedFile slice.
	storedPaths := map[string]bool{}
	for _, f := range creds.Files() {
		storedPaths[f.Path] = true
	}

	fileInfos := make([]CredentialsFileInfo, 0, len(sessionsettings.ManagedFileTypeOrder))
	for _, ft := range sessionsettings.ManagedFileTypeOrder {
		path := sessionsettings.ManagedFileTypes[ft]
		fileInfos = append(fileInfos, CredentialsFileInfo{
			Type:    ft,
			Path:    path,
			HasData: storedPaths[path],
		})
	}

	return &CredentialsResponse{
		Name:      creds.Name(),
		Version:   creds.Version,
		HasData:   creds.HasData(),
		Files:     fileInfos,
		CreatedAt: creds.CreatedAt().Format("2006-01-02T15:04:05Z07:00"),
		UpdatedAt: creds.UpdatedAt().Format("2006-01-02T15:04:05Z07:00"),
	}
}
