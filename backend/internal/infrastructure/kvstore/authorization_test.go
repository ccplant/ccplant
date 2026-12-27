package kvstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type unwrapCountingKeyring struct {
	EnvelopeKeyring
	unwraps int
}

func (k *unwrapCountingKeyring) UnwrapDataKey(ctx context.Context, keyID string, wrapped []byte, record Record) ([]byte, error) {
	k.unwraps++
	return k.EnvelopeKeyring.UnwrapDataKey(ctx, keyID, wrapped, record)
}

func TestEncryptedStoreRejectsUserSwapBeforeKeyUnwrap(t *testing.T) {
	backend := newMemoryStore()
	base, err := NewLocalKeyring("current", map[string]string{"current": randomEncodedKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	keyring := &unwrapCountingKeyring{EnvelopeKeyring: base}
	store, err := NewEncryptedStore(backend, keyring)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"resource": "settings", "agentapi.proxy/settings-name": "alice"}
	value := secretDocument(t, "alice", labels, "alice-secret")
	created, err := store.Create(context.Background(), Record{Kind: KindSecret, Namespace: "ns", Key: "alice", Labels: labels, Value: value})
	if err != nil {
		t.Fatal(err)
	}

	bob := authzscope.WithPrincipal(context.Background(), authzscope.Principal{ActorID: "bob", UserID: "bob"})
	if _, err := store.Get(bob, KindSecret, "ns", "alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user Get error = %v, want not found", err)
	}
	if keyring.unwraps != 0 {
		t.Fatalf("unauthorized Get unwrapped %d keys", keyring.unwraps)
	}
	if err := store.Delete(bob, KindSecret, "ns", "alice", created.Version); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user Delete error = %v, want not found", err)
	}
	bobLabels := map[string]string{"resource": "settings", "agentapi.proxy/settings-name": "bob"}
	bobValue := secretDocument(t, "alice", bobLabels, "replacement")
	if _, err := store.Update(bob, Record{Kind: KindSecret, Namespace: "ns", Key: "alice", Labels: bobLabels, Value: bobValue, Version: created.Version}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user Update error = %v, want not found", err)
	}
	records, err := store.List(bob, Query{Kind: KindSecret, Namespace: "ns", LabelSelector: "resource=settings"})
	if err != nil {
		t.Fatal(err)
	} else if len(records) != 0 {
		t.Fatal("cross-user List returned an owned record")
	}

	alice := authzscope.WithPrincipal(context.Background(), authzscope.Principal{ActorID: "alice", UserID: "alice"})
	if _, err := store.Get(alice, KindSecret, "ns", "alice"); err != nil {
		t.Fatalf("owner Get: %v", err)
	}
	if keyring.unwraps != 1 {
		t.Fatalf("owner Get unwraps = %d, want 1", keyring.unwraps)
	}
}

func TestEncryptedStoreRejectsTeamSwap(t *testing.T) {
	backend := newMemoryStore()
	store := encryptedTestStore(t, backend, "current", map[string]string{"current": randomEncodedKey(t)})
	labels := map[string]string{
		"resource": "profile", "agentapi.proxy/session-profile-scope": "team",
		"agentapi.proxy/session-profile-user-id":      "creator",
		"agentapi.proxy/session-profile-team-id-hash": hashIdentity("org/red")[:63],
	}
	value := secretDocument(t, "profile", labels, "team-secret")
	if _, err := store.Create(context.Background(), Record{Kind: KindSecret, Namespace: "ns", Key: "profile", Labels: labels, Value: value}); err != nil {
		t.Fatal(err)
	}
	red := authzscope.WithPrincipal(context.Background(), authzscope.Principal{ActorID: "member", UserID: "member", TeamIDs: []string{"org/red"}})
	if _, err := store.Get(red, KindSecret, "ns", "profile"); err != nil {
		t.Fatalf("team member Get: %v", err)
	}
	blue := authzscope.WithPrincipal(context.Background(), authzscope.Principal{ActorID: "member", UserID: "creator", TeamIDs: []string{"org/blue"}})
	if _, err := store.Get(blue, KindSecret, "ns", "profile"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other-team Get error = %v, want not found", err)
	}
}

func TestTeamConfigStorageAcceptsCanonicalTeamPrincipal(t *testing.T) {
	teamID := "team-01ARZ3NDEKTSV4RRFFQ69G5FAV"
	principal := authzscope.Principal{TeamIDs: []string{teamID}}
	labels := map[string]string{
		"agentapi.proxy/team-id":     strings.ToLower(teamID),
		"agentapi.proxy/team-config": "true",
	}
	if !scopeAccess(principal, resolveLegacyScope(labels)) {
		t.Fatal("member could not access its TeamConfig")
	}
	if scopeAccess(authzscope.Principal{TeamIDs: []string{"team-01ARZ3NDEKTSV4RRFFQ69G5FAW"}}, resolveLegacyScope(labels)) {
		t.Fatal("a different team could access the TeamConfig")
	}
	delete(labels, "agentapi.proxy/team-config")
	if scopeAccess(principal, resolveLegacyScope(labels)) {
		t.Fatal("TeamConfig label matching applied to another resource")
	}
}

