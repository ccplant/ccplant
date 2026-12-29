package services

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/apitoken"
)

type personalAPIKeyLookup interface {
	FindByUserID(context.Context, entities.UserID) (*entities.PersonalAPIKey, error)
	FindBySecret(context.Context, string) (*entities.PersonalAPIKey, error)
}

func (s *SimpleAuthService) SetPersonalAPIKeyLookup(lookup personalAPIKeyLookup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.personalKeyLookup = lookup
}

func (s *SimpleAuthService) authenticateStoredPersonalKey(ctx context.Context, secret string) (*entities.User, error) {
	s.mu.RLock()
	lookup := s.personalKeyLookup
	s.mu.RUnlock()
	random, ok := strings.CutPrefix(secret, "ap_")
	if lookup == nil || !ok || len(random) != 64 {
		return nil, errors.New("invalid API key")
	}
	if _, err := hex.DecodeString(random); err != nil {
		return nil, errors.New("invalid API key")
	}
	key, err := lookup.FindBySecret(ctx, secret)
	if err != nil {
		return nil, errors.New("invalid API key")
	}
	if err := s.validatePersonalKeyOwner(ctx, key.UserID()); err != nil {
		return nil, err
	}
	user := entities.NewUser(key.UserID(), entities.UserTypeRegular, string(key.UserID()))
	user.SetPermissions(entities.StripLegacyMemoryPermissions(append(defaultMigrationPermissions, entities.DefaultInteractiveResourcePermissions()...)))
	return user, nil
}

func (s *SimpleAuthService) validateStoredPersonalKey(ctx context.Context, userID entities.UserID, secret string) error {
	s.mu.RLock()
	lookup := s.personalKeyLookup
	s.mu.RUnlock()
	if lookup == nil {
		return nil
	}
	key, err := lookup.FindByUserID(ctx, userID)
	if err != nil || key == nil || subtle.ConstantTimeCompare([]byte(key.APIKey()), []byte(secret)) != 1 {
		return errors.New("invalid API key")
	}
	return s.validatePersonalKeyOwner(ctx, userID)
}

func (s *SimpleAuthService) validatePersonalKeyOwner(ctx context.Context, owner entities.UserID) error {
	s.mu.RLock()
	localUsers := s.localUserRepo
	s.mu.RUnlock()
	if localUsers == nil {
		return nil
	}
	user, err := localUsers.LookupForAuthentication(ctx, owner)
	if errors.Is(err, entities.ErrLocalUserNotFound) {
		return nil
	}
	if err != nil || user.Status != entities.UserStatusActive {
		return errors.New("personal API key owner is unavailable")
	}
	return nil
}

func (s *SimpleAuthService) authenticateNamedAPIKey(ctx context.Context, secret string, record *apiTokenRecord, localUsers repositories.LocalUserAuthenticator) (*entities.User, error) {
	// Never let a malformed named token appear as a legacy credential or
	// expose the credential itself as its public identifier.
	if strings.TrimSpace(record.tokenID) == "" || record.tokenID == secret {
		return nil, errors.New("invalid API key")
	}
	if record.scope == entities.APITokenScopeUser && record.tokenID == apitoken.MigrationTokenID("personal-"+string(record.userID)) {
		if err := s.validateStoredPersonalKey(ctx, record.userID, secret); err != nil {
			return nil, err
		}
	}
	return validateAPITokenRecord(ctx, record, localUsers, time.Now())
}

// AuthorizeSessionCompletion rechecks the caller's authority before delivery.
// A revoked token may still be in the authentication cache on another replica,
// so only the persisted record is authoritative here. A lookup error is retryable.
func (s *SimpleAuthService) AuthorizeSessionCompletion(ctx context.Context, ownerID, tokenID string) (bool, error) {
	if strings.TrimSpace(ownerID) == "" {
		return false, nil
	}
	s.mu.RLock()
	tokens, localUsers, personalKeys := s.apiTokenRepo, s.localUserRepo, s.personalKeyLookup
	s.mu.RUnlock()

	owner := entities.UserID(ownerID)
	if localUsers != nil {
		local, err := localUsers.LookupForAuthentication(ctx, owner)
		switch {
		case errors.Is(err, entities.ErrLocalUserDeleted):
			return false, nil
		case errors.Is(err, entities.ErrLocalUserNotFound):
			// External identities need not have a local account.
		case err != nil:
			return false, err
		case local == nil || local.ID != owner || local.Status != entities.UserStatusActive:
			return false, nil
		}
	}
	if tokenID == "" {
		return true, nil
	}
	if tokens == nil {
		return false, errors.New("API token repository unavailable")
	}
	token, err := tokens.GetByID(ctx, tokenID)
	if errors.Is(err, entities.ErrAPITokenNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if token == nil || token.ID() != tokenID || token.Scope() != entities.APITokenScopeUser ||
		token.UserID() != owner || token.TeamID() != "" || token.IsExpired() ||
		!token.HasPermission(entities.PermissionSessionSendMessage) || !token.HasPermission(entities.PermissionSessionStatus) {
		return false, nil
	}
	// A migrated personal token is also invalidated by rotating or revoking
	// the original personal key, independently of the named token record.
	if tokenID == apitoken.MigrationTokenID("personal-"+ownerID) && personalKeys != nil {
		key, err := personalKeys.FindByUserID(ctx, owner)
		if errors.Is(err, entities.ErrPersonalAPIKeyNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return key != nil && key.UserID() == owner && subtle.ConstantTimeCompare([]byte(key.APIKey()), []byte(token.Secret())) == 1, nil
	}
	return true, nil
}
