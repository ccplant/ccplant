package services

import (
	"context"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// AuthService defines the interface for authentication services
type AuthService interface {
	// AuthenticateUser authenticates a user with the given credentials
	AuthenticateUser(ctx context.Context, credentials *Credentials) (*entities.User, error)

	// ValidateAPIKey validates an API key and returns the associated user
	ValidateAPIKey(ctx context.Context, apiKey string) (*entities.User, error)

	// ValidatePermission checks if a user has a specific permission
	ValidatePermission(ctx context.Context, user *entities.User, permission entities.Permission) error

	// GenerateAPIKey generates a new API key for a user
	GenerateAPIKey(ctx context.Context, userID entities.UserID, permissions []entities.Permission) (*APIKey, error)

	// RevokeAPIKey revokes an existing API key
	RevokeAPIKey(ctx context.Context, apiKey string) error

	// RefreshUserInfo refreshes user information from external sources
	RefreshUserInfo(ctx context.Context, user *entities.User) (*entities.User, error)
}

// Credentials represents authentication credentials
type Credentials struct {
	Type     CredentialType
	Username string
	Password string
	Token    string
	APIKey   string
}

// CredentialType represents the type of credentials
type CredentialType string

const (
	CredentialTypePassword CredentialType = "password"
	CredentialTypeToken    CredentialType = "token"
	CredentialTypeAPIKey   CredentialType = "api_key"
)

// APIKey represents an API key
type APIKey struct {
	Key         string
	UserID      entities.UserID
	Permissions []entities.Permission
	ExpiresAt   *string
	CreatedAt   string
}
