package controllers

import (
	"context"
	"log"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// GetOrCreatePersonalAPIKeyUseCase defines the interface for personal API key use case
type GetOrCreatePersonalAPIKeyUseCase interface {
	Execute(ctx context.Context, userID entities.UserID) (*entities.PersonalAPIKey, error)
	Find(ctx context.Context, userID entities.UserID) (*entities.PersonalAPIKey, error)
}

// AuthServiceForPersonalAPIKey defines the interface for auth service methods needed by this controller
type AuthServiceForPersonalAPIKey interface {
	LoadPersonalAPIKey(ctx context.Context, apiKey *entities.PersonalAPIKey) error
}

// PersonalAPIKeyController handles personal API key related requests
type PersonalAPIKeyController struct {
	getOrCreateAPIKeyUC GetOrCreatePersonalAPIKeyUseCase
	authService         AuthServiceForPersonalAPIKey
}

// NewPersonalAPIKeyController creates a new PersonalAPIKeyController
func NewPersonalAPIKeyController(
	getOrCreateAPIKeyUC GetOrCreatePersonalAPIKeyUseCase,
	authService AuthServiceForPersonalAPIKey,
) *PersonalAPIKeyController {
	return &PersonalAPIKeyController{
		getOrCreateAPIKeyUC: getOrCreateAPIKeyUC,
		authService:         authService,
	}
}

// GetOrCreatePersonalAPIKey handles POST /users/me/api-key.
func (c *PersonalAPIKeyController) GetOrCreatePersonalAPIKey(ctx echo.Context) error {
	setSensitiveResponseHeaders(ctx)
	userID, err := authorizePersonalAPIKey(ctx, entities.PermissionPersonalAPIKeyIssue)
	if err != nil {
		return err
	}

	// Execute use case
	apiKey, err := c.getOrCreateAPIKeyUC.Execute(ctx.Request().Context(), userID)
	if err != nil {
		log.Printf("Failed to get or create personal API key for user %s: %v", userID, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get or create personal API key")
	}

	// Load the API key into auth service for immediate use
	if c.authService != nil {
		if err := c.authService.LoadPersonalAPIKey(ctx.Request().Context(), apiKey); err != nil {
			log.Printf("Warning: failed to load personal API key into auth service for user %s: %v", userID, err)
			// Don't fail the request, just log the warning
		} else {
			log.Printf("Loaded personal API key into auth service for user: %s", userID)
		}
	}

	response := map[string]interface{}{
		"user_id":    string(apiKey.UserID()),
		"api_key":    apiKey.APIKey(), // Return full key (user should save this)
		"created_at": apiKey.CreatedAt(),
		"updated_at": apiKey.UpdatedAt(),
	}

	return ctx.JSON(http.StatusOK, response)
}

// GetPersonalAPIKeyMetadata is intentionally read-only. It reports whether a
// key exists without creating one or returning bearer credential material.
func (c *PersonalAPIKeyController) GetPersonalAPIKeyMetadata(ctx echo.Context) error {
	setSensitiveResponseHeaders(ctx)
	userID, err := authorizePersonalAPIKey(ctx, entities.PermissionPersonalAPIKeyRead)
	if err != nil {
		return err
	}
	apiKey, err := c.getOrCreateAPIKeyUC.Find(ctx.Request().Context(), userID)
	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"user_id": string(userID),
		"exists":  err == nil && apiKey != nil,
	})
}

func authorizePersonalAPIKey(ctx echo.Context, permission entities.Permission) (entities.UserID, error) {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
	if !ok {
		return "", echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	identity := actor.StorageIdentity()
	if identity.UserID == "" || identity.ActorID != identity.UserID || !actor.HasPermission(permission) {
		return "", echo.NewHTTPError(http.StatusForbidden, "insufficient permissions")
	}
	return entities.UserID(identity.UserID), nil
}

func setSensitiveResponseHeaders(ctx echo.Context) {
	ctx.Response().Header().Set("Cache-Control", "no-store, private")
	ctx.Response().Header().Set("Pragma", "no-cache")
}
