package services

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type snapshotBlockingTokenRepo struct {
	*memTokenRepo
	once    sync.Once
	listed  chan struct{}
	release chan struct{}
}

type failingLookupTokenRepo struct{ *memTokenRepo }

func (r *failingLookupTokenRepo) GetBySecret(context.Context, string) (*entities.APIToken, error) {
	return nil, assert.AnError
}

func (r *snapshotBlockingTokenRepo) ListAll(ctx context.Context) ([]*entities.APIToken, error) {
	tokens, err := r.memTokenRepo.ListAll(ctx)
	r.once.Do(func() { close(r.listed) })
	<-r.release
	return tokens, err
}

func TestSimpleAuthService_ReconcileCannotReviveConcurrentRevocation(t *testing.T) {
	auth := NewSimpleAuthService()
	base := newMemTokenRepo()
	repo := &snapshotBlockingTokenRepo{memTokenRepo: base, listed: make(chan struct{}), release: make(chan struct{})}
	named := makeToken("apt_stale_snapshot", entities.APITokenScopeUser, "u", "",
		[]entities.Permission{entities.PermissionSessionRead}, nil)
	require.NoError(t, base.Create(context.Background(), named))
	require.NoError(t, auth.LoadAPIToken(context.Background(), named))
	auth.SetAPITokenRepository(repo)

	reconcileDone := make(chan error, 1)
	go func() { reconcileDone <- auth.ReconcileAPITokens(context.Background()) }()
	<-repo.listed // reconciliation now owns a snapshot that still contains named
	require.NoError(t, base.Delete(context.Background(), named.ID()))
	revokeDone := make(chan struct{})
	go func() { auth.RevokeAPIToken(named.Secret()); close(revokeDone) }()
	select {
	case <-revokeDone:
		t.Fatal("revocation bypassed the in-flight stale reconciliation snapshot")
	default:
	}
	close(repo.release)
	require.NoError(t, <-reconcileDone)
	<-revokeDone
	if _, err := auth.ValidateAPIKey(context.Background(), named.Secret()); err == nil {
		t.Fatal("stale reconciliation revived a deleted API token")
	}
}

// ReconcileAPITokens must drop a named token that was deleted on another
// replica (no longer present in the repository) so that replica cannot keep
// accepting it indefinitely. Legacy static/personal API keys (the apiKeys map)
// must remain untouched.
func TestSimpleAuthService_Reconcile_DropsDeletedTokenPreservesLegacy(t *testing.T) {
	auth := NewSimpleAuthService()
	repo := newMemTokenRepo()

	// A named personal token + a legacy personal API key coexist.
	named := makeToken("apt_named_secret", entities.APITokenScopeUser,
		entities.UserID("u1"), "",
		[]entities.Permission{entities.PermissionSessionRead}, nil)
	require.NoError(t, repo.Create(context.Background(), named))

	pk := entities.NewPersonalAPIKey(entities.UserID("legacy-user"), "ap_legacy_value")
	require.NoError(t, auth.LoadPersonalAPIKey(context.Background(), pk))
	require.NoError(t, auth.LoadAPIToken(context.Background(), named))

	auth.SetAPITokenRepository(repo)

	// Both authenticate before reconciliation.
	if _, err := auth.ValidateAPIKey(context.Background(), "apt_named_secret"); err != nil {
		t.Fatalf("named token should authenticate before reconcile: %v", err)
	}
	if _, err := auth.ValidateAPIKey(context.Background(), "ap_legacy_value"); err != nil {
		t.Fatalf("legacy key should authenticate before reconcile: %v", err)
	}

	// Simulate another replica deleting the named token from the store.
	require.NoError(t, repo.Delete(context.Background(), named.ID()))

	// Reconciliation rebuilds the named-token map from the store; the deleted
	// token is gone.
	require.NoError(t, auth.ReconcileAPITokens(context.Background()))

	if _, err := auth.ValidateAPIKey(context.Background(), "apt_named_secret"); err == nil {
		t.Error("deleted named token must not authenticate after reconcile")
	}
	if !auth.IsAPITokenLoaded("apt_named_secret") {
		// expected: it was dropped
	} else {
		t.Error("deleted named token should be removed from in-memory map")
	}

	// Legacy key is unaffected by reconciliation.
	user, err := auth.ValidateAPIKey(context.Background(), "ap_legacy_value")
	require.NoError(t, err, "legacy personal API key must remain authenticatable")
	assert.Equal(t, entities.UserID("legacy-user"), user.ID())
}

