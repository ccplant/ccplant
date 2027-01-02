package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

// apiTokenRecord is the in-memory representation of a named API token used
// for fast authentication lookups and immediate revocation.
type apiTokenRecord struct {
	legacyGoogleConnectionPermissions bool
	legacyGitHubConnectionPermissions bool
	legacyLocalUserPermissions        bool
	legacySharePermissions            bool
	legacySessionPoolPermissions      bool
	legacyAPITokenPermissions         bool
	legacyWebhookPermissions          bool
	legacySlackBotPermissions         bool
	legacySchedulePermissions         bool
	legacySessionManagerPermissions   bool
	legacySessionPermissions          bool
	legacyAddonPermissions            bool
	legacyCodexPermissions            bool
	legacyAntigravityPermissions      bool
	legacyTeamPermissions             bool
	legacyMembershipPermissions       bool
	legacyRunnerPermissions           bool
	legacyNotificationPermissions     bool
	legacySessionSecretPermissions    bool
	legacySandboxDomainPermissions    bool
	legacySandboxPolicyPermissions    bool
	legacySlackIdentityPermissions    bool
	legacyCredentialPermissions       bool
	legacySettingsSecretPermissions   bool
	legacySettingsPermissions         bool
	legacyUserFilePermissions         bool
	tokenID                           string
	userID                            entities.UserID
	scope                             entities.APITokenScope
	teamID                            string
	permissions                       []entities.Permission
	expiresAt                         *time.Time
}

type GitHubConnectionCredentialResolver interface {
	ResolveGitHubConnectionCredential(context.Context, string) (*auth.GitHubConnectionCredential, error)
}

// SimpleAuthService implements AuthService with simple in-memory authentication
type SimpleAuthService struct {
	brokerSessions            repositories.SessionManager
	brokerRoutes              repositories.SessionRouteRepository
	mu                        sync.RWMutex
	apiTokenLifecycleMu       sync.RWMutex
	apiKeys                   map[string]*services.APIKey
	users                     map[entities.UserID]*entities.User
	keyToUserID               map[string]entities.UserID
	apiKeyConnections         map[string]apiKeyConnection
	apiTokens                 map[string]*apiTokenRecord // keyed by plaintext secret
	apiTokenRepo              repositories.APITokenRepository
	localUserRepo             repositories.LocalUserAuthenticator
	githubProvider            *auth.GitHubAuthProvider
	githubAuthConfig          *config.GitHubAuthConfig
	githubCredentialResolver  GitHubConnectionCredentialResolver
	githubConnectionProviders map[string]*auth.GitHubAuthProvider
	teamConfigRepo            repositories.TeamConfigRepository
	teamDiscovery             []config.TeamDiscoveryRule
	githubMembershipResolver  interface {
		ResolveTeamMemberships(context.Context, string) ([]auth.GitHubTeamMembership, bool, error)
	}

	// shadowedSecrets records every plaintext secret that has ever been
	// registered as a named API token (via LoadAPIToken or ReconcileAPITokens).
	// For such a secret the named-token store (apiTokens) is authoritative and
	// the legacy apiKeys map must NEVER be consulted for it. This is what
	// makes revocation of a migrated legacy credential stick: a legacy
	// team secret that has been migrated into a named token lives in
	// BOTH apiKeys (loaded by the legacy bootstrap) and apiTokens (loaded by
	// migration). Deleting the named token only removes it from apiTokens, so
	// without shadowing ValidateAPIKey would fall back to apiKeys and keep
	// accepting the supposedly revoked credential. Because shadowedSecrets is
	// sticky (revoking or reconciling away a token never unshadows its
	// secret), re-loading the legacy credential later cannot revive it either.
	shadowedSecrets map[string]struct{}
}

type apiKeyConnection struct {
	provider     string
	connectionID string
}

func (s *SimpleAuthService) SetGitHubConnectionCredentialResolver(resolver GitHubConnectionCredentialResolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.githubCredentialResolver = resolver
}

// ResolveGitHubConnectionCredential exposes the already-wired verifier to the
// HTTP authentication adapter so downstream session creation receives the raw
// GitHub token and its verified connection ID, never the signed envelope.
func (s *SimpleAuthService) ResolveGitHubConnectionCredential(ctx context.Context, credential string) (*auth.GitHubConnectionCredential, error) {
	s.mu.RLock()
	resolver := s.githubCredentialResolver
	s.mu.RUnlock()
	if resolver == nil {
		return nil, errors.New("GitHub connection authentication is unavailable")
	}
	return resolver.ResolveGitHubConnectionCredential(ctx, credential)
}

func (s *SimpleAuthService) SetGitHubMembershipResolver(resolver interface {
	ResolveTeamMemberships(context.Context, string) ([]auth.GitHubTeamMembership, bool, error)
}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.githubMembershipResolver = resolver
}

// NewSimpleAuthService creates a new SimpleAuthService
func NewSimpleAuthService() *SimpleAuthService {
	return &SimpleAuthService{
		apiKeys:                   make(map[string]*services.APIKey),
		users:                     make(map[entities.UserID]*entities.User),
		keyToUserID:               make(map[string]entities.UserID),
		apiKeyConnections:         make(map[string]apiKeyConnection),
		apiTokens:                 make(map[string]*apiTokenRecord),
		shadowedSecrets:           make(map[string]struct{}),
		githubConnectionProviders: make(map[string]*auth.GitHubAuthProvider),
	}
}

// SetAPIKeyConnection records which external connection created a temporary
// login API key.
func (s *SimpleAuthService) SetAPIKeyConnection(apiKey, provider, connectionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.apiKeyConnections == nil {
		s.apiKeyConnections = make(map[string]apiKeyConnection)
	}
	s.apiKeyConnections[apiKey] = apiKeyConnection{provider: provider, connectionID: connectionID}
}

// ResolveAPIKeyConnection returns the external connection that issued a
// temporary login API key, if any.
func (s *SimpleAuthService) ResolveAPIKeyConnection(apiKey string) (string, string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	connection, ok := s.apiKeyConnections[apiKey]
	return connection.provider, connection.connectionID, ok
}

// markShadowedLocked records a secret as authoritative under the named-token
// store. Once shadowed, the legacy apiKeys entry (if any) is never consulted
// for this secret again. Shadowing is monotonic: nothing unshadows a secret
// for the lifetime of the process, so revoking or reconciling away the named
// token cannot let a leftover/reloaded legacy credential back in. Must be
// called with s.mu held for writing.
func (s *SimpleAuthService) markShadowedLocked(secret string) {
	if secret == "" {
		return
	}
	if s.shadowedSecrets == nil {
		s.shadowedSecrets = make(map[string]struct{})
	}
	s.shadowedSecrets[secret] = struct{}{}
}

