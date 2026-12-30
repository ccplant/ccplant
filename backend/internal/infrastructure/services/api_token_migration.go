package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/apitoken"
)

const migrationSourceTeam = "team-config"

var defaultMigrationPermissions = []entities.Permission{
	entities.PermissionSessionCreate,
	entities.PermissionSessionRead,
	entities.PermissionSessionUpdate,
	entities.PermissionSessionDelete,
}

// APITokenAnnotator can apply provenance annotations to a migrated token.
// The concrete Kubernetes repository implements it; other implementations
// may no-op. Using an interface keeps the services package from depending on
// the concrete repositories package.
type APITokenAnnotator interface {
	ApplyMigrationAnnotations(ctx context.Context, tokenID, source, sourceID string) error
}

// MigrateAPITokens imports legacy team service accounts.
func MigrateAPITokens(
	ctx context.Context,
	authService *SimpleAuthService,
	tokenRepo repositories.APITokenRepository,
	teamConfigRepo repositories.TeamConfigRepository,
	annotator APITokenAnnotator,
) error {
	log.Println("[MIGRATE] starting API token migration...")
	teamCount, err := migrateTeamServiceAccounts(ctx, authService, tokenRepo, teamConfigRepo, annotator)
	if err != nil {
		return fmt.Errorf("team service account migration failed: %w", err)
	}
	log.Printf("[MIGRATE] api token migration completed: %d team migrated", teamCount)
	return nil
}

func migrateTeamServiceAccounts(
	ctx context.Context,
	authService *SimpleAuthService,
	tokenRepo repositories.APITokenRepository,
	teamConfigRepo repositories.TeamConfigRepository,
	annotator APITokenAnnotator,
) (int, error) {
	if teamConfigRepo == nil || tokenRepo == nil {
		return 0, nil
	}
	teamConfigs, err := teamConfigRepo.List(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to list legacy team configs: %w", err)
	}
	count := 0
	for _, tc := range teamConfigs {
		sa := tc.ServiceAccount()
		if sa == nil {
			continue
		}
		teamID := tc.TeamID()
		secret := sa.APIKey()
		if teamID == "" || secret == "" {
			return 0, fmt.Errorf("legacy team config %q has empty team/secret", teamID)
		}
		tokenID := apitoken.MigrationTokenID("team-" + teamID)
		perms := sa.Permissions()
		if len(perms) == 0 {
			perms = defaultMigrationPermissions
		}
		token := buildMigrationTeamToken(tokenID, secret, teamID, sa.UserID(), perms, sa.CreatedAt(), sa.UpdatedAt())

		created, err := idempotentCreate(ctx, tokenRepo, token)
		if err != nil {
			return 0, fmt.Errorf("migrate team service account for team %s: %w", teamID, err)
		}
		if created {
			count++
		}
		if annotator != nil {
			if err := annotator.ApplyMigrationAnnotations(ctx, tokenID, migrationSourceTeam, teamID); err != nil {
				return 0, fmt.Errorf("annotate migrated team token %s: %w", tokenID, err)
			}
		}
		if authService != nil {
			if err := authService.LoadAPIToken(ctx, token); err != nil {
				return 0, fmt.Errorf("load migrated team token for team %s: %w", teamID, err)
			}
		}
	}
	return count, nil
}

func buildMigrationTeamToken(id, secret, teamID string, userID entities.UserID, perms []entities.Permission, createdAt, updatedAt time.Time) *entities.APIToken {
	return entities.RestoreAPIToken(
		id, secret, apitoken.DisplayPrefix(secret), "migrated",
		entities.APITokenScopeTeam, userID, teamID,
		entities.MigratedTokenPermissions(perms), nil, userID,
		createdAt, updatedAt,
	)
}

// idempotentCreate creates a token, treating AlreadyExists as already
// migrated only when the stored secret matches. On a secret mismatch it fails
// safely (returns an error) without overwriting either record.
func idempotentCreate(ctx context.Context, repo repositories.APITokenRepository, token *entities.APIToken) (bool, error) {
	err := repo.Create(ctx, token)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, entities.ErrAPITokenAlreadyExists) {
		return false, err
	}
	existing, getErr := repo.GetByID(ctx, token.ID())
	if getErr != nil {
		return false, fmt.Errorf("existing migrated token could not be read: %w", getErr)
	}
	if existing.Secret() != token.Secret() {
		return false, fmt.Errorf("migration id %s already in use with a different secret; refusing to overwrite", token.ID())
	}
	return false, nil // already migrated
}
