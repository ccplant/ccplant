package kvstore

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/labels"
)

func TestPostgreSQLResourceTableMigration(t *testing.T) {
	databaseURL := os.Getenv("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL")
	if databaseURL == "" {
		t.Skip("AGENTAPI_POSTGRES_INTEGRATION_TEST_URL is not set")
	}
	ctx := t.Context()
	db, err := sql.Open(postgresDriverName, databaseURL)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()

	schema := fmt.Sprintf("test_postgres_resources_%d", time.Now().UnixNano())
	_, err = db.ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec("DROP SCHEMA " + schema + " CASCADE")
		require.NoError(t, err)
	}()

	schemaURL, err := url.Parse(databaseURL)
	require.NoError(t, err)
	params := schemaURL.Query()
	params.Set("search_path", schema)
	schemaURL.RawQuery = params.Encode()
	legacy, err := sql.Open(postgresDriverName, schemaURL.String())
	require.NoError(t, err)
	defer func() { require.NoError(t, legacy.Close()) }()
	_, err = legacy.ExecContext(ctx, `
CREATE TABLE agentapi_secrets (
  namespace TEXT NOT NULL, key TEXT NOT NULL, version BIGINT NOT NULL,
  value BYTEA NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
  owner_scope TEXT NOT NULL, metadata JSONB NOT NULL, PRIMARY KEY (namespace, key)
);
INSERT INTO agentapi_secrets VALUES
  ('app', 'ccplant-api-signing-example', 13,
   convert_to('{"format":"agentapi-kv-envelope/v1"}', 'UTF8'), '2026-01-01T00:00:00Z', 'system',
   '{"format":"agentapi-kv-metadata/v1","labels":{}}'),
  ('app', 'agentapi-context-template-workspace', 11,
   convert_to('{"format":"agentapi-kv-envelope/v1"}', 'UTF8'), '2026-01-01T00:00:00Z', 'owner',
   '{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.proxy/context-template":"true"}}');
CREATE TABLE agentapi_records (
  resource_table TEXT NOT NULL,
  kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL,
  version BIGINT NOT NULL, value BYTEA NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
  owner_scope TEXT NOT NULL, metadata JSONB NOT NULL,
  PRIMARY KEY (kind, namespace, key, resource_table)
) PARTITION BY LIST (resource_table);
CREATE TABLE agentapi_settings PARTITION OF agentapi_records FOR VALUES IN ('agentapi_settings');
CREATE TABLE agentapi_kv_unclassified PARTITION OF agentapi_records FOR VALUES IN ('agentapi_kv_unclassified');
INSERT INTO agentapi_records VALUES
  ('agentapi_settings', 'secret', 'app', 'example', 7,
   convert_to('{"format":"agentapi-kv-envelope/v1"}', 'UTF8'), '2026-01-01T00:00:00Z', 'owner',
   '{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.proxy/settings":"true"}}'),
  ('agentapi_kv_unclassified', 'secret', 'app', 'github-broker-example', 2,
   convert_to('{"format":"agentapi-kv-envelope/v1"}', 'UTF8'), '2026-01-01T00:00:00Z', '',
   '{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.ccplant.io/github-broker-lease":"true","agentapi.ccplant.io/session-id-hash":"abcd"}}');
`)
	require.NoError(t, err)

	store, err := NewPostgreSQLStore(ctx, schemaURL.String())
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()

	// Even without the legacy routing label, physical Task rows remain
	// inaccessible through the application store after schema upgrades.
	_, err = legacy.ExecContext(ctx, `INSERT INTO agentapi_tasks
 (namespace,key,version,value,updated_at,owner_scope,metadata)
 VALUES ('app','retired',1,convert_to('{"format":"agentapi-kv-envelope/v1"}','UTF8'),now(),'','{"format":"agentapi-kv-metadata/v1","labels":{}}')`)
	require.NoError(t, err)
	app := ForApplication(store)
	_, err = app.Get(ctx, KindConfigMap, "app", "retired")
	require.ErrorIs(t, err, ErrAccessDenied)
	require.ErrorIs(t, app.Delete(ctx, KindConfigMap, "app", "retired", 1), ErrAccessDenied)
	_, err = store.Get(ctx, KindConfigMap, "app", "retired")
	require.NoError(t, err)

	var independent bool
	require.NoError(t, legacy.QueryRowContext(ctx, `SELECT to_regclass('agentapi_records') IS NULL
AND EXISTS (SELECT FROM pg_class WHERE oid = to_regclass('agentapi_settings') AND relkind = 'r' AND NOT relispartition)`).Scan(&independent))
	require.True(t, independent)
	var leaseVersion int64
	require.NoError(t, legacy.QueryRowContext(ctx, `SELECT version FROM agentapi_github_broker_leases WHERE namespace = 'app' AND key = 'github-broker-example'`).Scan(&leaseVersion))
	require.Equal(t, int64(2), leaseVersion)
	template, err := store.Get(ctx, KindSecret, "app", "agentapi-context-template-workspace")
	require.NoError(t, err)
	require.Equal(t, int64(11), template.Version)
	require.Equal(t, "owner", template.OwnerScope)
	signingKey, err := store.Get(ctx, KindSecret, "app", "ccplant-api-signing-example")
	require.NoError(t, err)
	require.Equal(t, int64(13), signingKey.Version)
	require.Equal(t, "system", signingKey.OwnerScope)
	var moved bool
	require.NoError(t, legacy.QueryRowContext(ctx, `SELECT
EXISTS (SELECT FROM agentapi_encryption_keys WHERE key = 'ccplant-api-signing-example')
AND NOT EXISTS (SELECT FROM agentapi_secrets WHERE key = 'ccplant-api-signing-example')`).Scan(&moved))
	require.True(t, moved)
	require.NoError(t, legacy.QueryRowContext(ctx, `SELECT
EXISTS (SELECT FROM agentapi_session_context_templates WHERE key = 'agentapi-context-template-workspace')
AND NOT EXISTS (SELECT FROM agentapi_secrets WHERE key = 'agentapi-context-template-workspace')`).Scan(&moved))
	require.True(t, moved)

	// A revoked-session lookup must still work if the webhook table is unavailable.
	_, err = legacy.ExecContext(ctx, "ALTER TABLE agentapi_webhook_deliveries RENAME TO unavailable_webhook_deliveries")
	require.NoError(t, err)
	leases, err := store.List(ctx, Query{Kind: KindSecret, Namespace: "app",
		LabelSelector: githubBrokerLeaseLabel + "=true," + sessionIDHashLabel + "=abcd"})
	require.NoError(t, err)
	require.Len(t, leases, 1)
	require.Equal(t, "github-broker-example", leases[0].Key)

	selector := labels.SelectorFromSet(labels.Set{githubBrokerLeaseLabel: "true", sessionIDHashLabel: "abcd"})
	predicate, args, err := postgresListLabelFilter(githubBrokerLeaseTable, selector, "namespace = $1", []any{"app"})
	require.NoError(t, err)
	tx, err := legacy.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, "SET LOCAL enable_seqscan = off")
	require.NoError(t, err)
	var plan string
	require.NoError(t, tx.QueryRowContext(ctx, "EXPLAIN (COSTS OFF) SELECT key FROM "+githubBrokerLeaseTable+" WHERE "+predicate, args...).Scan(&plan))
	require.Contains(t, plan, brokerLeaseSessionIndex)
	require.NoError(t, tx.Rollback())
	_, err = legacy.ExecContext(ctx, "ALTER TABLE unavailable_webhook_deliveries RENAME TO agentapi_webhook_deliveries")
	require.NoError(t, err)

	record, err := store.Get(ctx, KindSecret, "app", "example")
	require.NoError(t, err)
	require.Equal(t, int64(7), record.Version)
	require.Equal(t, "owner", record.OwnerScope)

	record.Labels = map[string]string{"agentapi.proxy/credentials": "true"}
	_, err = store.Create(ctx, record)
	require.ErrorIs(t, err, ErrConflict)

	// A later failure in the batch must roll back a move between tables.
	_, err = store.ApplyAtomically(ctx, []Mutation{
		{Type: MutationUpdate, Record: record},
		{Type: MutationCreate, Record: record},
	})
	require.ErrorIs(t, err, ErrConflict)
	query := Query{Kind: KindSecret, Namespace: "app", LabelSelector: "agentapi.proxy/settings=true"}
	records, err := store.List(ctx, query)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, int64(7), records[0].Version)

	updated, err := store.Update(ctx, record)
	require.NoError(t, err)
	require.Equal(t, int64(8), updated.Version)
	records, err = store.List(ctx, query)
	require.NoError(t, err)
	require.Empty(t, records)
	var version int64
	require.NoError(t, legacy.QueryRowContext(ctx, `SELECT version FROM agentapi_credentials WHERE namespace = 'app' AND key = 'example'`).Scan(&version))
	require.Equal(t, updated.Version, version)

	require.ErrorIs(t, store.Delete(ctx, KindSecret, "app", "example", record.Version), ErrConflict)
	require.NoError(t, store.Delete(ctx, KindSecret, "app", "example", updated.Version))
	require.ErrorIs(t, store.Delete(ctx, KindSecret, "app", "example", updated.Version), ErrNotFound)
}