// IsShadowedLegacySecret reports whether the given plaintext secret has been
// registered as a named token and therefore must authenticate only through
// the named-token store. Used by tests.
func (s *SimpleAuthService) IsShadowedLegacySecret(secret string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.shadowedSecrets[secret]
	return ok
}

// SetAPITokenRepository wires the named API token repository so the auth
// service can periodically reconcile its in-memory token map against the
// authoritative Kubernetes Secret store. This is what makes revocation of a
// named token eventually consistent across replicas: when a token is deleted
// on one replica, every other replica drops it from its in-memory map on the
// next reconciliation pass. Without this, a replica would keep accepting a
// deleted named token for the lifetime of its process. Static
// API keys live in the separate apiKeys map and are unaffected.
func (s *SimpleAuthService) SetAPITokenRepository(repo repositories.APITokenRepository) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiTokenRepo = repo
}

func (s *SimpleAuthService) SetLocalUserRepository(repo repositories.LocalUserAuthenticator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.localUserRepo = repo
}

// ReconcileAPITokens refreshes the in-memory named-token map from the
// repository. Tokens that no longer exist in the store (deleted on another
// replica) are dropped from memory; tokens created on another replica are
// loaded. It is safe to call concurrently with authentication since it holds
// the write lock only while swapping in the freshly built map. The legacy
// apiKeys map is untouched so static API keys remain compatible.
//
// Revocation of a named token is therefore immediate on the replica that
// performs the delete (RevokeAPIToken) and eventually consistent across other
// replicas (bounded by the reconciliation cadence). Global immediate
// revocation across replicas is intentionally NOT claimed.
func (s *SimpleAuthService) ReconcileAPITokens(ctx context.Context) error {
	// Keep reconciliation and local create/revoke in one serialization domain.
	// In particular, a snapshot read before repository deletion must not be
	// installed after RevokeAPIToken returns and revive the deleted token.
	s.apiTokenLifecycleMu.Lock()
	defer s.apiTokenLifecycleMu.Unlock()
	s.mu.RLock()
	repo := s.apiTokenRepo
	s.mu.RUnlock()
	if repo == nil {
		return nil
	}
	tokens, err := repo.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("reconcile api tokens: list: %w", err)
	}
	next := make(map[string]*apiTokenRecord, len(tokens))
	for _, t := range tokens {
		next[t.Secret()] = &apiTokenRecord{
			tokenID:                           t.ID(),
			userID:                            t.UserID(),
			scope:                             t.Scope(),
			teamID:                            t.TeamID(),
			permissions:                       t.Permissions(),
			expiresAt:                         t.ExpiresAt(),
			legacyGoogleConnectionPermissions: t.HasLegacyGoogleConnectionPermissions(),
			legacyGitHubConnectionPermissions: t.HasLegacyGitHubConnectionPermissions(),
			legacyLocalUserPermissions:        t.HasLegacyLocalUserPermissions(),
			legacySharePermissions:            t.HasLegacySharePermissions(),
			legacySessionPoolPermissions:      t.HasLegacySessionPoolPermissions(),
			legacyAPITokenPermissions:         t.HasLegacyAPITokenPermissions(),
			legacyWebhookPermissions:          t.HasLegacyWebhookPermissions(),
			legacySlackBotPermissions:         t.HasLegacySlackBotPermissions(),
			legacySchedulePermissions:         t.HasLegacySchedulePermissions(),
			legacySessionManagerPermissions:   t.HasLegacySessionManagerPermissions(),
			legacySessionPermissions:          t.HasLegacySessionPermissions(),
			legacyAddonPermissions:            t.HasLegacyAddonPermissions(),
			legacyCodexPermissions:            t.HasLegacyCodexPermissions(),
			legacyAntigravityPermissions:      t.HasLegacyAntigravityPermissions(),
			legacyTeamPermissions:             t.HasLegacyTeamPermissions(),
			legacyMembershipPermissions:       t.HasLegacyMembershipPermissions(),
			legacyRunnerPermissions:           t.HasLegacyRunnerPermissions(),
			legacyNotificationPermissions:     t.HasLegacyNotificationPermissions(),
			legacySessionSecretPermissions:    t.HasLegacySessionSecretPermissions(),
			legacySandboxDomainPermissions:    t.HasLegacySandboxDomainPermissions(),
			legacySandboxPolicyPermissions:    t.HasLegacySandboxPolicyPermissions(),
			legacySlackIdentityPermissions:    t.HasLegacySlackIdentityPermissions(),
			legacyCredentialPermissions:       t.HasLegacyCredentialPermissions(),
			legacySettingsSecretPermissions:   t.HasLegacySettingsSecretPermissions(),
			legacySettingsPermissions:         t.HasLegacySettingsPermissions(),
			legacyUserFilePermissions:         t.HasLegacyUserFilePermissions(),
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiTokens = next
	// Any secret currently present in the store is authoritative under the
	// named-token system; shadow it so the legacy apiKeys map is bypassed for
	// it. This is a union (monotonic): secrets of tokens that have since been
	// deleted are NOT unshadowed, so a stale/reloaded legacy entry cannot
	// revive a revoked migrated credential after reconciliation.
	for secret := range next {
		s.markShadowedLocked(secret)
	}
	return nil
}

// SetGitHubAuthConfig sets the GitHub authentication configuration.
// If a provider has already been set via SetGitHubProvider, it is preserved.
// Otherwise a new GitHubAuthProvider is created from the config.
func (s *SimpleAuthService) SetGitHubAuthConfig(cfg *config.GitHubAuthConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.githubAuthConfig = cfg
	if cfg != nil && cfg.Enabled && s.githubProvider == nil {
		s.githubProvider = auth.NewGitHubAuthProvider(cfg)
	}
}

// SetGitHubProvider injects a pre-configured GitHubAuthProvider.
// This allows the caller to supply a provider that already has optional
// dependencies (e.g. TeamMappingRepository) wired in.
func (s *SimpleAuthService) SetGitHubProvider(provider *auth.GitHubAuthProvider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.githubProvider = provider
}

// SetTeamMembershipResolver wires persistent ccplant teams and discovery
// rules into GitHub authentication.
func (s *SimpleAuthService) SetTeamMembershipResolver(repo repositories.TeamConfigRepository, rules []config.TeamDiscoveryRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.teamConfigRepo = repo
	s.teamDiscovery = append([]config.TeamDiscoveryRule(nil), rules...)
}

func (s *SimpleAuthService) resolveTeamMemberships(ctx context.Context, user *entities.User, memberships []entities.GitHubTeamMembership) error {
	s.mu.RLock()
	repo := s.teamConfigRepo
	membershipsSource := s.githubMembershipResolver
	rules := append([]config.TeamDiscoveryRule(nil), s.teamDiscovery...)
	s.mu.RUnlock()
	if repo == nil {
		return nil
	}
	resolver := NewTeamMembershipResolver(repo, rules)
	teamIDs, resolved, err := resolver.ResolveForPrincipal(ctx, memberships, string(user.ID()))
	if err != nil {
		return err
	}
	if direct, ok := membershipsSource.(interface {
		DirectTeamIDs(context.Context, string) ([]string, error)
	}); ok {
		ids, readErr := direct.DirectTeamIDs(ctx, string(user.ID()))
		if readErr != nil {
			return readErr
		}
		for _, id := range ids {
			t, findErr := repo.FindByTeamID(ctx, id)
			if findErr == nil && t != nil && t.TeamID() == id && t.PrincipalID() == id && len(t.OwnerIDs()) > 0 {
				if !resolved {
					for _, m := range memberships {
						teamIDs = append(teamIDs, m.Organization+"/"+m.TeamSlug)
					}
				}
				teamIDs = append(teamIDs, id)
				resolved = true
			}
		}
		slices.Sort(teamIDs)
		teamIDs = slices.Compact(teamIDs)
	}
	if resolved {
		user.SetResolvedTeamIDs(teamIDs)
	} else {
		user.ClearResolvedTeamIDs()
	}
	return nil
}

// ResolveTeamMemberships maps provider memberships to canonical ccplant team
// principals before the user is registered with the authentication service.
func (s *SimpleAuthService) ResolveTeamMemberships(ctx context.Context, user *entities.User, memberships []entities.GitHubTeamMembership) error {
	return s.resolveTeamMemberships(ctx, user, memberships)
}

// AuthenticateUser authenticates a user with the given credentials
func (s *SimpleAuthService) AuthenticateUser(ctx context.Context, credentials *services.Credentials) (*entities.User, error) {
	if credentials == nil {
		return nil, errors.New("credentials cannot be nil")
	}

	switch credentials.Type {
	case services.CredentialTypePassword:
		return s.authenticateWithPassword(credentials.Username, credentials.Password)
	case services.CredentialTypeToken:
		return s.authenticateWithToken(ctx, credentials.Token)
	case services.CredentialTypeAPIKey:
		return s.authenticateWithAPIKey(credentials.APIKey)
	default:
		return nil, fmt.Errorf("unsupported credential type: %s", credentials.Type)
	}
}

// ValidateAPIKey validates an API key and returns the associated user
func (s *SimpleAuthService) ValidateAPIKey(ctx context.Context, apiKey string) (*entities.User, error) {
	user, err := s.validateAPIKey(ctx, apiKey)
	if err != nil || user.UserType() == entities.UserTypeServiceAccount {
		return user, err
	}

	// Application sessions can reuse the same API key across team changes.
	// Resolve ownership from storage on a request-local user.
	return s.resolveApplicationMemberships(ctx, user.Clone())
}

// ScheduleTeams uses the same expiring provider cache and direct memberships
// as authentication. A captured list from schedule creation is not authority.
func (s *SimpleAuthService) ScheduleTeams(ctx context.Context, id string) ([]string, error) {
	user, err := s.resolveApplicationMemberships(ctx, entities.NewUser(entities.UserID(id), entities.UserTypeRegular, id))
	if err != nil {
		return nil, err
	}
	if ids, resolved := user.ResolvedTeamIDs(); resolved {
		return ids, nil
	}
	var teams []string
	if info := user.GitHubInfo(); info != nil {
		for _, m := range info.Teams() {
			teams = append(teams, m.Organization+"/"+m.TeamSlug)
		}
	}
	return teams, nil
}
func (s *SimpleAuthService) resolveApplicationMemberships(ctx context.Context, user *entities.User) (*entities.User, error) {
	var memberships []entities.GitHubTeamMembership
	s.mu.RLock()
	source, provider := s.githubMembershipResolver, s.githubProvider
	s.mu.RUnlock()
	if resolver, ok := source.(interface {
		ApplicationMemberships(context.Context, string) ([]auth.GitHubTeamMembership, bool, error)
	}); ok {
		external, builtIn, loadErr := resolver.ApplicationMemberships(ctx, string(user.ID()))
		if loadErr != nil {
			external = nil
			builtIn = false
		}
		if builtIn && provider != nil {
			if teams, found, err := provider.CachedTeamMemberships(ctx, string(user.ID())); err == nil && found {
				external = append(external, teams...)
			}
		}
		for _, team := range external {
			memberships = append(memberships, entities.GitHubTeamMembership{ConnectionID: team.ConnectionID, Organization: team.Organization, TeamSlug: team.TeamSlug, TeamName: team.TeamName, Role: team.Role})
		}
		if info := user.GitHubInfo(); info != nil {
			copy := *info
			user.SetGitHubInfo(&copy, memberships)
		} else if len(memberships) > 0 {
			user.SetGitHubInfo(entities.NewGitHubUserInfo(0, string(user.ID()), "", "", "", "", ""), memberships)
		}
	} else if info := user.GitHubInfo(); info != nil {
		memberships = info.Teams()
	}
	if err := s.resolveTeamMemberships(ctx, user, memberships); err != nil {
		return nil, fmt.Errorf("resolve ccplant team memberships: %w", err)
	}
	return user, nil
}

func (s *SimpleAuthService) validateAPIKey(ctx context.Context, apiKey string) (*entities.User, error) {
	s.apiTokenLifecycleMu.RLock()
	defer s.apiTokenLifecycleMu.RUnlock()
	s.mu.RLock()

	// If this secret has ever been registered as a named API token (e.g. via
	// migration or explicit creation), the named-token store is authoritative.
	// We must never fall back to the legacy apiKeys map for it: otherwise
	// revoking the migrated named token would leave the matching legacy
	// credential (still present in apiKeys from the legacy bootstrap) valid,
	// silently bypassing the revocation. Shadowing is sticky, so a later
	// legacy reload cannot unshadow it either.
	if _, shadowed := s.shadowedSecrets[apiKey]; shadowed {
		rec, repo, err := s.copyAPITokenLocked(apiKey)
		s.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		return validateAPITokenRecord(ctx, rec, repo, time.Now())
	}

	// Check if API key exists
	key, exists := s.apiKeys[apiKey]
	if !exists {
		rec, repo, err := s.copyAPITokenLocked(apiKey)
		s.mu.RUnlock()
		if err == nil {
			return validateAPITokenRecord(ctx, rec, repo, time.Now())
		}
		// A token created on another replica is already authoritative in the
		// repository even though this replica's periodic cache reconciliation
		// has not run yet. Resolve a cache miss synchronously so create's 201
		// response is an immediate global authentication boundary.
		return s.authenticateAPITokenRepositoryMiss(ctx, apiKey)
	}

	// Check if API key is expired
	if key.ExpiresAt != nil {
		expiresAt, err := time.Parse(time.RFC3339, *key.ExpiresAt)
		if err == nil && !time.Now().Before(expiresAt) {
			s.mu.RUnlock()
			return nil, errors.New("API key expired")
		}
	}

	// Get associated user
	userID := s.keyToUserID[apiKey]
	user, exists := s.users[userID]
	if !exists {
		s.mu.RUnlock()
		return nil, errors.New("user not found")
	}
	s.mu.RUnlock()
	return user, nil
}

var errNamedAPITokenNotFound = errors.New("invalid API key")

func (s *SimpleAuthService) authenticateAPITokenRepositoryMiss(ctx context.Context, secret string) (*entities.User, error) {
	s.mu.RLock()
	repo := s.apiTokenRepo
	localUsers := s.localUserRepo
	s.mu.RUnlock()
	if repo == nil {
		return nil, errNamedAPITokenNotFound
	}
	var token *entities.APIToken
	var err error
	telemetry.OperationVoid(ctx, "auth.APITokenRepository.GetBySecret", func(ctx context.Context) {
		token, err = repo.GetBySecret(ctx, secret)
		outcome := "found"
		switch {
		case errors.Is(err, entities.ErrAPITokenNotFound):
			outcome = "not_found"
		case err != nil:
			outcome = "error"
		}
		telemetry.SetAttributes(ctx, telemetry.String("auth.outcome", outcome))
	})
	if errors.Is(err, entities.ErrAPITokenNotFound) {
		return nil, errNamedAPITokenNotFound
	}
	if err != nil {
		return nil, errors.New("API token repository unavailable")
	}
	rec := &apiTokenRecord{
		tokenID: token.ID(), userID: token.UserID(), scope: token.Scope(), teamID: token.TeamID(),
		permissions: token.Permissions(), expiresAt: token.ExpiresAt(),
		legacyGoogleConnectionPermissions: token.HasLegacyGoogleConnectionPermissions(),
		legacyGitHubConnectionPermissions: token.HasLegacyGitHubConnectionPermissions(),
		legacyLocalUserPermissions:        token.HasLegacyLocalUserPermissions(),
		legacySharePermissions:            token.HasLegacySharePermissions(),
		legacySessionPoolPermissions:      token.HasLegacySessionPoolPermissions(),
		legacyAPITokenPermissions:         token.HasLegacyAPITokenPermissions(),
		legacyWebhookPermissions:          token.HasLegacyWebhookPermissions(),
		legacySlackBotPermissions:         token.HasLegacySlackBotPermissions(),
		legacySchedulePermissions:         token.HasLegacySchedulePermissions(),
		legacySessionManagerPermissions:   token.HasLegacySessionManagerPermissions(),
		legacySessionPermissions:          token.HasLegacySessionPermissions(),
		legacyAddonPermissions:            token.HasLegacyAddonPermissions(),
		legacyCodexPermissions:            token.HasLegacyCodexPermissions(),
		legacyAntigravityPermissions:      token.HasLegacyAntigravityPermissions(),
		legacyTeamPermissions:             token.HasLegacyTeamPermissions(),
		legacyMembershipPermissions:       token.HasLegacyMembershipPermissions(),
		legacyRunnerPermissions:           token.HasLegacyRunnerPermissions(),
		legacyNotificationPermissions:     token.HasLegacyNotificationPermissions(),
		legacySessionSecretPermissions:    token.HasLegacySessionSecretPermissions(),
		legacySandboxDomainPermissions:    token.HasLegacySandboxDomainPermissions(),
		legacySandboxPolicyPermissions:    token.HasLegacySandboxPolicyPermissions(),
		legacySlackIdentityPermissions:    token.HasLegacySlackIdentityPermissions(),
		legacyCredentialPermissions:       token.HasLegacyCredentialPermissions(),
		legacySettingsSecretPermissions:   token.HasLegacySettingsSecretPermissions(),
		legacySettingsPermissions:         token.HasLegacySettingsPermissions(),
		legacyUserFilePermissions:         token.HasLegacyUserFilePermissions(),
	}
	user, err := validateAPITokenRecord(ctx, rec, localUsers, time.Now())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.apiTokens[secret] = rec
	s.markShadowedLocked(secret)
	s.mu.Unlock()
	return user, nil
}

func (s *SimpleAuthService) copyAPITokenLocked(secret string) (*apiTokenRecord, repositories.LocalUserAuthenticator, error) {
	rec, ok := s.apiTokens[secret]
	if !ok {
		return nil, nil, errors.New("invalid API key")
	}
	copyRec := *rec
	copyRec.permissions = append([]entities.Permission(nil), rec.permissions...)
	if rec.expiresAt != nil {
		exp := *rec.expiresAt
		copyRec.expiresAt = &exp
	}
	return &copyRec, s.localUserRepo, nil
}

func validateAPITokenRecord(ctx context.Context, rec *apiTokenRecord, localUsers repositories.LocalUserAuthenticator, now time.Time) (*entities.User, error) {
	// Copies from the retired key store could have been revoked there. Never
	// authenticate them independently after removing that source of authority.
	if rec.scope == entities.APITokenScopeUser && strings.HasPrefix(rec.tokenID, "tok_migrate-personal-") {
		return nil, errNamedAPITokenNotFound
	}

	if rec.expiresAt != nil && !now.Before(*rec.expiresAt) {
		return nil, errors.New("API key expired")
	}
	if rec.scope == entities.APITokenScopeTeam {
		user := entities.NewServiceAccountUser(rec.userID, rec.teamID, rec.permissions)
		user.MarkNamedAPIToken()
		return user, nil
	}
	if localUsers != nil {
		localUser, err := localUsers.LookupForAuthentication(ctx, rec.userID)
		if err == nil {
			user := localUser.ToUser(rec.permissions)
			if rec.legacyGoogleConnectionPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyGoogleConnectionPermissions(user.Permissions(), true))
			}
			if rec.legacyGitHubConnectionPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyGitHubConnectionPermissions(user.Permissions(), true))
			}
			if rec.legacyLocalUserPermissions && user.IsAdmin() {
				user.SetPermissions(append(user.Permissions(), entities.LegacyLocalUserAdminPermissions()...))
			}
			if rec.legacySharePermissions && user.IsAdmin() {
				user.SetPermissions(append(user.Permissions(), entities.SharePermissions()...))
			}
			if rec.legacySessionPermissions && user.IsAdmin() {
				user.SetPermissions(append(user.Permissions(), entities.SessionPermissions()...))
			}
			if rec.legacyWebhookPermissions && user.IsAdmin() {
				user.AddPermission(entities.PermissionWebhookTeamCreate)
				user.AddPermission(entities.PermissionWebhookTransfer)
			}
			if rec.legacySlackBotPermissions && user.IsAdmin() {
				user.AddPermission(entities.PermissionSlackBotTransfer)
			}
			if rec.legacySchedulePermissions && user.IsAdmin() && !slices.Contains(user.Permissions(), entities.PermissionScheduleTeamCreate) {
				user.SetPermissions(append(user.Permissions(), entities.PermissionScheduleTeamCreate))
			}
			if rec.legacySessionManagerPermissions && user.IsAdmin() {
				user.SetPermissions(append(user.Permissions(), entities.SessionManagerPermissions()...))
			}
			if rec.legacyAddonPermissions && user.IsAdmin() {
				user.SetPermissions(append(user.Permissions(), entities.AddonPermissions()...))
			}
			if rec.legacyCodexPermissions && user.IsAdmin() {
				user.SetPermissions(append(user.Permissions(), entities.CodexPermissions()...))
			}
			if rec.legacyAntigravityPermissions && user.IsAdmin() {
				user.SetPermissions(append(user.Permissions(), entities.AntigravityPermissions()...))
			}
			if rec.legacySessionPoolPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacySessionPoolPermissions(user.Permissions(), true))
			}
			if rec.legacyAPITokenPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyAPITokenPermissions(user.Permissions(), true))
			}
			if rec.legacyTeamPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyTeamPermissions(user.Permissions(), true))
			}
			if rec.legacyMembershipPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyMembershipPermissions(user.Permissions(), true))
			}
			if rec.legacyNotificationPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyNotificationPermissions(user.Permissions(), true))
			}
			if rec.legacyRunnerPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyRunnerPermissions(user.Permissions(), true))
			}
			if rec.legacySessionSecretPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacySessionSecretPermissions(user.Permissions(), true))
				user.SetPermissions(entities.InheritLegacyOneTimeSecretPermissions(user.Permissions()))
			}
			if rec.legacySandboxDomainPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacySandboxDomainPermissions(user.Permissions(), true))
			}
			if rec.legacySandboxPolicyPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacySandboxPolicyPermissions(user.Permissions(), true))
			}
			if rec.legacySlackIdentityPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacySlackIdentityPermissions(user.Permissions(), true))
			}
			if rec.legacyCredentialPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyCredentialPermissions(user.Permissions(), true))
			}
			if rec.legacySettingsSecretPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacySettingsSecretPermissions(user.Permissions(), true))
			}
			if rec.legacySettingsPermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacySettingsPermissions(user.Permissions(), true))
			}
			if rec.legacyUserFilePermissions && user.IsAdmin() {
				user.SetPermissions(entities.InheritLegacyUserFilePermissions(user.Permissions(), true))
			}
			user.MarkNamedAPIToken()
			if !user.IsActive() {
				return nil, errors.New("user account is not active")
			}
			return user, nil
		}
		if !errors.Is(err, entities.ErrLocalUserNotFound) {
			return nil, errors.New("user repository unavailable")
		}
	}
	user := entities.NewUser(rec.userID, entities.UserTypeRegular, string(rec.userID))
	user.SetPermissions(rec.permissions)
	user.MarkNamedAPIToken()
	return user, nil
}

