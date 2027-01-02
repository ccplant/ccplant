package repositories

import (
	"context"
	"errors"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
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
	AppendSettingsSecrets(ctx context.Context, owner string, secrets []entities.SecretSetting, grants []auth.SettingsSecretGrant) error
}

// SlackIdentityBindingRepository is implemented by settings stores that can
// atomically claim the globally unique external Slack principal. The binding,
// rather than a DM channel ID, is the authority used by home-channel routing.
type SlackIdentityBindingRepository interface {
	ResolveVerifiedSlackIdentity(ctx context.Context, connectionID, workspaceID, memberID string) (string, error)
}

var ErrSettingsSecretConflict = errors.New("settings secret changed")

type SettingsSecretWriter interface {
	CompleteSecretDetach(context.Context, string, string, auth.ProfileSecretDetachGrant) error
	CommitSettingsSecret(context.Context, string, entities.SecretSetting, auth.SettingsSecretMutation) error
}

// SettingsSecretMetadataReader returns key names with empty placeholder values.
type SettingsSecretMetadataReader interface {
	ListSettingsSecretMetadata(context.Context, string, auth.SettingsSecretListGrant) ([]entities.SecretSetting, error)
}

var ErrSlackIdentityConflict = errors.New("slack identity changed")

type SlackIdentityWriter interface {
	SaveSlackIdentity(context.Context, *entities.Settings, auth.SlackIdentityMutation) error
}

var ErrSettingsConflict = errors.New("settings changed")

// SecretSource pins a single key to the revision selected by the caller.
type SecretSource struct {
	entities.SecretKeyRef
	Version int64 `json:"version"`
}

type SecretComposition struct {
	Metadata entities.SecretSetting
	Sources  map[string]SecretSource
}

type SettingsSecretComposer interface {
	ComposeSettingsSecrets(context.Context, string, []SecretComposition) error
}
