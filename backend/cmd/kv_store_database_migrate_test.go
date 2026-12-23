package cmd

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

func TestKVStoreDatabaseMigration(t *testing.T) {
	databaseURL := os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL")
	if databaseURL == "" {
		t.Skip("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL is not set")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	schema := pgx.Identifier{"database_migration_" + time.Now().Format("20060102150405_000000000")}.Sanitize()
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	parsed, err := url.Parse(databaseURL)
	require.NoError(t, err)
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	targetURL := parsed.String()

	sourcePath := filepath.Join(t.TempDir(), "source.db")
	source, err := kvstore.NewLibSQLStore(ctx, sourcePath, "")
	require.NoError(t, err)
	for _, namespace := range []string{"first", "second"} {
		_, err := source.Create(ctx, kvstore.Record{
			Kind: kvstore.KindConfigMap, Namespace: namespace, Key: "extension",
			Value: []byte(`{"metadata":{"name":"extension"},"data":{"value":"fixture"}}`),
		})
		require.NoError(t, err)
	}
	_, err = source.Create(ctx, kvstore.Record{
		Kind: kvstore.KindConfigMap, Namespace: "first", Key: "agentapi-kv-replication-lock-fixture",
		Value: []byte(`{"metadata":{"name":"agentapi-kv-replication-lock-fixture","labels":{"internal.ccplant.io/kv-replication-lock":"true"}}}`),
	})
	require.NoError(t, err)
	require.NoError(t, source.Close())

	usagePath := filepath.Join(t.TempDir(), "usage.db")
	usage, err := repositories.NewLibSQLUsageRepository(ctx, usagePath, "")
	require.NoError(t, err)
	occurred := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	_, err = usage.InsertEvents(ctx, []entities.UsageEvent{{
		EventID: "usage", SessionID: "session", UserID: "principal", Scope: "user",
		AgentType: "codex", Model: "model", InputTokens: 1 << 33, OccurredAt: occurred,
	}})
	require.NoError(t, err)
	require.NoError(t, usage.Close())
	counts, err := repositories.NewLibSQLSessionCountRepository(ctx, sourcePath, "")
	require.NoError(t, err)
	require.NoError(t, counts.SaveEvent(ctx, entities.SessionStatusUsageEvent{
		EventID: "status", SessionID: "session", PrincipalID: "principal",
		Pool: "pool", Scope: "user", Status: "running", OccurredAt: occurred,
	}))
	require.NoError(t, counts.Close())

	args := []string{
		"--mode=database", "--primary-backend=libsql", "--primary-database-url=" + sourcePath,
		"--secondary-backend=postgres-encrypted", "--secondary-database-url=" + targetURL,
		"--encryption-provider=local", "--encryption-active-key-id=test",
		`--encryption-keys-json={"test":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`,
		"--usage-source-url=" + usagePath, "--session-count-source-url=" + sourcePath,
	}
	run := func(flags ...string) error {
		command := newKVStoreMigrateCommand()
		command.SetArgs(append(args, flags...))
		return command.ExecuteContext(ctx)
	}
	require.NoError(t, run("--dry-run"))
	target, err := sql.Open("pgx", targetURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = target.Close() })
	var initialized bool
	require.NoError(t, target.QueryRowContext(ctx, "SELECT to_regclass('agentapi_config_maps') IS NOT NULL").Scan(&initialized))
	require.False(t, initialized)
	blockingRepo, err := repositories.NewUsageRepository(ctx, targetURL, "")
	require.NoError(t, err)
	_, err = blockingRepo.InsertEvents(ctx, []entities.UsageEvent{{
		EventID: "existing", SessionID: "session", UserID: "principal", Scope: "user",
		AgentType: "codex", Model: "model", OccurredAt: occurred,
	}})
	require.NoError(t, err)
	require.NoError(t, blockingRepo.Close())
	require.ErrorContains(t, run("--writers-stopped"), "agentapi_usage_events is not empty")
	var rolledBack int
	require.NoError(t, target.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_config_maps").Scan(&rolledBack))
	require.Zero(t, rolledBack)
	_, err = target.ExecContext(ctx, `INSERT INTO agentapi_config_maps (namespace, key, version, value, updated_at)
VALUES ('first', 'stale', 1, decode('aa', 'hex'), now())`)
	require.NoError(t, err)
	_, err = target.ExecContext(ctx, "ALTER TABLE agentapi_usage_events ADD CONSTRAINT migration_reject_usage CHECK (event_id <> 'usage')")
	require.NoError(t, err)
	require.NoError(t, run("--dry-run", "--replace-destination"))
	require.ErrorContains(t, run("--writers-stopped", "--replace-destination"), "check constraint")
	require.NoError(t, target.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_config_maps WHERE key='stale'").Scan(&rolledBack))
	require.Equal(t, 1, rolledBack)
	require.NoError(t, target.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_usage_events WHERE event_id='existing'").Scan(&rolledBack))
	require.Equal(t, 1, rolledBack)
	_, err = target.ExecContext(ctx, "ALTER TABLE agentapi_usage_events DROP CONSTRAINT migration_reject_usage")
	require.NoError(t, err)
	require.NoError(t, run("--writers-stopped", "--replace-destination"))
	require.ErrorContains(t, run("--writers-stopped"), "not empty")
	require.NoError(t, target.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_config_maps WHERE key='stale'").Scan(&rolledBack))
	require.Zero(t, rolledBack)
	require.NoError(t, target.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_usage_events WHERE event_id='existing'").Scan(&rolledBack))
	require.Zero(t, rolledBack)

	var resources int
	require.NoError(t, target.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_config_maps WHERE key='extension' AND namespace IN ('first', 'second')").Scan(&resources))
	require.Equal(t, 2, resources)
	require.NoError(t, target.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_config_maps WHERE key='agentapi-kv-replication-lock-fixture'").Scan(&resources))
	require.Zero(t, resources)
	storage, err := kvstore.NewPostgreSQLStore(ctx, targetURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = storage.Close() })
	keyring, err := kvstore.NewLocalKeyring("test", map[string]string{"test": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="})
	require.NoError(t, err)
	encrypted, err := kvstore.NewEncryptedStore(storage, keyring)
	require.NoError(t, err)
	for _, namespace := range []string{"first", "second"} {
		record, err := encrypted.Get(ctx, kvstore.KindConfigMap, namespace, "extension")
		require.NoError(t, err)
		require.JSONEq(t, `{"metadata":{"name":"extension"},"data":{"value":"fixture"}}`, string(record.Value))
	}

	pgUsage, err := repositories.NewUsageRepository(ctx, targetURL, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = pgUsage.Close() })
	summary, err := pgUsage.Aggregate(ctx, entities.UsageQuery{UserID: "principal"})
	require.NoError(t, err)
	require.EqualValues(t, 1<<33, summary.InputTokens)
	duplicate, err := pgUsage.InsertEvents(ctx, []entities.UsageEvent{{
		EventID: "usage", SessionID: "session", UserID: "principal", Scope: "user",
		AgentType: "codex", Model: "model", OccurredAt: occurred,
	}})
	require.NoError(t, err)
	require.EqualValues(t, 1, duplicate.Duplicates)
	pgCounts, err := repositories.NewSessionCountRepository(ctx, "postgres", targetURL, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = pgCounts.Close() })
	runtimeRepo, ok := pgCounts.(portrepos.SessionRuntimeRepository)
	require.True(t, ok)
	events, err := runtimeRepo.ListRuntimeEvents(ctx, entities.SessionRuntimeQuery{
		PrincipalID: "principal", From: occurred.Add(-time.Hour), To: occurred.Add(time.Hour),
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "running", events[0].Status)
	require.NoError(t, pgCounts.SaveEvent(ctx, events[0]))
}