// LoadAPIToken registers a named API token into the in-memory auth map so it
// is immediately authenticatable. It is safe to call repeatedly for the same
// secret (the latest token metadata wins).
func (s *SimpleAuthService) LoadAPIToken(ctx context.Context, token *entities.APIToken) error {
	if token == nil {
		return errors.New("token cannot be nil")
	}
	s.apiTokenLifecycleMu.Lock()
	defer s.apiTokenLifecycleMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiTokens[token.Secret()] = &apiTokenRecord{
		tokenID:                           token.ID(),
		userID:                            token.UserID(),
		scope:                             token.Scope(),
		teamID:                            token.TeamID(),
		permissions:                       token.Permissions(),
		expiresAt:                         token.ExpiresAt(),
		legacyGoogleConnectionPermissions: token.HasLegacyGoogleConnectionPermissions(),
		legacyGitHubConnectionPermissions: token.HasLegacyGitHubConnectionPermissions(),
		legacyLocalUserPermissions:        token.HasLegacyLocalUserPermissions(),
		legacySharePermissions:            token.HasLegacySharePermissions(),
		legacySessionPoolPermissions:      token.HasLegacySessionPoolPermissions(),
		legacyAPITokenPermissions:         token.HasLegacyAPITokenPermissions(),
		legacyWebhookPermissions:          token.HasLegacyWebhookPermissions(),
		legacySlackBotPermissions:         token.HasLegacySlackBotPermissions(),
		legacySchedulePermissions:         token.HasLegacySchedulePermissions(),
		legacySessionManagerPermissions:   token.HasLegacySessionManagerPermissions(),
		legacySessionPermissions:          token.HasLegacySessionPermissions(),
		legacyAddonPermissions:            token.HasLegacyAddonPermissions(),
		legacyCodexPermissions:            token.HasLegacyCodexPermissions(),
		legacyAntigravityPermissions:      token.HasLegacyAntigravityPermissions(),
		legacyTeamPermissions:             token.HasLegacyTeamPermissions(),
		legacyMembershipPermissions:       token.HasLegacyMembershipPermissions(),
		legacyRunnerPermissions:           token.HasLegacyRunnerPermissions(),
		legacyNotificationPermissions:     token.HasLegacyNotificationPermissions(),
		legacySessionSecretPermissions:    token.HasLegacySessionSecretPermissions(),
		legacySandboxDomainPermissions:    token.HasLegacySandboxDomainPermissions(),
		legacySandboxPolicyPermissions:    token.HasLegacySandboxPolicyPermissions(),
		legacySlackIdentityPermissions:    token.HasLegacySlackIdentityPermissions(),
		legacyCredentialPermissions:       token.HasLegacyCredentialPermissions(),
		legacySettingsSecretPermissions:   token.HasLegacySettingsSecretPermissions(),
		legacySettingsPermissions:         token.HasLegacySettingsPermissions(),
		legacyUserFilePermissions:         token.HasLegacyUserFilePermissions(),
	}
	// The named-token store is now authoritative for this secret. Shadow it
	// so any identical legacy apiKeys entry (loaded before or after this) is
	// never consulted. This is the crux of revocation safety for migrated
	// legacy credentials.
	s.markShadowedLocked(token.Secret())
	return nil
}

