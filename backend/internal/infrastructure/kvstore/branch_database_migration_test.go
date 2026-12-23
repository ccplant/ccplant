package kvstore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestScopedCloudBranchDatabaseMigration(t *testing.T) {
	databaseURL := os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL")
	if databaseURL == "" {
		t.Skip("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL is not set")
	}
	t.Run("local-wrapping-keys", func(t *testing.T) {
		keys := make(map[string]cipher.AEAD)
		for _, id := range []string{"source", "destination"} {
			var key [32]byte
			_, err := rand.Read(key[:])
			require.NoError(t, err)
			block, err := aes.NewCipher(key[:])
			clear(key[:])
			require.NoError(t, err)
			keys[id], err = cipher.NewGCMWithRandomNonce(block)
			require.NoError(t, err)
		}
		verifyScopedCloudBranchMigration(t, databaseURL, "source", "destination", func() branchKMSProvider {
			return localMigrationBranchProvider{keys: keys}
		})
	})
	t.Run("cloud-KMS", func(t *testing.T) {
		keyRef := os.Getenv("AGENTAPI_TEST_CLOUD_KMS_KEY_RESOURCE")
		if keyRef == "" {
			t.Skip("AGENTAPI_TEST_CLOUD_KMS_KEY_RESOURCE is not set")
		}
		verifyScopedCloudBranchMigration(t, databaseURL, keyRef, keyRef, func() branchKMSProvider {
			provider, err := newCloudKMSProvider(t.Context())
			require.NoError(t, err)
			return provider
		})
	})
}

// localMigrationBranchProvider replaces Cloud KMS without keeping wrapped keys in memory.
type localMigrationBranchProvider struct {
	keys map[string]cipher.AEAD
}

func (p localMigrationBranchProvider) Name() string { return "cloud-kms" }

func (p localMigrationBranchProvider) Encrypt(_ context.Context, keyRef string, plaintext []byte, aad map[string]string) ([]byte, error) {
	return p.keys[keyRef].Seal(nil, nil, plaintext, branchAAD(aad)), nil
}

func (p localMigrationBranchProvider) Decrypt(_ context.Context, keyRef string, ciphertext []byte, aad map[string]string) ([]byte, error) {
	return p.keys[keyRef].Open(nil, nil, ciphertext, branchAAD(aad))
}

func verifyScopedCloudBranchMigration(t *testing.T, databaseURL, sourceKeyRef, destinationKeyRef string, provider func() branchKMSProvider) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	schema := fmt.Sprintf("test_branch_migration_%d", time.Now().UnixNano())
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		require.NoError(t, err)
	})
	targetURL, err := url.Parse(databaseURL)
	require.NoError(t, err)
	query := targetURL.Query()
	query.Set("search_path", schema)
	targetURL.RawQuery = query.Encode()

	wrap := func(store Store, registry BranchKeyRegistry, id, keyRef string) Store {
		keyring, err := newPersistentBranchKMSKeyring(id, map[string]string{id: keyRef}, provider(), registry, nil, time.Minute, 8, true)
		require.NoError(t, err)
		wrapped, err := NewEncryptedStore(store, keyring)
		require.NoError(t, err)
		return wrapped
	}
	sourcePath := filepath.Join(t.TempDir(), "source.db")
	source, err := NewLibSQLStore(ctx, sourcePath, "")
	require.NoError(t, err)
	writer := wrap(source, source, "source", sourceKeyRef)
	record := Record{Kind: KindSecret, Namespace: "app", Key: "test-secret", Value: secretDocument(t, "test-secret", nil, "fixture")}
	_, err = writer.Create(ctx, record)
	require.NoError(t, err)
	var sourceKeys int
	require.NoError(t, source.db.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_kv_branch_keys").Scan(&sourceKeys))
	require.Equal(t, 1, sourceKeys)
	require.NoError(t, writer.Close())

	readOnly, err := OpenLibSQLMigrationSource(sourcePath, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = readOnly.Close() })
	sourceRegistry, ok := readOnly.(BranchKeyRegistry)
	require.True(t, ok)
	migrationSource := wrap(readOnly, sourceRegistry, "source", sourceKeyRef)
	_, inventory, err := InventoryDatabaseMigration(ctx, migrationSource, nil)
	require.NoError(t, err)

	target, err := NewPostgreSQLStore(ctx, targetURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = target.Close() })
	encryptedTarget := wrap(target, target, "destination", destinationKeyRef)
	targetConn, err := pgx.Connect(ctx, targetURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = targetConn.Close(context.Background()) })
	migrate := func(replace bool) {
		tx, err := targetConn.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(context.Background()) }()
		require.NoError(t, CopyDatabaseResources(ctx, tx, migrationSource, encryptedTarget, inventory, replace, func(string, int64) {}))
		require.NoError(t, tx.Commit(ctx))
	}
	migrate(false)
	migrate(true)
	var sourceRows, destinationRows int
	require.NoError(t, targetConn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE key_id = 'source'),
count(*) FILTER (WHERE key_id = 'destination' AND provider = 'cloud-kms' AND status = 'active')
FROM agentapi_kv_branch_keys`).Scan(&sourceRows, &destinationRows))
	require.Zero(t, sourceRows)
	require.Equal(t, 1, destinationRows)

	// Open a fresh database handle and keyring to force a cold-cache decrypt.
	reader, err := NewPostgreSQLStore(ctx, targetURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = reader.Close() })
	got, err := wrap(reader, reader, "destination", destinationKeyRef).Get(ctx, record.Kind, record.Namespace, record.Key)
	require.NoError(t, err)
	require.Equal(t, record.Value, got.Value)
}
