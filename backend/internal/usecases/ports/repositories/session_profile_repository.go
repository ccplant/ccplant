package repositories

import (
	"context"
	"errors"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

var ErrSessionProfileGraphConflict = errors.New("session profile graph changed during update")

// SessionProfileFilter defines filter criteria for listing session profiles
type SessionProfileFilter struct {
	// UserID filters by user ID
	UserID string
	// Scope filters by resource scope
	Scope entities.ResourceScope
	// TeamID filters by team ID
	TeamID string
	// TeamIDs filters by multiple team IDs
	TeamIDs []string
}

// SessionProfileRepository defines the interface for session profile data persistence
type SessionProfileRepository interface {
	// Create creates a new session profile
	Create(ctx context.Context, profile *entities.SessionProfile, grant auth.ProfileCreateGrant) error

	// Get retrieves a session profile by ID
	Get(ctx context.Context, id string) (*entities.SessionProfile, error)

	// List retrieves session profiles matching the filter
	List(ctx context.Context, filter SessionProfileFilter) ([]*entities.SessionProfile, error)

	// Update updates an existing session profile
	Update(ctx context.Context, profile *entities.SessionProfile, grant auth.ProfileWriteGrant) error

	// Delete removes a session profile by ID
	Delete(ctx context.Context, id string, grant auth.ProfileDeleteGrant) error
}

// SessionProfileCopier creates a new profile from an authorized source revision.
type SessionProfileCopier interface {
	Copy(ctx context.Context, source, destination *entities.SessionProfile, grant auth.ProfileCopyGrant) error
}

// SessionProfileSecretDetacher removes assignments to a Secret in an authorized Settings scope.
type SessionProfileSecretDetacher interface {
	DetachSettingsSecret(ctx context.Context, owner, id string, grant auth.ProfileSecretDetachGrant) error
}

// SessionProfileVersionRepository exposes retained immutable profile revisions.
// Implementations retain the three revisions immediately preceding the current
// version. Rollback creates a new current revision instead of reusing a number.
type SessionProfileVersionRepository interface {
	SessionProfileRepository

	GetVersion(ctx context.Context, id string, version int) (*entities.SessionProfile, error)
	ListVersions(ctx context.Context, id string) ([]*entities.SessionProfile, error)
	Rollback(ctx context.Context, id string, version int, grant auth.ProfileRollbackGrant) (*entities.SessionProfile, error)
}