// RevokeAPIToken removes a named API token from the in-memory auth map,
// effecting immediate revocation. It is safe to call for a secret that is not
// present (returns nil). It deliberately does NOT unshadow the secret: the
// named-token store stays authoritative, so the legacy apiKeys entry (if any)
// cannot validate the revoked secret after this.
func (s *SimpleAuthService) RevokeAPIToken(secret string) {
	if secret == "" {
		return
	}
	s.apiTokenLifecycleMu.Lock()
	defer s.apiTokenLifecycleMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.apiTokens, secret)
}

// IsAPITokenLoaded reports whether the given plaintext secret is currently
// registered as a named API token. Used by tests.
func (s *SimpleAuthService) IsAPITokenLoaded(secret string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.apiTokens[secret]
	return ok
}

// ValidatePermission checks if a user has a specific permission
func (s *SimpleAuthService) ValidatePermission(ctx context.Context, user *entities.User, permission entities.Permission) error {
	if user == nil {
		return errors.New("user cannot be nil")
	}

	if slices.Contains(entities.NotificationPermissions(), permission) || slices.Contains(entities.SessionPoolPermissions(), permission) {
		if user.HasPermission(permission) {
			return nil
		}
		return errors.New("session pool permission required")
	}
	// Check if user has the permission
	for _, userPerm := range user.Permissions() {
		if userPerm == permission {
			return nil
		}
	}

	// Check if user is admin (admins have all permissions)
	if user.IsAdmin() {
		return nil
	}

	return fmt.Errorf("user does not have permission: %s", permission)
}

