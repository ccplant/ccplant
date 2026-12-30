package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type blockingLocalUserRepo struct {
	entered chan struct{}
	release chan struct{}
}

func (r *blockingLocalUserRepo) Create(context.Context, *entities.LocalUser) error { return nil }
func (r *blockingLocalUserRepo) GetByUsername(context.Context, string) (*entities.LocalUser, error) {
	return nil, entities.ErrLocalUserNotFound
}
func (r *blockingLocalUserRepo) LookupForAuthentication(context.Context, entities.UserID) (*entities.LocalUser, error) {
	close(r.entered)
	<-r.release
	return nil, entities.ErrLocalUserNotFound
}
func (r *blockingLocalUserRepo) TransitionStatus(context.Context, entities.UserID, entities.UserStatus, entities.UserStatus) (*entities.LocalUser, error) {
	return nil, entities.ErrLocalUserNotFound
}
func (r *blockingLocalUserRepo) Delete(context.Context, entities.UserID) error { return nil }

func TestValidateAPITokenRecordExpirationBoundary(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	rec := &apiTokenRecord{userID: "u", scope: entities.APITokenScopeUser, expiresAt: &now}
	if _, err := validateAPITokenRecord(context.Background(), rec, nil, now); err == nil {
		t.Fatal("API token must be rejected at its exact expiration deadline")
	}
}