func TestEncryptedStoreOwnershipTransferRequiresMarkerAndTargetAccess(t *testing.T) {
	backend := newMemoryStore()
	store := encryptedTestStore(t, backend, "current", map[string]string{"current": randomEncodedKey(t)})
	userLabels := map[string]string{
		"resource": "webhook", "agentapi.proxy/webhook-user-id": "alice",
	}
	created, err := store.Create(context.Background(), Record{
		Kind: KindSecret, Namespace: "ns", Key: "hook", Labels: userLabels,
		Value: secretDocument(t, "hook", userLabels, "write-only-secret"),
	})
	if err != nil {
		t.Fatal(err)
	}
	teamLabels := map[string]string{
		"resource": "webhook", "agentapi.proxy/webhook-team-id-hash": hashIdentity("org/red")[:63],
	}
	replacement := Record{Kind: KindSecret, Namespace: "ns", Key: "hook", Labels: teamLabels,
		Value: secretDocument(t, "hook", teamLabels, "write-only-secret"), Version: created.Version}
	alice := authzscope.WithPrincipal(context.Background(), authzscope.Principal{
		ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/red"},
	})
	if _, err := store.Update(alice, replacement); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("ordinary owner-scope Update error = %v, want access denied", err)
	}
	wrongTeam := authzscope.WithOwnershipTransfer(authzscope.WithPrincipal(context.Background(), authzscope.Principal{
		ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/blue"},
	}))
	if _, err := store.Update(wrongTeam, replacement); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("unauthorized target transfer error = %v, want access denied", err)
	}
	transferred, err := store.Update(authzscope.WithOwnershipTransfer(alice), replacement)
	if err != nil {
		t.Fatalf("authorized ownership transfer: %v", err)
	}
	if string(transferred.Value) != string(replacement.Value) {
		t.Fatal("ownership transfer changed plaintext document")
	}
}

func TestEncryptedStoreAllowsExplicitDelegatedUser(t *testing.T) {
	backend := newMemoryStore()
	store := encryptedTestStore(t, backend, "current", map[string]string{"current": randomEncodedKey(t)})
	labels := map[string]string{"resource": "credentials", "agentapi.proxy/credentials-name": "alice"}
	value := secretDocument(t, "alice", labels, "alice-secret")
	if _, err := store.Create(context.Background(), Record{Kind: KindSecret, Namespace: "ns", Key: "alice", Labels: labels, Value: value}); err != nil {
		t.Fatal(err)
	}

	teamServiceAccount := authzscope.WithPrincipal(context.Background(), authzscope.Principal{
		ActorID: "sa-org-red", UserID: "sa-org-red", TeamIDs: []string{"org/red"}, DelegatedUserIDs: []string{"alice"},
	})
	if _, err := store.Get(teamServiceAccount, KindSecret, "ns", "alice"); err != nil {
		t.Fatalf("delegated user Get: %v", err)
	}
}