// GenerateAPIKey generates a new API key for a user
func (s *SimpleAuthService) GenerateAPIKey(ctx context.Context, userID entities.UserID, permissions []entities.Permission) (*services.APIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Generate random API key
	keyBytes := make([]byte, 32)
	if _, err := rand.Read(keyBytes); err != nil {
		return nil, fmt.Errorf("failed to generate API key: %w", err)
	}

	keyString := hex.EncodeToString(keyBytes)

	// Set expiration (24 hours from now)
	expiresAt := time.Now().Add(24 * time.Hour).Format(time.RFC3339)

	// Create API key
	apiKey := &services.APIKey{
		Key:         keyString,
		UserID:      userID,
		Permissions: permissions,
		ExpiresAt:   &expiresAt,
		CreatedAt:   time.Now().Format(time.RFC3339),
	}

	// Store API key
	s.apiKeys[keyString] = apiKey
	s.keyToUserID[keyString] = userID

	return apiKey, nil
}

// RevokeAPIKey revokes an existing API key
func (s *SimpleAuthService) RevokeAPIKey(ctx context.Context, apiKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Check if API key exists
	if _, exists := s.apiKeys[apiKey]; !exists {
		return errors.New("API key not found")
	}

	// Remove API key
	delete(s.apiKeys, apiKey)
	delete(s.keyToUserID, apiKey)
	delete(s.apiKeyConnections, apiKey)

	return nil
}

