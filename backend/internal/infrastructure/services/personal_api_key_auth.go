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
	if record.scope == entities.APITokenScopeUser && record.tokenID == apitoken.MigrationTokenID("personal-"+string(record.userID)) {
		if err := s.validateStoredPersonalKey(ctx, record.userID, secret); err != nil {
			return nil, err
		}
	}
	return validateAPITokenRecord(ctx, record, localUsers, time.Now())
}
