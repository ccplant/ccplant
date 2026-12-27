package personal_api_key

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// GetOrCreatePersonalAPIKeyUseCase handles getting or creating a personal API key for a user
type GetOrCreatePersonalAPIKeyUseCase struct {
	apiKeyRepo repositories.PersonalAPIKeyRepository
}

var ErrInvalidGrant = errors.New("invalid personal API key grant")

type Metadata struct {
	UserID    entities.UserID `json:"user_id"`
	Exists    bool            `json:"exists"`
	CreatedAt *time.Time      `json:"created_at,omitempty"`
}

func (uc *GetOrCreatePersonalAPIKeyUseCase) Read(ctx context.Context, grant auth.PersonalAPIKeyReadGrant) (Metadata, error) {
	owner, ok := grant.Owner(ctx)
	if !ok {
		return Metadata{}, ErrInvalidGrant
	}
	key, err := uc.apiKeyRepo.FindByUserID(ctx, owner)
	if errors.Is(err, entities.ErrPersonalAPIKeyNotFound) {
		return Metadata{UserID: owner}, nil
	}
	if err != nil {
		return Metadata{}, err
	}
	created := key.CreatedAt()
	return Metadata{UserID: owner, Exists: true, CreatedAt: &created}, nil
}

func (uc *GetOrCreatePersonalAPIKeyUseCase) Issue(ctx context.Context, grant auth.PersonalAPIKeyIssueGrant) (*entities.PersonalAPIKey, error) {
	owner, ok := grant.Owner(ctx)
	if !ok {
		return nil, ErrInvalidGrant
	}
	return uc.Execute(ctx, owner)
}

func (uc *GetOrCreatePersonalAPIKeyUseCase) Revoke(ctx context.Context, grant auth.PersonalAPIKeyRevokeGrant) error {
	owner, ok := grant.Owner(ctx)
	if !ok {
		return ErrInvalidGrant
	}
	return uc.apiKeyRepo.Delete(ctx, owner)
}

// NewGetOrCreatePersonalAPIKeyUseCase creates a new GetOrCreatePersonalAPIKeyUseCase
func NewGetOrCreatePersonalAPIKeyUseCase(
	apiKeyRepo repositories.PersonalAPIKeyRepository,
) *GetOrCreatePersonalAPIKeyUseCase {
	return &GetOrCreatePersonalAPIKeyUseCase{
		apiKeyRepo: apiKeyRepo,
	}
}

// Execute gets or creates a key for an owner resolved by the session runtime.
func (uc *GetOrCreatePersonalAPIKeyUseCase) Execute(ctx context.Context, userID entities.UserID) (*entities.PersonalAPIKey, error) {
	key, err := uc.apiKeyRepo.FindByUserID(ctx, userID)
	if !errors.Is(err, entities.ErrPersonalAPIKeyNotFound) {
		return key, err
	}
	generated, err := generateAPIKey()
	if err != nil {
		return nil, fmt.Errorf("generate personal API key: %w", err)
	}
	key = entities.NewPersonalAPIKey(userID, generated)
	if err := uc.apiKeyRepo.Save(ctx, key); err != nil {
		if errors.Is(err, entities.ErrPersonalAPIKeyConflict) {
			winner, findErr := uc.apiKeyRepo.FindByUserID(ctx, userID)
			if errors.Is(findErr, entities.ErrPersonalAPIKeyNotFound) {
				return nil, entities.ErrPersonalAPIKeyConflict
			}
			return winner, findErr
		}
		return nil, fmt.Errorf("save personal API key: %w", err)
	}
	return key, nil
}

// generateAPIKey generates a random API key
func generateAPIKey() (string, error) {
	keyBytes := make([]byte, 32)
	if _, err := rand.Read(keyBytes); err != nil {
		return "", err
	}
	return "ap_" + hex.EncodeToString(keyBytes), nil
}