// RefreshUserInfo refreshes user information from external sources
func (s *SimpleAuthService) RefreshUserInfo(ctx context.Context, user *entities.User) (*entities.User, error) {
	// In a simple implementation, just return the user as-is
	// In a real implementation, this would fetch updated info from external sources
	return user, nil
}

// AddUser adds a user to the service (for testing/demo purposes)
func (s *SimpleAuthService) AddUser(user *entities.User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[user.ID()] = user
}

// LoadBootstrapAdmin registers a non-expiring break-glass admin token. It is
// intentionally independent of GitHub/static auth enablement so a fresh
// installation can always reach the admin configuration UI.
func (s *SimpleAuthService) LoadBootstrapAdmin(userID, username, token string) error {
	if strings.TrimSpace(userID) == "" {
		return errors.New("bootstrap admin user ID is required")
	}
	if strings.TrimSpace(username) == "" {
		return errors.New("bootstrap admin username is required")
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("bootstrap admin token is required")
	}

	user := entities.NewUser(entities.UserID(userID), entities.UserTypeAdmin, username)
	if err := user.SetRoles([]entities.Role{entities.RoleAdmin}); err != nil {
		return fmt.Errorf("set bootstrap admin role: %w", err)
	}
	user.SetPermissions([]entities.Permission{entities.PermissionAdmin})

	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[user.ID()] = user
	s.apiKeys[token] = &services.APIKey{
		Key:         token,
		UserID:      user.ID(),
		Permissions: []entities.Permission{entities.PermissionAdmin},
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	s.keyToUserID[token] = user.ID()
	return nil
}

// authenticateWithPassword authenticates using username and password
func (s *SimpleAuthService) authenticateWithPassword(username, password string) (*entities.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Simple hardcoded authentication for demo
	if username == "admin" && password == "admin" {
		// Create admin user if not exists
		userID := entities.UserID("admin")
		if user, exists := s.users[userID]; exists {
			return user, nil
		}

		// Create new admin user
		adminUser := entities.NewUser(
			userID,
			entities.UserTypeAdmin,
			"admin",
		)

		s.users[userID] = adminUser
		return adminUser, nil
	}

	return nil, errors.New("invalid username or password")
}

// authenticateWithToken authenticates using a token
func (s *SimpleAuthService) authenticateWithToken(ctx context.Context, token string) (*entities.User, error) {
	// First try GitHub authentication if configured
	s.mu.RLock()
	githubProvider := s.githubProvider
	githubConfig := s.githubAuthConfig
	credentialResolver := s.githubCredentialResolver
	s.mu.RUnlock()

	if githubProvider != nil {
		connectionID := ""
		if auth.IsGitHubConnectionCredential(token) {
			if credentialResolver == nil || githubConfig == nil {
				return nil, errors.New("GitHub connection authentication is unavailable")
			}
			resolved, err := credentialResolver.ResolveGitHubConnectionCredential(ctx, token)
			if err != nil {
				// A malformed or tampered connection credential must never fall
				// back to the deployment-wide GitHub endpoint.
				return nil, fmt.Errorf("resolve GitHub connection credential: %w", err)
			}
			connectionConfig := githubConfig.ForConnection(resolved.ConnectionID, resolved.APIURL)
			providerKey := resolved.ConnectionID + "\x00" + resolved.APIURL
			s.mu.Lock()
			githubProvider = s.githubConnectionProviders[providerKey]
			if githubProvider == nil {
				githubProvider = auth.NewGitHubAuthProvider(&connectionConfig)
				s.githubConnectionProviders[providerKey] = githubProvider
			}
			s.mu.Unlock()
			connectionID = resolved.ConnectionID
			token = resolved.AccessToken
		}
		// Try to authenticate with GitHub
		userContext, err := githubProvider.Authenticate(ctx, token)
		if err == nil && userContext != nil {
			// The provider returns a request-local UserContext and GitHubUser even
			// on cache hits and shared lookups. Identity and membership I/O must
			// remain outside the service lock.
			s.mu.RLock()
			membershipResolver := s.githubMembershipResolver
			s.mu.RUnlock()
			if connectionID != "" {
				identityResolver, ok := membershipResolver.(interface {
					ResolveApplicationUserForExternalIdentity(context.Context, string, int64) (string, string, error)
				})
				if !ok || userContext.GitHubUser == nil {
					return nil, errors.New("GitHub connection identity resolver is unavailable")
				}
				applicationUserID, principalID, resolveErr := identityResolver.ResolveApplicationUserForExternalIdentity(ctx, connectionID, userContext.GitHubUser.ID)
				if resolveErr != nil {
					return nil, fmt.Errorf("resolve GitHub connection application user: %w", resolveErr)
				}
				userContext.UserID = applicationUserID
				linkedTeams, linked, resolveErr := membershipResolver.ResolveTeamMemberships(ctx, principalID)
				if resolveErr != nil {
					return nil, fmt.Errorf("resolve linked GitHub memberships: %w", resolveErr)
				}
				if linked {
					userContext.GitHubUser.Teams = linkedTeams
				}
			} else if identityResolver, ok := membershipResolver.(interface {
				ResolveApplicationUserIDForGitHubUser(context.Context, int64, string) (string, error)
			}); ok && userContext.GitHubUser != nil {
				applicationUserID, resolveErr := identityResolver.ResolveApplicationUserIDForGitHubUser(ctx, userContext.GitHubUser.ID, userContext.GitHubUser.Login)
				if resolveErr != nil {
					return nil, fmt.Errorf("resolve GitHub application user: %w", resolveErr)
				}
				userContext.UserID = applicationUserID
			}
			if connectionID == "" && membershipResolver != nil && userContext.GitHubUser != nil {
				var linkedTeams []auth.GitHubTeamMembership
				var linked bool
				var resolveErr error
				if builtIn, ok := membershipResolver.(interface {
					ResolveTeamMembershipsForGitHubUser(context.Context, int64) ([]auth.GitHubTeamMembership, bool, error)
				}); ok {
					linkedTeams, linked, resolveErr = builtIn.ResolveTeamMembershipsForGitHubUser(ctx, userContext.GitHubUser.ID)
				} else {
					linkedTeams, linked, resolveErr = membershipResolver.ResolveTeamMemberships(ctx, userContext.UserID)
				}
				if resolveErr != nil {
					return nil, fmt.Errorf("resolve linked GitHub memberships: %w", resolveErr)
				} else if linked {
					userContext.GitHubUser.Teams = linkedTeams
				}
			}
			// Convert GitHub user context to entity user
			userID := entities.UserID(userContext.UserID)

			// Convert GitHub user info to entity GitHubUserInfo
			var githubInfo *entities.GitHubUserInfo
			var teams []entities.GitHubTeamMembership
			if userContext.GitHubUser != nil {
				githubInfo = entities.NewGitHubUserInfo(
					userContext.GitHubUser.ID,
					userContext.GitHubUser.Login,
					userContext.GitHubUser.Name,
					userContext.GitHubUser.Email,
					"", // avatarURL
					"", // company
					"", // location
				)
				// Convert teams
				for _, t := range userContext.GitHubUser.Teams {
					teams = append(teams, entities.GitHubTeamMembership{
						ConnectionID: t.ConnectionID,
						Organization: t.Organization,
						TeamSlug:     t.TeamSlug,
						TeamName:     t.TeamName,
						Role:         t.Role,
					})
				}
			}

			if userContext.Role == "" && githubInfo != nil {
				userContext.Role = string(entities.RoleUser)
			}

			// Snapshot the account before applying request-specific grants.
			s.mu.RLock()
			existingUser := s.users[userID].Clone()
			s.mu.RUnlock()

			if existingUser != nil {
				existingUser.SetGitHubInfo(githubInfo, teams)
				if userContext.Role != "" {
					if err := existingUser.SetRoles([]entities.Role{entities.Role(userContext.Role)}); err != nil {
						log.Printf("[AUTH] Warning: failed to update role %q from GitHub context for existing user %s: %v", userContext.Role, userContext.UserID, err)
					}
				}
				if err := s.resolveTeamMemberships(ctx, existingUser, teams); err != nil {
					return nil, fmt.Errorf("resolve ccplant team memberships: %w", err)
				}
				return existingUser, nil
			}

			// Skip creating user if GitHubUser is nil (e.g., GitHub App authentication)
			if userContext.GitHubUser == nil {
				// Fall through to simple token auth
				return nil, errors.New("GitHub user info not available")
			}

			// Create new user from GitHub context
			newUser := entities.NewGitHubUser(
				userID,
				userContext.UserID,
				userContext.GitHubUser.Email,
				githubInfo,
			)
			// Set teams
			newUser.SetGitHubInfo(githubInfo, teams)

			// Set role from GitHub context (e.g., "admin" for admin-mapped teams)
			if userContext.Role != "" {
				if err := newUser.SetRoles([]entities.Role{entities.Role(userContext.Role)}); err != nil {
					log.Printf("[AUTH] Warning: failed to set role %q from GitHub context for user %s: %v", userContext.Role, userContext.UserID, err)
				}
			}

			// Set permissions from GitHub context
			for _, perm := range userContext.Permissions {
				permission := entities.Permission(perm)
				newUser.AddPermission(permission)
			}
			if err := s.resolveTeamMemberships(ctx, newUser, teams); err != nil {
				return nil, fmt.Errorf("resolve ccplant team memberships: %w", err)
			}

			// Concurrent first logins can complete out of order. Publish only
			// the first successful registration and keep its mutable state
			// separate from the user returned to the caller.
			stored := newUser.Clone()
			storedInfo := *githubInfo
			stored.SetGitHubInfo(&storedInfo, slices.Clone(teams))
			s.mu.Lock()
			if _, exists := s.users[userID]; !exists {
				s.users[userID] = stored
			}
			s.mu.Unlock()
			return newUser, nil
		}
		return nil, err
	}

	// Simple token authentication for demo
	if strings.HasPrefix(token, "user_") {
		userID := entities.UserID(token)

		s.mu.RLock()
		user, exists := s.users[userID]
		s.mu.RUnlock()

		if exists {
			return user, nil
		}

		// Create new user from token
		s.mu.Lock()
		defer s.mu.Unlock()

		newUser := entities.NewUser(
			userID,
			entities.UserTypeRegular,
			string(userID),
		)

		s.users[userID] = newUser
		return newUser, nil
	}

	return nil, errors.New("invalid token")
}

// authenticateWithAPIKey authenticates using an API key
func (s *SimpleAuthService) authenticateWithAPIKey(apiKey string) (*entities.User, error) {
	return s.ValidateAPIKey(context.Background(), apiKey)
}

// CreateServiceAccountForTeam creates a service account for a team
func (s *SimpleAuthService) CreateServiceAccountForTeam(ctx context.Context, teamID string, teamConfigRepo repositories.TeamConfigRepository) (*entities.User, *entities.ServiceAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Generate API key
	keyBytes := make([]byte, 32)
	if _, err := rand.Read(keyBytes); err != nil {
		return nil, nil, fmt.Errorf("failed to generate API key: %w", err)
	}
	apiKey := hex.EncodeToString(keyBytes)

	// Generate UserID from team ID
	userID := entities.UserID(fmt.Sprintf("sa-%s", strings.ReplaceAll(teamID, "/", "-")))

	// Default permissions for service accounts
	permissions := []entities.Permission{
		entities.PermissionSessionCreate,
		entities.PermissionSessionRead,
		entities.PermissionSessionUpdate,
		entities.PermissionSessionDelete,
	}

	// Create User entity
	permissions = append(permissions, entities.DefaultInteractiveResourcePermissions()...)
	user := entities.NewServiceAccountUser(userID, teamID, permissions)

	// Create ServiceAccount entity
	serviceAccount := entities.NewServiceAccount(teamID, userID, apiKey, permissions)

	// Get or create TeamConfig
	teamConfig, err := teamConfigRepo.FindByTeamID(ctx, teamID)
	if err != nil {
		// TeamConfig doesn't exist, create new one
		teamConfig = entities.NewTeamConfig(teamID, serviceAccount, nil)
	} else {
		// Update existing TeamConfig with service account
		teamConfig.SetServiceAccount(serviceAccount)
	}

	// Save to repository
	if err := teamConfigRepo.Save(ctx, teamConfig); err != nil {
		return nil, nil, fmt.Errorf("failed to save team config: %w", err)
	}

	// Store in memory maps
	s.apiKeys[apiKey] = &services.APIKey{
		Key:         apiKey,
		UserID:      userID,
		Permissions: permissions,
		CreatedAt:   serviceAccount.CreatedAt().Format(time.RFC3339),
		ExpiresAt:   nil, // Service accounts don't expire
	}
	s.keyToUserID[apiKey] = userID
	s.users[userID] = user

	return user, serviceAccount, nil
}

// LoadServiceAccountFromTeamConfig loads a service account from team config into memory
func (s *SimpleAuthService) LoadServiceAccountFromTeamConfig(ctx context.Context, teamConfig *entities.TeamConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	serviceAccount := teamConfig.ServiceAccount()
	if serviceAccount == nil {
		return errors.New("team config does not have a service account")
	}

	// Create User entity
	user := entities.NewServiceAccountUser(
		serviceAccount.UserID(),
		teamConfig.TeamID(),
		serviceAccount.Permissions(),
	)

	// Store in memory maps
	apiKey := serviceAccount.APIKey()
	s.apiKeys[apiKey] = &services.APIKey{
		Key:         apiKey,
		UserID:      serviceAccount.UserID(),
		Permissions: serviceAccount.Permissions(),
		CreatedAt:   serviceAccount.CreatedAt().Format(time.RFC3339),
		ExpiresAt:   nil, // Service accounts don't expire
	}
	s.keyToUserID[apiKey] = serviceAccount.UserID()
	s.users[serviceAccount.UserID()] = user

	return nil
}

// SetBrokerSessions wires the runtime sources used to reject deleted sessions.
func (s *SimpleAuthService) SetBrokerSessions(manager repositories.SessionManager, routes repositories.SessionRouteRepository) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.brokerSessions, s.brokerRoutes = manager, routes
}