func TestSimpleAuthService_RevokeLinearizesAfterInFlightAuthentication(t *testing.T) {
	s := NewSimpleAuthService()
	repo := &blockingLocalUserRepo{entered: make(chan struct{}), release: make(chan struct{})}
	s.SetLocalUserRepository(repo)
	tok := makeToken("apt_linearize", entities.APITokenScopeUser, "u", "",
		[]entities.Permission{entities.PermissionSessionRead}, nil)
	if err := s.LoadAPIToken(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	authDone := make(chan error, 1)
	go func() { _, err := s.ValidateAPIKey(context.Background(), tok.Secret()); authDone <- err }()
	<-repo.entered
	revokeDone := make(chan struct{})
	go func() { s.RevokeAPIToken(tok.Secret()); close(revokeDone) }()
	select {
	case <-revokeDone:
		t.Fatal("revoke completed while an admitted authentication was still in flight")
	case <-time.After(20 * time.Millisecond):
	}
	close(repo.release)
	if err := <-authDone; err != nil && !errors.Is(err, entities.ErrLocalUserNotFound) {
		t.Fatalf("in-flight authentication: %v", err)
	}
	<-revokeDone
	if _, err := s.ValidateAPIKey(context.Background(), tok.Secret()); err == nil {
		t.Fatal("authentication admitted after revoke completed")
	}
}

func makeToken(secret string, scope entities.APITokenScope, userID entities.UserID, teamID string, perms []entities.Permission, exp *time.Time) *entities.APIToken {
	return entities.NewAPIToken("tok_"+secret, secret, secret[:8], "n",
		scope, userID, teamID, perms, exp, userID)
}

func TestSimpleAuthService_AuthenticatesAPIToken_Personal(t *testing.T) {
	s := NewSimpleAuthService()
	tok := makeToken("apt_personal_secret", entities.APITokenScopeUser,
		entities.UserID("u1"), "",
		[]entities.Permission{entities.PermissionSessionRead}, nil)
	if err := s.LoadAPIToken(context.Background(), tok); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !s.IsAPITokenLoaded(tok.Secret()) {
		t.Fatal("token not loaded")
	}
	user, err := s.ValidateAPIKey(context.Background(), tok.Secret())
	if err != nil {
		t.Fatalf("ValidateAPIKey: %v", err)
	}
	if user.ID() != entities.UserID("u1") {
		t.Errorf("user id = %q", user.ID())
	}
	if user.UserType() != entities.UserTypeRegular {
		t.Errorf("user type = %q", user.UserType())
	}
	if !user.HasPermission(entities.PermissionSessionRead) {
		t.Error("missing session:read")
	}
	if user.HasPermission(entities.PermissionSessionCreate) {
		t.Error("should not have session:create")
	}
}

func TestSimpleAuthService_AuthenticatesAPIToken_Team(t *testing.T) {
	s := NewSimpleAuthService()
	tok := makeToken("apt_team_secret", entities.APITokenScopeTeam,
		entities.UserID("sa-org-team"), "org/team",
		[]entities.Permission{entities.PermissionSessionCreate, entities.PermissionSessionRead}, nil)
	if err := s.LoadAPIToken(context.Background(), tok); err != nil {
		t.Fatalf("Load: %v", err)
	}
	user, err := s.ValidateAPIKey(context.Background(), tok.Secret())
	if err != nil {
		t.Fatalf("ValidateAPIKey: %v", err)
	}
	if user.UserType() != entities.UserTypeServiceAccount {
		t.Errorf("user type = %q", user.UserType())
	}
	if user.TeamID() != "org/team" {
		t.Errorf("team = %q", user.TeamID())
	}
}

func TestSimpleAuthService_RevokedAPITokenFails(t *testing.T) {
	s := NewSimpleAuthService()
	tok := makeToken("apt_revoke", entities.APITokenScopeUser, entities.UserID("u"), "",
		[]entities.Permission{entities.PermissionSessionRead}, nil)
	_ = s.LoadAPIToken(context.Background(), tok)
	if _, err := s.ValidateAPIKey(context.Background(), tok.Secret()); err != nil {
		t.Fatalf("before revoke should work: %v", err)
	}
	s.RevokeAPIToken(tok.Secret())
	if s.IsAPITokenLoaded(tok.Secret()) {
		t.Error("token still loaded after revoke")
	}
	if _, err := s.ValidateAPIKey(context.Background(), tok.Secret()); err == nil {
		t.Error("revoked token should not authenticate")
	}
}

func TestSimpleAuthService_ExpiredAPITokenFails(t *testing.T) {
	s := NewSimpleAuthService()
	past := time.Now().Add(-time.Minute)
	tok := makeToken("apt_expired", entities.APITokenScopeUser, entities.UserID("u"), "",
		[]entities.Permission{entities.PermissionSessionRead}, &past)
	_ = s.LoadAPIToken(context.Background(), tok)
	if _, err := s.ValidateAPIKey(context.Background(), tok.Secret()); err == nil {
		t.Error("expired token should not authenticate")
	}
}

func TestSimpleAuthService_UnknownSecretFails(t *testing.T) {
	s := NewSimpleAuthService()
	if _, err := s.ValidateAPIKey(context.Background(), "totally_unknown"); err == nil {
		t.Error("unknown secret should not authenticate")
	}
}

func TestSimpleAuthService_RevokeUnknownSafe(t *testing.T) {
	s := NewSimpleAuthService()
	s.RevokeAPIToken("never-existed") // must not panic
	s.RevokeAPIToken("")
}

func TestSimpleAuthService_MigratedTeamLegacyKeyRevocation(t *testing.T) {
	s := NewSimpleAuthService()
	const legacySecret = "ap_legacy_team_value"
	const teamID = "org/team"
	saUserID := entities.UserID("sa-org-team")
	perms := []entities.Permission{entities.PermissionSessionCreate, entities.PermissionSessionRead}

	// 1. Legacy bootstrap loads the team service account into apiKeys.
	sa := entities.NewServiceAccount(teamID, saUserID, legacySecret, perms)
	tc := entities.NewTeamConfig(teamID, sa, nil)
	if err := s.LoadServiceAccountFromTeamConfig(context.Background(), tc); err != nil {
		t.Fatalf("LoadServiceAccountFromTeamConfig: %v", err)
	}
	if _, err := s.ValidateAPIKey(context.Background(), legacySecret); err != nil {
		t.Fatalf("legacy team key should authenticate before migration: %v", err)
	}

	// 2. Migration loads the same secret as a team-scoped named token.
	migrated := makeToken(legacySecret, entities.APITokenScopeTeam, saUserID, teamID, perms, nil)
	if err := s.LoadAPIToken(context.Background(), migrated); err != nil {
		t.Fatalf("LoadAPIToken: %v", err)
	}
	if !s.IsShadowedLegacySecret(legacySecret) {
		t.Fatal("migrated team secret must be shadowed")
	}
	user, err := s.ValidateAPIKey(context.Background(), legacySecret)
	if err != nil {
		t.Fatalf("migrated team secret should authenticate: %v", err)
	}
	if user.UserType() != entities.UserTypeServiceAccount {
		t.Errorf("user type = %q, want service account", user.UserType())
	}
	if user.TeamID() != teamID {
		t.Errorf("team = %q, want %q", user.TeamID(), teamID)
	}

	// 3. Re-loading the legacy team config must not unshadow.
	if err := s.LoadServiceAccountFromTeamConfig(context.Background(), tc); err != nil {
		t.Fatalf("re-load team config: %v", err)
	}
	if !s.IsShadowedLegacySecret(legacySecret) {
		t.Fatal("reloading legacy team credential must not unshadow it")
	}

	// 4. Revoke the migrated named token -> secret must fail immediately.
	s.RevokeAPIToken(legacySecret)
	if _, err := s.ValidateAPIKey(context.Background(), legacySecret); err == nil {
		t.Fatal("revoked migrated team secret must not authenticate via legacy fallback")
	}

	// 5. Reconciliation must keep it invalid.
	repo := newMemTokenRepo()
	s.SetAPITokenRepository(repo)
	if err := s.ReconcileAPITokens(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !s.IsShadowedLegacySecret(legacySecret) {
		t.Error("team shadow must survive reconcile")
	}
	if _, err := s.ValidateAPIKey(context.Background(), legacySecret); err == nil {
		t.Fatal("revoked migrated team secret must stay invalid after reconcile")
	}
}

func TestRetiredCredentialCopyCannotAuthenticate(t *testing.T) {
	s := NewSimpleAuthService()
	token := entities.NewAPIToken("tok_migrate-personal-alice", "ap_fixture", "prefix", "migrated", entities.APITokenScopeUser, "alice", "", []entities.Permission{entities.PermissionSessionRead}, nil, "alice")
	if err := s.LoadAPIToken(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ValidateAPIKey(context.Background(), token.Secret()); err == nil {
		t.Fatal("retired credential authenticated")
	}
}
