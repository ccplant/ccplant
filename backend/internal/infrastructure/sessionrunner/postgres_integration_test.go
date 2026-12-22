package sessionrunner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
)

func TestPostgreSQLEncryptedManagerCRUD(t *testing.T) {
	databaseURL := os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL")
	if databaseURL == "" {
		t.Skip("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL is not set")
	}

	ctx := context.Background()
	backend, err := kvstore.NewPostgreSQLStore(ctx, databaseURL)
	require.NoError(t, err)
	var keyring kvstore.EnvelopeKeyring
	if encodedKeys := os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_KMS_KEYS"); encodedKeys != "" {
		var keys map[string]string
		require.NoError(t, json.Unmarshal([]byte(encodedKeys), &keys))
		keyring, err = kvstore.NewScopedBranchKMSKeyring(ctx,
			os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_KMS_ACTIVE_KEY_ID"),
			os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_KMS_REGION"), keys, backend, 15*time.Minute, 128)
		require.NoError(t, err)
	} else {
		keyring, err = kvstore.NewLocalKeyring("integration", map[string]string{
			"integration": "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=",
		})
		require.NoError(t, err)
	}
	encrypted, err := kvstore.NewEncryptedStore(backend, keyring)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, encrypted.Close()) })
	if migratedNamespace := os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_MIGRATED_NAMESPACE"); migratedNamespace != "" {
		migratedManagers, listErr := NewStore(encrypted, migratedNamespace).ListManagers(ctx)
		require.NoError(t, listErr)
		require.NotEmpty(t, migratedManagers)
	}

	namespace := fmt.Sprintf("postgres-crud-%d", time.Now().UnixNano())
	managerID := "postgres-crud-manager"
	store := NewStore(encrypted, namespace)
	manager := &core.Manager{ID: managerID, Name: "before-update", Enabled: true}
	require.NoError(t, store.CreateManager(ctx, manager))
	t.Cleanup(func() {
		current, getErr := store.GetManager(context.Background(), managerID)
		if getErr == nil && current != nil {
			require.NoError(t, store.DeleteManager(context.Background(), managerID))
		}
	})

	created, err := store.GetManager(ctx, managerID)
	require.NoError(t, err)
	require.Equal(t, "before-update", created.Name)
	managers, err := store.ListManagers(ctx)
	require.NoError(t, err)
	require.Len(t, managers, 1)
	require.Equal(t, managerID, managers[0].ID)

	db, err := sql.Open("pgx", databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var rawValue []byte
	var resourceLabel string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value,
metadata->'labels'->>'agentapi.proxy/session-runner-resource'
FROM agentapi_records WHERE kind = 'secret' AND namespace = $1 AND key = $2`,
		namespace, managerName(managerID)).Scan(&rawValue, &resourceLabel))
	require.Equal(t, "manager", resourceLabel)
	require.Contains(t, string(rawValue), "agentapi-kv-envelope/v1")
	require.False(t, bytes.Contains(rawValue, []byte(managerID)))
	require.False(t, bytes.Contains(rawValue, []byte(manager.Name)))

	manager.Name = "after-update"
	manager.Draining = true
	require.NoError(t, store.UpdateManager(ctx, manager))
	updated, err := store.GetManager(ctx, managerID)
	require.NoError(t, err)
	require.Equal(t, "after-update", updated.Name)
	require.True(t, updated.Draining)

	require.NoError(t, store.DeleteManager(ctx, managerID))
	_, err = store.GetManager(ctx, managerID)
	require.True(t, errors.Is(err, core.ErrNotFound))
	managers, err = store.ListManagers(ctx)
	require.NoError(t, err)
	require.Empty(t, managers)
}
