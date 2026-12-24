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
	if !principalCanAccess(principal, labels) {
		t.Fatal("member could not access its TeamConfig")
	}
	if principalCanAccess(authzscope.Principal{TeamIDs: []string{"team-01ARZ3NDEKTSV4RRFFQ69G5FAW"}}, labels) {
		t.Fatal("a different team could access the TeamConfig")
	}
	delete(labels, "agentapi.proxy/team-config")
	if principalCanAccess(principal, labels) {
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
