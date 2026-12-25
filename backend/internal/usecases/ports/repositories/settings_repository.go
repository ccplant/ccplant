package repositories

import (
	"context"
	"errors"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

var ErrSettingsNotFound = errors.New("settings not found")

// SettingsRepository defines the interface for settings data persistence
type SettingsRepository interface {
	// Save persists settings (creates or updates)
	Save(ctx context.Context, settings *entities.Settings) error

	// FindByName retrieves settings by name
	FindByName(ctx context.Context, name string) (*entities.Settings, error)

	// Delete removes settings by name
	Delete(ctx context.Context, name string) error

	// Exists checks if settings exist for the given name
	Exists(ctx context.Context, name string) (bool, error)

	// List retrieves all settings
	List(ctx context.Context) ([]*entities.Settings, error)
}

// SettingsSecretAppender adds secrets idempotently without replacing other settings.
type SettingsSecretAppender interface {
	AppendSettingsSecrets(ctx context.Context, owner string, secrets []entities.SecretSetting) error
}

// SlackIdentityBindingRepository is implemented by settings stores that can
// atomically claim the globally unique external Slack principal. The binding,
// rather than a DM channel ID, is the authority used by home-channel routing.
type SlackIdentityBindingRepository interface {
	ClaimVerifiedSlackIdentity(ctx context.Context, owner, expectedChallengeHash string, identity *entities.SlackMemberIdentity) error
	ReleaseSlackIdentity(ctx context.Context, owner string, identity *entities.SlackMemberIdentity) error
	ResolveVerifiedSlackIdentity(ctx context.Context, connectionID, workspaceID, memberID string) (string, error)
}
