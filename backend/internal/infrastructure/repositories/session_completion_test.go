package repositories

import (
	"encoding/base64"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSessionCompletionEncryptedCAS(t *testing.T) {
	ctx := t.Context()
	alice := authzscope.WithPrincipal(ctx, authzscope.Principal{UserID: "alice"})
	bob := authzscope.WithPrincipal(ctx, authzscope.Principal{UserID: "bob", Admin: true})
	path := "file://" + filepath.Join(t.TempDir(), "completions.db")
	keyring, err := kvstore.NewLocalKeyring("test", map[string]string{
		"test": base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
	})
	require.NoError(t, err)
	open := func() kvstore.Store {
		db, err := kvstore.NewLibSQLStore(ctx, path, "")
		require.NoError(t, err)
		store, err := kvstore.NewEncryptedStore(db, keyring)
		require.NoError(t, err)
		return store
	}

	store := open()
	repo := NewSessionCompletionRepository(store, "ns")
	entry := SessionCompletion{SourceID: "source", TargetID: "target", OwnerID: "alice", TokenID: "token-id", State: "pending"}
	require.ErrorIs(t, repo.Create(bob, entry), kvstore.ErrAccessDenied)
	require.NoError(t, repo.Create(alice, entry))
	require.ErrorIs(t, repo.Create(alice, entry), kvstore.ErrConflict)
	require.NoError(t, store.Close())

	reopened := open()
	t.Cleanup(func() { _ = reopened.Close() })
	repo = NewSessionCompletionRepository(reopened, "ns")
	_, err = repo.Get(bob, entry.SourceID)
	require.ErrorIs(t, err, kvstore.ErrNotFound)
	rows, err := repo.Pending(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	got, err := repo.Get(alice, entry.SourceID)
	require.NoError(t, err)
	require.Equal(t, rows[0], got)
	require.Equal(t, entry.TokenID, got.TokenID)
	require.Positive(t, got.Version)
	require.False(t, got.CreatedAt.IsZero())
	require.Equal(t, got.CreatedAt, got.UpdatedAt)

	changed := got
	changed.TargetID = "someone-else"
	require.ErrorIs(t, repo.Update(ctx, changed), kvstore.ErrConflict)
	changed = got
	changed.OwnerID = "bob"
	require.ErrorIs(t, repo.Update(ctx, changed), kvstore.ErrConflict)
	changed = got
	changed.TokenID = ""
	require.ErrorIs(t, repo.Update(ctx, changed), kvstore.ErrConflict)

	got.State, got.Outcome = "ready", "success"
	require.NoError(t, repo.Update(ctx, got))
	require.ErrorIs(t, repo.Update(ctx, rows[0]), kvstore.ErrConflict)
	ready, err := repo.Get(alice, entry.SourceID)
	require.NoError(t, err)
	require.Equal(t, "ready", ready.State)
	require.Equal(t, "success", ready.Outcome)
	require.Greater(t, ready.Version, got.Version)
	ready.State = "delivered"
	require.NoError(t, repo.Update(ctx, ready))
	rows, err = repo.Pending(ctx)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestSessionCompletionPruneOnlyExpiredTerminalRecords(t *testing.T) {
	ctx := t.Context()
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	repo := NewSessionCompletionRepository(store, "ns")
	before := time.Now().UTC()
	old := before.Add(-time.Minute)
	for _, state := range []string{"pending", "ready", "sending", "delivered", "failed"} {
		entry := SessionCompletion{SourceID: state, TargetID: "parent", OwnerID: "alice", State: state, CreatedAt: old}
		if state == "failed" {
			entry.UpdatedAt = before
		}
		require.NoError(t, repo.Create(ctx, entry))
	}

	bob := authzscope.WithPrincipal(ctx, authzscope.Principal{UserID: "bob", TeamIDs: []string{"alice"}})
	require.NoError(t, repo.Prune(bob, before))
	_, err := repo.Get(ctx, "delivered")
	require.NoError(t, err)
	rows, err := repo.Pending(bob)
	require.NoError(t, err)
	require.Empty(t, rows)

	require.NoError(t, repo.Prune(ctx, before))
	_, err = repo.Get(ctx, "delivered")
	require.ErrorIs(t, err, kvstore.ErrNotFound)
	_, err = repo.Get(ctx, "failed")
	require.NoError(t, err)
	rows, err = repo.Pending(ctx)
	require.NoError(t, err)
	var sources []string
	for _, row := range rows {
		sources = append(sources, row.SourceID)
	}
	require.ElementsMatch(t, []string{"pending", "ready", "sending"}, sources)
}

func TestSessionCompletionRejectsMismatchedRecord(t *testing.T) {
	ctx := t.Context()
	repo := NewSessionCompletionRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "ns")
	entry := SessionCompletion{SourceID: "test", TargetID: "test", State: "pending", OwnerID: "alice"}
	require.ErrorIs(t, repo.Create(ctx, entry), kvstore.ErrAccessDenied)
	entry.TargetID = "parent"
	record, err := repo.encode(entry)
	require.NoError(t, err)
	record.Version = 1
	record.Labels[completionOwner] = "other"
	_, err = repo.decode(ctx, record)
	require.ErrorIs(t, err, kvstore.ErrNotFound)
}