func TestEncryptedStoreAllowsBaseSettingsReadButRejectsMutation(t *testing.T) {
	backend := newMemoryStore()
	store := encryptedTestStore(t, backend, "current", map[string]string{"current": randomEncodedKey(t)})
	labels := map[string]string{"resource": "settings", "agentapi.proxy/settings-name": "base"}
	value := secretDocument(t, "base", labels, "base-secret")
	created, err := store.Create(context.Background(), Record{
		Kind: KindSecret, Namespace: "ns", Key: "base", Labels: labels, Value: value,
	})
	if err != nil {
		t.Fatal(err)
	}

	user := authzscope.WithPrincipal(context.Background(), authzscope.Principal{ActorID: "alice", UserID: "alice"})
	if _, err := store.Get(user, KindSecret, "ns", "base"); !errors.Is(err, ErrNotFound) {
		t.Fatal("ungranted base read")
	}
	user = authzscope.WithBaseSettingsRead(user, "ns", "base")
	if _, err := store.Get(user, KindSecret, "ns", "base"); err != nil {
		t.Fatalf("base settings Get: %v", err)
	}
	if err := store.Delete(user, KindSecret, "ns", "base", created.Version); !errors.Is(err, ErrNotFound) {
		t.Fatalf("base settings Delete error = %v, want not found", err)
	}
	if _, err := store.Update(user, Record{
		Kind: KindSecret, Namespace: "ns", Key: "base", Labels: labels, Value: value, Version: created.Version,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("base settings Update error = %v, want not found", err)
	}
}

func hashIdentity(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func TestEncryptedStoreSharedRouteGrantCanReadOnlyTheGrantedRoute(t *testing.T) {
	ctx := context.Background()
	store := encryptedTestStore(t, newMemoryStore(), "current", map[string]string{"current": randomEncodedKey(t)})
	labels := map[string]string{
		"agentapi.proxy/session-route":         "true",
		"agentapi.proxy/session-route-user-id": "alice",
	}
	const key = "agentapi-session-route-shared"
	for _, identity := range []struct{ namespace, key string }{
		{"ns", key}, {"ns", "agentapi-session-route-private"}, {"other", key},
	} {
		value := secretDocument(t, identity.key, labels, "routing-metadata")
		if _, err := store.Create(ctx, Record{
			Kind: KindSecret, Namespace: identity.namespace, Key: identity.key, Labels: labels, Value: value,
		}); err != nil {
			t.Fatal(err)
		}
	}
	member := authzscope.WithPrincipal(ctx, authzscope.Principal{ActorID: "member", UserID: "member"})
	if _, err := store.Get(member, KindSecret, "ns", key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read without grant: %v", err)
	}
	shared := authzscope.WithSessionRouteRead(member, "ns", key)
	route, err := store.Get(shared, KindSecret, "ns", key)
	if err != nil {
		t.Fatalf("read granted route: %v", err)
	}
	if _, err := store.Get(shared, KindSecret, "ns", "agentapi-session-route-private"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("grant permits a different route: %v", err)
	}
	if _, err := store.Get(shared, KindSecret, "other", key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("grant permits a different namespace: %v", err)
	}
	if _, err := store.Update(shared, route); !errors.Is(err, ErrNotFound) {
		t.Fatalf("grant permits an update: %v", err)
	}
	if err := store.Delete(shared, KindSecret, "ns", key, route.Version); !errors.Is(err, ErrNotFound) {
		t.Fatalf("grant permits deletion: %v", err)
	}
}

func TestScopeAuthorization(t *testing.T) {
	member := authzscope.Principal{UserID: "alice", TeamIDs: []string{"red"}, DelegatedUserIDs: []string{"delegate"}}
	admin := authzscope.Principal{UserID: "alice", Admin: true}
	for _, tc := range []struct {
		name              string
		labels            map[string]string
		principal         authzscope.Principal
		allowed, enforced bool
	}{
		{"member", map[string]string{"agentapi.proxy/team-id": "red"}, member, true, true},
		{"hashed team label", map[string]string{"agentapi.proxy/session-profile-team-id-hash": hashIdentity("red")[:63]}, member, true, true},
		{"creator does not own team record", map[string]string{"agentapi.proxy/team-id": "blue", "agentapi.proxy/user-id": "alice"}, member, false, false},
		{"team record without owner", map[string]string{"agentapi.proxy/session-profile-scope": "team", "agentapi.proxy/session-profile-user-id": "alice"}, member, false, false},
		{"same ID in another domain", map[string]string{"agentapi.proxy/user-id": "red"}, member, false, false},
		{"owner", map[string]string{"agentapi.proxy/user-id": "alice"}, member, true, true},
		{"delegated owner", map[string]string{"agentapi.proxy/user-id": "delegate"}, member, true, true},
		{"team admin override", map[string]string{"agentapi.proxy/team-id": "blue"}, admin, true, true},
		{"admin cannot access another individual", map[string]string{"agentapi.proxy/user-id": "delegate"}, admin, false, false},
		{"team token", map[string]string{"agentapi.proxy/api-token-owner": "red", "agentapi.proxy/api-token-scope": "team"}, member, true, true},
		{"user token with matching team alias", map[string]string{"agentapi.proxy/api-token-owner": "red", "agentapi.proxy/api-token-scope": "user"}, member, false, false},
		{"ambiguous settings owner", map[string]string{"agentapi.proxy/settings-name": "alice"}, member, true, true},
		{"no owner", nil, member, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed := scopeAccess(tc.principal, resolveLegacyScope(tc.labels))
			if allowed != tc.allowed {
				t.Fatalf("scope decision = %v, want %v", allowed, tc.allowed)
			}
			ctx := authzscope.WithPrincipal(context.Background(), tc.principal)
			if enforced := authorizeRecord(ctx, Record{Kind: KindSecret, Labels: tc.labels}, "decrypt"); enforced != tc.enforced {
				t.Fatalf("enforced = %v, want %v", enforced, tc.enforced)
			}
		})
	}
}
