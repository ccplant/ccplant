package repositories

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// PersonalAPIKeyRepository defines the interface for personal API key persistence
type PersonalAPIKeyRepository interface {
	// FindByUserID retrieves a personal API key by user ID
	FindByUserID(ctx context.Context, userID entities.UserID) (*entities.PersonalAPIKey, error)

	// Save creates a key or conditionally replaces a revoked key.
	Save(ctx context.Context, apiKey *entities.PersonalAPIKey) error

	// Delete revokes the key observed in this operation.
	Delete(ctx context.Context, userID entities.UserID) error

	// List retrieves all personal API keys
	List(ctx context.Context) ([]*entities.PersonalAPIKey, error)
}