// ValidateBrokerOwner checks the session and account without granting account roles.
func (s *SimpleAuthService) ValidateBrokerOwner(ctx context.Context, owner entities.UserID, id string) error {
	if err := s.validateBrokerSession(ctx, id, func(user, team, scope string) bool {
		return user == string(owner) && team == "" && scope != string(entities.ScopeTeam)
	}); err != nil {
		return err
	}
	s.mu.RLock()
	repo := s.localUserRepo
	s.mu.RUnlock()
	if repo == nil {
		return nil
	}
	user, err := repo.LookupForAuthentication(ctx, owner)
	if errors.Is(err, entities.ErrLocalUserNotFound) {
		return nil
	}
	if err != nil || user == nil || user.Status != entities.UserStatusActive {
		return errors.New("broker owner unavailable")
	}
	return nil
}

// BrokerTeamAccount resolves the current account only for a live session of this team.
func (s *SimpleAuthService) BrokerTeamAccount(ctx context.Context, teamID, id string) (*entities.ServiceAccount, error) {
	if id == "" || teamID == "" {
		return nil, errors.New("missing broker team or session")
	}
	if err := s.validateBrokerSession(ctx, id, func(_, team, scope string) bool {
		return team == teamID && scope == string(entities.ScopeTeam)
	}); err != nil {
		return nil, err
	}
	s.mu.RLock()
	repo := s.teamConfigRepo
	s.mu.RUnlock()
	if repo == nil {
		return nil, errors.New("broker team repository unavailable")
	}
	team, err := repo.FindByTeamID(ctx, teamID)
	if err != nil || team == nil || team.TeamID() != teamID || team.ServiceAccount() == nil {
		return nil, errors.New("broker team account unavailable")
	}
	return team.ServiceAccount(), nil
}

func (s *SimpleAuthService) validateBrokerSession(ctx context.Context, id string, matches func(user, team, scope string) bool) error {
	s.mu.RLock()
	manager, routes := s.brokerSessions, s.brokerRoutes
	s.mu.RUnlock()
	if id != "" {
		valid := false
		if routes != nil {
			get := routes.Get
			if fresh, ok := routes.(interface {
				GetFresh(context.Context, string) (*repositories.SessionRoute, error)
			}); ok {
				get = fresh.GetFresh
			}
			route, err := get(ctx, id)
			if err != nil {
				return err
			}
			if route != nil {
				if route.SessionID != id || !matches(route.UserID, route.TeamID, string(route.Scope)) || route.DeletionRequestID != "" {
					return errors.New("broker route unavailable")
				}
				valid = true
			}
		}
		if !valid && manager != nil {
			session := manager.GetSession(id)
			valid = session != nil && session.ID() == id && matches(session.UserID(), session.TeamID(), string(session.Scope()))
		}
		if !valid {
			return errors.New("broker session unavailable")
		}
	}
	return nil
}