// ReconcileAPITokens must also pick up tokens created on another replica.
func TestSimpleAuthService_Reconcile_PicksUpTokensCreatedElsewhere(t *testing.T) {
	auth := NewSimpleAuthService()
	repo := newMemTokenRepo()

	named := makeToken("apt_other_replica", entities.APITokenScopeUser,
		entities.UserID("u2"), "",
		[]entities.Permission{entities.PermissionSessionRead}, nil)
	require.NoError(t, repo.Create(context.Background(), named))

	auth.SetAPITokenRepository(repo)
	// This replica never loaded the token yet. The synchronous repository-miss
	// path makes it valid immediately; reconciliation remains idempotent.
	if _, err := auth.ValidateAPIKey(context.Background(), "apt_other_replica"); err != nil {
		t.Fatalf("persisted token should authenticate before reconcile: %v", err)
	}
	require.NoError(t, auth.ReconcileAPITokens(context.Background()))
	if _, err := auth.ValidateAPIKey(context.Background(), "apt_other_replica"); err != nil {
		t.Fatalf("token should authenticate after reconcile: %v", err)
	}
}

func TestSimpleAuthService_RepositoryMissPicksUpTokenCreatedOnAnotherReplica(t *testing.T) {
	auth := NewSimpleAuthService()
	repo := newMemTokenRepo()
	named := makeToken("apt_immediate_other_replica", entities.APITokenScopeUser,
		entities.UserID("u3"), "", []entities.Permission{entities.PermissionSessionRead}, nil)
	require.NoError(t, repo.Create(context.Background(), named))
	auth.SetAPITokenRepository(repo)

	user, err := auth.ValidateAPIKey(context.Background(), named.Secret())
	require.NoError(t, err, "persisted token must authenticate before periodic reconciliation")
	assert.Equal(t, entities.UserID("u3"), user.ID())
	assert.True(t, auth.IsAPITokenLoaded(named.Secret()), "repository miss should warm the local cache")
}

func TestSimpleAuthService_RepositoryMissRejectsExpiredAndFailsClosed(t *testing.T) {
	t.Run("expired authoritative token", func(t *testing.T) {
		auth := NewSimpleAuthService()
		repo := newMemTokenRepo()
		expired := time.Now().Add(-time.Second)
		named := makeToken("apt_expired_other_replica", entities.APITokenScopeUser,
			entities.UserID("u4"), "", []entities.Permission{entities.PermissionSessionRead}, &expired)
		require.NoError(t, repo.Create(context.Background(), named))
		auth.SetAPITokenRepository(repo)
		_, err := auth.ValidateAPIKey(context.Background(), named.Secret())
		require.ErrorContains(t, err, "expired")
		assert.False(t, auth.IsAPITokenLoaded(named.Secret()))
	})

	t.Run("repository failure", func(t *testing.T) {
		auth := NewSimpleAuthService()
		auth.SetAPITokenRepository(&failingLookupTokenRepo{memTokenRepo: newMemTokenRepo()})
		_, err := auth.ValidateAPIKey(context.Background(), "apt_repository_failure")
		require.ErrorContains(t, err, "repository unavailable")
		assert.False(t, auth.IsAPITokenLoaded("apt_repository_failure"))
	})
}

func TestSimpleAuthService_RepositoryMissCannotReviveDeletedToken(t *testing.T) {
	auth := NewSimpleAuthService()
	repo := newMemTokenRepo()
	named := makeToken("apt_deleted_other_replica", entities.APITokenScopeUser,
		entities.UserID("u5"), "", []entities.Permission{entities.PermissionSessionRead}, nil)
	require.NoError(t, repo.Create(context.Background(), named))
	auth.SetAPITokenRepository(repo)
	require.NoError(t, auth.LoadAPIToken(context.Background(), named))
	require.NoError(t, repo.Delete(context.Background(), named.ID()))
	auth.RevokeAPIToken(named.Secret())

	for i := 0; i < 3; i++ {
		_, err := auth.ValidateAPIKey(context.Background(), named.Secret())
		require.Error(t, err, "deleted token was reaccepted on attempt %d", i+1)
	}
	assert.False(t, auth.IsAPITokenLoaded(named.Secret()))
}

func TestSimpleAuthService_Reconcile_NoRepoNoOp(t *testing.T) {
	auth := NewSimpleAuthService()
	// No repository wired: reconcile is a no-op and never panics.
	require.NoError(t, auth.ReconcileAPITokens(context.Background()))
}
