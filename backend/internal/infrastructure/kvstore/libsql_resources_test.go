package kvstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/labels"
)

func TestLibSQLStoreRoutesResourcesToDedicatedTables(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "resources.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	created, err := store.Create(ctx, Record{
		Kind: KindSecret, Namespace: "ns", Key: "settings-alice",
		Labels: map[string]string{"agentapi.proxy/settings": "true"}, Value: []byte(`{"setting":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var dedicated, fallback int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_settings`).Scan(&dedicated); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_extension_records`).Scan(&fallback); err != nil {
		t.Fatal(err)
	}
	if dedicated != 1 || fallback != 0 {
		t.Fatalf("dedicated rows = %d, fallback rows = %d", dedicated, fallback)
	}
	columns, err := libSQLTableColumns(ctx, store.db, "agentapi_settings")
	if err != nil {
		t.Fatal(err)
	}
	if columns["kind"] {
		t.Fatal("dedicated resource table still contains redundant kind column")
	}
	got, err := store.Get(ctx, KindSecret, "ns", "settings-alice")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != created.Version || string(got.Value) != string(created.Value) {
		t.Fatalf("Get() = %#v, want %#v", got, created)
	}
	listed, err := store.List(ctx, Query{Kind: KindSecret, Namespace: "ns", LabelSelector: "agentapi.proxy/settings=true"})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Key != "settings-alice" {
		t.Fatalf("List() = %#v", listed)
	}
}

func TestLibSQLStoreKeepsShareSecretsSeparateFromLegacyConfigMaps(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "shares.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	const namespace, key = "ns", "agentapi-session-shares"
	records := []Record{
		{Kind: KindConfigMap, Namespace: namespace, Key: key,
			Labels: map[string]string{"agentapi.proxy/shares": "true"}, Value: []byte(`{"legacy":true}`)},
		{Kind: KindSecret, Namespace: namespace, Key: key,
			Labels: map[string]string{"agentapi.proxy/share-secret": "true"}, Value: []byte(`{"legacy":false}`)},
	}
	for _, record := range records {
		if _, err := store.Create(ctx, record); err != nil {
			t.Fatalf("create %s: %v", record.Kind, err)
		}
	}
	for _, want := range records {
		// Point reads must work on an API replica which has not written either share record.
		store.tableLocations.Delete(libSQLLocationKey(want.Kind, namespace, key))
		got, err := store.Get(ctx, want.Kind, namespace, key)
		if err != nil || string(got.Value) != string(want.Value) {
			t.Fatalf("read %s: got %s, err=%v", want.Kind, got.Value, err)
		}
	}
	var dedicated int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_share_secrets`).Scan(&dedicated); err != nil || dedicated != 1 {
		t.Fatalf("dedicated share secrets = %d, err=%v", dedicated, err)
	}
}

func TestLibSQLStoreRemovesKindFromExistingDedicatedTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-kind.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacyDDL := `(
kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL,
version INTEGER NOT NULL, value BLOB NOT NULL, updated_at TEXT NOT NULL,
owner_scope TEXT NOT NULL DEFAULT '',
metadata TEXT NOT NULL DEFAULT '{"format":"agentapi-kv-metadata/v1","labels":{}}' CHECK (json_valid(metadata)),
PRIMARY KEY (kind, namespace, key))`
	if _, err := db.Exec("CREATE TABLE agentapi_kv " + legacyDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE agentapi_webhooks " + legacyDDL); err != nil {
		t.Fatal(err)
	}
	metadata, err := marshalRecordMetadata(map[string]string{
		"agentapi.proxy/webhook":         "true",
		"agentapi.proxy/webhook-user-id": "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agentapi_webhooks
(kind, namespace, key, version, value, updated_at, metadata)
VALUES ('secret', 'ns', 'webhook', 4, '{}', '', ?)`, metadata); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := NewLibSQLStore(ctx, "file://"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	columns, err := libSQLTableColumns(ctx, store.db, "agentapi_webhooks")
	if err != nil {
		t.Fatal(err)
	}
	if columns["kind"] {
		t.Fatal("kind column was not removed")
	}
	var legacyExists bool
	if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM sqlite_master WHERE name = 'agentapi_kv' AND type = 'table')`).Scan(&legacyExists); err != nil || legacyExists {
		t.Fatalf("legacy table exists = %v, error = %v", legacyExists, err)
	}
	got, err := store.Get(ctx, KindSecret, "ns", "webhook")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 4 || got.Labels["agentapi.proxy/webhook-user-id"] != "alice" {
		t.Fatalf("migrated record = %#v", got)
	}
	if _, err := store.Get(ctx, KindConfigMap, "ns", "webhook"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get with wrong kind error = %v, want ErrNotFound", err)
	}
}

func TestLibSQLStoreMaterializesIndexedQueryColumns(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "columns.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	recordLabels := map[string]string{
		"agentapi.proxy/session-route":                     "true",
		"agentapi.proxy/session-route-user-id":             "alice",
		"agentapi.proxy/session-route-team-id-hash":        "team-hash",
		"agentapi.proxy/session-route-scope":               "team",
		"agentapi.proxy/session-route-tag-slack_channel":   "C123",
		"agentapi.proxy/session-route-tag-slack_thread_ts": "123.456",
	}
	if _, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: "route", Labels: recordLabels, Value: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	var principalID, creatorID, scope, channel, thread string
	if err := store.db.QueryRowContext(ctx, `SELECT principal_id, creator_id, resource_scope,
slack_channel, slack_thread_ts FROM agentapi_session_routes WHERE key = 'route'`).
		Scan(&principalID, &creatorID, &scope, &channel, &thread); err != nil {
		t.Fatal(err)
	}
	if principalID != "team-hash" || creatorID != "alice" || scope != "team" || channel != "C123" || thread != "123.456" {
		t.Fatalf("query columns = %q, %q, %q, %q, %q", principalID, creatorID, scope, channel, thread)
	}

	selector, err := labels.Parse("agentapi.proxy/session-route-user-id=alice,agentapi.proxy/session-route-scope=team")
	if err != nil {
		t.Fatal(err)
	}
	statement, _ := libSQLListQuery("agentapi_session_routes", Query{Kind: KindSecret, Namespace: "ns"}, selector)
	if strings.Contains(statement, "json_extract") || !strings.Contains(statement, "creator_id IN") || !strings.Contains(statement, "resource_scope IN") {
		t.Fatalf("query does not use materialized columns: %s", statement)
	}

	var indexCount int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index'
AND name IN ('agentapi_session_routes_principal_id_lookup', 'agentapi_session_routes_creator_id_lookup',
'agentapi_session_routes_resource_scope_lookup', 'agentapi_session_routes_slack_channel_lookup',
'agentapi_session_routes_slack_thread_ts_lookup')`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if indexCount != 5 {
		t.Fatalf("route query indexes = %d, want 5", indexCount)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index'
AND name = 'agentapi_settings_principal_id_lookup'`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if indexCount != 0 {
		t.Fatal("created an unused settings principal index")
	}
}

func TestLibSQLStoreBackfillsQueryColumnsFromLegacySchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-columns.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE agentapi_kv (
kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL,
version INTEGER NOT NULL, value BLOB NOT NULL, updated_at TEXT NOT NULL,
owner_scope TEXT NOT NULL DEFAULT '', metadata TEXT NOT NULL,
PRIMARY KEY (kind, namespace, key))`); err != nil {
		t.Fatal(err)
	}
	metadata, err := marshalRecordMetadata(map[string]string{
		"agentapi.proxy/api-token":       "true",
		"agentapi.proxy/api-token-scope": "user",
		"agentapi.proxy/api-token-owner": "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agentapi_kv
(kind, namespace, key, version, value, updated_at, metadata) VALUES ('secret', 'ns', 'token', 1, '{}', '', ?)`, metadata); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := NewLibSQLStore(ctx, "file://"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var owner, scope string
	if err := store.db.QueryRowContext(ctx, `SELECT principal_id, resource_scope
FROM agentapi_api_tokens WHERE key = 'token'`).Scan(&owner, &scope); err != nil {
		t.Fatal(err)
	}
	if owner != "alice" || scope != "user" {
		t.Fatalf("backfilled owner/scope = %q/%q", owner, scope)
	}
}

func TestLibSQLTablesForSessionRunnerSelectorUsesDedicatedTable(t *testing.T) {
	selector, err := labels.Parse("agentapi.proxy/session-runner-resource=allocation")
	if err != nil {
		t.Fatal(err)
	}
	table := resourceTableForList(Query{Kind: KindSecret}, selector)
	if table != "agentapi_session_allocations" {
		t.Fatalf("table = %q, want agentapi_session_allocations", table)
	}
}

func TestLibSQLTablesForSessionScopedSecretSelectors(t *testing.T) {
	for selectorText, want := range map[string]string{
		"agentapi.ccplant.io/github-broker-lease=true,agentapi.ccplant.io/session-id-hash=fixture": "agentapi_github_broker_leases",
		"agentapi.proxy/one-time-secret=true,agentapi.proxy/session-hash=fixture":                  "agentapi_one_time_secrets",
	} {
		selector, err := labels.Parse(selectorText)
		if err != nil {
			t.Fatal(err)
		}
		table := resourceTableForList(Query{Kind: KindSecret}, selector)
		if table != want {
			t.Errorf("table for %q = %q, want %q", selectorText, table, want)
		}
	}
}

func TestLibSQLSessionRunnerTableForKey(t *testing.T) {
	tests := map[string]string{
		"agentapi-session-manager-abcd":          "agentapi_session_managers",
		"agentapi-session-runner-abcd":           "agentapi_session_runners",
		"agentapi-session-allocation-pool-abcd":  "agentapi_session_allocations",
		"agentapi-session-configuration-default": "agentapi_session_configurations",
	}
	for key, want := range tests {
		got, ok := libSQLSessionRunnerTableForKey(KindSecret, key)
		if !ok || got != want {
			t.Errorf("table for %q = %q, %v; want %q, true", key, got, ok, want)
		}
	}
	if _, ok := libSQLSessionRunnerTableForKey(KindConfigMap, "agentapi-session-runner-abcd"); ok {
		t.Fatal("config map key unexpectedly routed to runner table")
	}
}

func TestLibSQLTableLocationIsCached(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "location.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: "agentapi-session-runner-id", Labels: map[string]string{
		"agentapi.proxy/session-runner-resource": "runner",
	}, Value: []byte("value")})
	if err != nil {
		t.Fatal(err)
	}
	locationKey := libSQLLocationKey(record.Kind, record.Namespace, record.Key)
	if table, ok := store.tableLocations.Load(locationKey); !ok || table != "agentapi_session_runners" {
		t.Fatalf("cached table = %v, %v", table, ok)
	}
	if err := store.Delete(ctx, record.Kind, record.Namespace, record.Key, record.Version); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.tableLocations.Load(locationKey); ok {
		t.Fatal("deleted record retained its table location")
	}
}

func TestLibSQLDedicatedListWarmsTableLocationCache(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "list-location.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: "agentapi-session-allocation-pool-id", Labels: map[string]string{
		"agentapi.proxy/session-runner-resource": "allocation",
	}, Value: []byte("value")})
	if err != nil {
		t.Fatal(err)
	}
	locationKey := libSQLLocationKey(record.Kind, record.Namespace, record.Key)
	store.tableLocations.Delete(locationKey)
	if _, err := store.List(ctx, Query{Kind: KindSecret, Namespace: "ns", KeyPrefix: "agentapi-session-allocation-pool-", LabelSelector: "agentapi.proxy/session-runner-resource=allocation"}); err != nil {
		t.Fatal(err)
	}
	if table, ok := store.tableLocations.Load(locationKey); !ok || table != "agentapi_session_allocations" {
		t.Fatalf("cached table = %v, %v", table, ok)
	}
}

func TestLibSQLColdGetLocatesSessionRunnerAndCachesTable(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "cold-get.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: "agentapi-session-runner-cold", Labels: map[string]string{
		"agentapi.proxy/session-runner-resource": "runner",
	}, Value: []byte("value")})
	if err != nil {
		t.Fatal(err)
	}
	locationKey := libSQLLocationKey(record.Kind, record.Namespace, record.Key)
	store.tableLocations.Delete(locationKey)
	got, err := store.Get(ctx, record.Kind, record.Namespace, record.Key)
	if err != nil || string(got.Value) != "value" {
		t.Fatalf("Get() = %#v, %v", got, err)
	}
	if table, ok := store.tableLocations.Load(locationKey); !ok || table != "agentapi_session_runners" {
		t.Fatalf("cached table = %v, %v", table, ok)
	}
}

func TestLibSQLSessionRunnerCreateReliesOnInsertConflict(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "create-conflict.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record := Record{Kind: KindSecret, Namespace: "ns", Key: "agentapi-session-runner-duplicate", Labels: map[string]string{
		"agentapi.proxy/session-runner-resource": "runner",
	}, Value: []byte("value")}
	if _, err := store.Create(ctx, record); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, record); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate Create() error = %v, want ErrConflict", err)
	}
}

func TestLibSQLListKeepsSortedContractWithoutSQLOrderBy(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "list-sort.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for _, key := range []string{"runner-c", "runner-a", "runner-b"} {
		if _, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: key, Labels: map[string]string{"test": "sort"}, Value: []byte(key)}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := store.List(ctx, Query{Kind: KindSecret, Namespace: "ns", LabelSelector: "test=sort"})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"runner-a", "runner-b", "runner-c"} {
		if items[i].Key != want {
			t.Fatalf("items[%d].Key = %q, want %q", i, items[i].Key, want)
		}
	}
}

func TestLibSQLColdSessionRunnerUpdateRoutesFromKeyAndLabels(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "cold-update.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: "agentapi-session-runner-update", Labels: map[string]string{
		"agentapi.proxy/session-runner-resource": "runner",
	}, Value: []byte("before")})
	if err != nil {
		t.Fatal(err)
	}
	store.tableLocations.Delete(libSQLLocationKey(record.Kind, record.Namespace, record.Key))
	record.Value = []byte("after")
	updated, err := store.Update(ctx, record)
	if err != nil || updated.Version != 2 {
		t.Fatalf("Update() = %#v, %v", updated, err)
	}
	got, err := store.Get(ctx, record.Kind, record.Namespace, record.Key)
	if err != nil || string(got.Value) != "after" {
		t.Fatalf("Get() = %#v, %v", got, err)
	}
}

func TestLibSQLColdSessionRunnerDeleteRoutesFromKey(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "cold-delete.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: "agentapi-session-allocation-pool-delete", Labels: map[string]string{
		"agentapi.proxy/session-runner-resource": "allocation",
	}, Value: []byte("value")})
	if err != nil {
		t.Fatal(err)
	}
	store.tableLocations.Delete(libSQLLocationKey(record.Kind, record.Namespace, record.Key))
	if err := store.Delete(ctx, record.Kind, record.Namespace, record.Key, record.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, record.Kind, record.Namespace, record.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() after Delete error = %v, want ErrNotFound", err)
	}
}

func TestLibSQLListQueryUsesKeyPrefixRange(t *testing.T) {
	selector := labels.Everything()
	statement, args := libSQLListQuery(libSQLFallbackTable, Query{
		Kind: KindSecret, Namespace: "ns", KeyPrefix: "agentapi-session-runner-allocation-",
	}, selector)
	if strings.Contains(statement, "substr(key") || !strings.Contains(statement, "key >= ? AND key < ?") {
		t.Fatalf("query does not use key range: %s", statement)
	}
	if got, want := args[len(args)-2], "agentapi-session-runner-allocation-"; got != want {
		t.Fatalf("lower bound = %v, want %v", got, want)
	}
	if got, want := args[len(args)-1], "agentapi-session-runner-allocation."; got != want {
		t.Fatalf("upper bound = %v, want %v", got, want)
	}
}

func TestLibSQLSessionRunnerResourcesUseDedicatedIndexedTable(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "runner.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	labels := map[string]string{
		"agentapi.proxy/session-runner-resource":  "allocation",
		"agentapi.proxy/session-runner-pool-hash": "pool-hash",
		"agentapi.proxy/session-runner-status":    "pending",
		"agentapi.proxy/session-runner-dind":      "false",
	}
	if _, err := store.Create(ctx, Record{Kind: KindSecret, Namespace: "ns", Key: "allocation", Labels: labels, Value: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	var pool, status, dind string
	if err := store.db.QueryRowContext(ctx, `SELECT runner_pool, runner_status, runner_dind
FROM agentapi_session_allocations WHERE key = 'allocation'`).Scan(&pool, &status, &dind); err != nil {
		t.Fatal(err)
	}
	if pool != "pool-hash" || status != "pending" || dind != "false" {
		t.Fatalf("query columns = %q/%q/%q", pool, status, dind)
	}
}

func TestLibSQLStoreMigratesClassifiedFallbackRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "migration.db")
	store, err := NewLibSQLStore(ctx, "file://"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := marshalRecordMetadata(map[string]string{"agentapi.proxy/webhook": "true", "agentapi.proxy/webhook-user-id": "legacy-user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO agentapi_extension_records
(kind, namespace, key, version, value, updated_at, owner_scope, metadata, creator_id)
VALUES (?, ?, ?, 3, ?, '', '', ?, 'legacy-user')`, KindSecret, "ns", "legacy-webhook", []byte(`{"legacy":true}`), metadata); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = NewLibSQLStore(ctx, "file://"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var dedicated, fallback int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_webhooks`).Scan(&dedicated); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_extension_records`).Scan(&fallback); err != nil {
		t.Fatal(err)
	}
	if dedicated != 1 || fallback != 0 {
		t.Fatalf("dedicated rows = %d, fallback rows = %d", dedicated, fallback)
	}
	got, err := store.Get(ctx, KindSecret, "ns", "legacy-webhook")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 3 {
		t.Fatalf("Version = %d, want 3", got.Version)
	}
	gotList, err := store.List(ctx, Query{
		Kind: KindSecret, Namespace: "ns",
		LabelSelector: "agentapi.proxy/webhook=true,agentapi.proxy/webhook-user-id=legacy-user",
	})
	if err != nil || len(gotList) != 1 || gotList[0].Key != got.Key {
		t.Fatalf("List with migrated query column = %#v, %v", gotList, err)
	}
}

func TestLibSQLBrokerLeaseReadsOnlyItsTable(t *testing.T) {
	ctx := context.Background()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "broker.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	lease := Record{Kind: KindSecret, Namespace: "ns", Key: "github-broker-test",
		Labels: map[string]string{
			"agentapi.ccplant.io/github-broker-lease": "true",
			"agentapi.ccplant.io/session-id-hash":     "fixture",
		}, Value: []byte("fixture")}
	if _, err := store.Create(ctx, lease); err != nil {
		t.Fatal(err)
	}
	store.tableLocations.Delete(libSQLLocationKey(lease.Kind, lease.Namespace, lease.Key))
	if _, err := store.db.ExecContext(ctx, "DROP TABLE "+auditTable); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, lease.Kind, lease.Namespace, lease.Key)
	if err != nil || got.Key != lease.Key {
		t.Fatalf("Get() = %q, %v", got.Key, err)
	}
	query := Query{Kind: lease.Kind, Namespace: lease.Namespace,
		LabelSelector: githubBrokerLeaseLabel + "=true," + sessionIDHashLabel + "=fixture"}
	records, err := store.List(ctx, query)
	if err != nil || len(records) != 1 || records[0].Key != lease.Key {
		t.Fatalf("List() = %#v, %v", records, err)
	}
	selector, err := labels.Parse(query.LabelSelector)
	if err != nil {
		t.Fatal(err)
	}
	statement, args := libSQLListQuery(resourceTableForList(query, selector), query, selector)
	var id, parent, unused int
	var plan string
	if err := store.db.QueryRowContext(ctx, "EXPLAIN QUERY PLAN "+statement, args...).Scan(&id, &parent, &unused, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, brokerLeaseSessionIndex) || !strings.Contains(plan, "<expr>=?") {
		t.Fatalf("expected an indexed namespace and session hash lookup, got %q", plan)
	}
}

func TestLibSQLReplicationLockRejectsStaleVersion(t *testing.T) {
	ctx := t.Context()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "locks.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	target := Record{Kind: KindSecret, Namespace: "ns", Key: "target"}
	old, owner, err := acquireRecordLock(ctx, store, target)
	if err != nil {
		t.Fatal(err)
	}
	releaseRecordLock(ctx, store, old, owner)
	current, _, err := acquireRecordLock(ctx, store, target)
	if err != nil {
		t.Fatal(err)
	}
	if old.Version <= 1 || current.Version <= 1 || old.Version == current.Version {
		t.Fatalf("lock versions: old=%d, current=%d", old.Version, current.Version)
	}
	if err := store.Delete(ctx, old.Kind, old.Namespace, old.Key, old.Version); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale lock version deleted the new acquisition: %v", err)
	}
}

func TestLibSQLSeparatesSlackPostingFromOutbox(t *testing.T) {
	ctx := t.Context()
	store, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "slack.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const key = "slack-posting-delivery-dry-run"
	if _, err := store.Create(ctx, Record{
		Kind: KindConfigMap, Namespace: "test", Key: key,
		Labels: map[string]string{"agentapi.proxy/slack-posting-delivery": "true"},
		Value:  []byte(`{"status":"dry_run"}`),
	}); err != nil {
		t.Fatal(err)
	}
	store.tableLocations.Delete(libSQLLocationKey(KindConfigMap, "test", key))
	record, err := store.Get(ctx, KindConfigMap, "test", key)
	if err != nil || string(record.Value) != `{"status":"dry_run"}` {
		t.Fatalf("read dedicated table record: %s, %v", record.Value, err)
	}
	var deliveries, outbox int
	if err := store.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM agentapi_slack_posting_deliveries),
		(SELECT COUNT(*) FROM agentapi_deliveries)`).Scan(&deliveries, &outbox); err != nil {
		t.Fatal(err)
	}
	if deliveries != 1 || outbox != 0 {
		t.Fatalf("Slack broker deliveries = %d, outbox = %d", deliveries, outbox)
	}
}

func TestLibSQLMigratesContextTemplatesFromExtensionRecords(t *testing.T) {
	ctx := t.Context()
	url := "file://" + filepath.Join(t.TempDir(), "templates.db")
	store, err := NewLibSQLStore(ctx, url, "")
	if err != nil {
		t.Fatal(err)
	}
	record := Record{
		Kind: KindSecret, Namespace: "ns", Key: contextTemplateKeyPrefix + "workspace",
		Labels: map[string]string{contextTemplateLabel: "true"}, Value: []byte(`{"id":"workspace"}`),
		OwnerScope: "owner",
	}
	created, err := store.Create(ctx, record)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	// Reproduce a database written by the previous release.
	_, err = store.db.ExecContext(ctx, `
INSERT INTO agentapi_extension_records (kind, namespace, key, version, value, updated_at, owner_scope, metadata)
SELECT 'secret', namespace, key, version, value, updated_at, owner_scope, metadata
FROM agentapi_session_context_templates;
DELETE FROM agentapi_session_context_templates;`)
	closeErr := store.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}

	store, err = NewLibSQLStore(ctx, url, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var dedicated, fallback int
	err = store.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM agentapi_session_context_templates),
		(SELECT COUNT(*) FROM agentapi_extension_records)`).Scan(&dedicated, &fallback)
	if err != nil || dedicated != 1 || fallback != 0 {
		t.Fatalf("dedicated = %d, fallback = %d, err = %v", dedicated, fallback, err)
	}
	got, err := store.Get(ctx, record.Kind, record.Namespace, record.Key)
	if err != nil || got.Version != created.Version || got.OwnerScope != created.OwnerScope || string(got.Value) != string(record.Value) {
		t.Fatalf("migrated template = %#v, err = %v", got, err)
	}
}

func TestWorkspaceRecreationRejectsStaleVersion(t *testing.T) {
	store, err := NewLibSQLStore(t.Context(), "file://"+filepath.Join(t.TempDir(), "workspace.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record := Record{Kind: KindSecret, Namespace: "ns", Key: contextTemplateKeyPrefix + "same-id", Value: []byte("snapshot")}
	original, err := store.Create(t.Context(), record)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(t.Context(), record.Kind, record.Namespace, record.Key, original.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(t.Context(), record.Kind, record.Namespace, record.Key, original.Version); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete with original workspace version = %v, want conflict", err)
	}
	if _, err := store.Update(t.Context(), original); !errors.Is(err, ErrConflict) {
		t.Fatalf("update with original workspace version = %v, want conflict", err)
	}
}

func TestTeamAddonMigrationPreservesGenerationAndOwner(t *testing.T) {
	ctx := t.Context()
	dsn := "file://" + filepath.Join(t.TempDir(), "addons.db")
	store, err := NewLibSQLStore(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := marshalRecordMetadata(map[string]string{"agentapi.proxy/team-addon": "true"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO agentapi_extension_records
(kind, namespace, key, version, value, updated_at, owner_scope, metadata, creator_id)
VALUES (?, 'ns', 'agentapi-team-addon-test', 17, ?, '', 'team:fixture', ?, 'fixture')`, KindConfigMap, []byte("opaque"), metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewLibSQLStore(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var count int
	err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_team_addons
 WHERE namespace='ns' AND key='agentapi-team-addon-test' AND version=17 AND owner_scope='team:fixture'
 AND NOT EXISTS (SELECT 1 FROM agentapi_extension_records WHERE key='agentapi-team-addon-test')`).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("migrated rows %d, err %v", count, err)
	}
}

func TestLibSQLAllocationTablesFenceRecreation(t *testing.T) {
	ctx := context.Background()
	s, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "allocations.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, tc := range []struct{ table, key, label, value string }{
		{"agentapi_session_allocations", "agentapi-session-allocation-pool-a", "session-runner-resource", "allocation"},
		{"agentapi_session_allocation_requests", "agentapi-session-allocation-a", "session-allocation", "true"},
		{"agentapi_provision_requests", "agentapi-provision-request-a", "provision-request", "true"},
	} {
		r := Record{Kind: KindSecret, Namespace: "ns", Key: tc.key, Labels: map[string]string{"agentapi.proxy/" + tc.label: tc.value}, Value: []byte(`{}`)}
		if libSQLTableForRecord(r) != tc.table {
			t.Fatalf("wrong table for %s", tc.key)
		}
		old, err := s.Create(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, r.Kind, r.Namespace, r.Key, old.Version); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, r.Kind, r.Namespace, r.Key, old.Version); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale delete %s: %v", tc.key, err)
		}
	}
}

func TestLibSQLReacquireLockAfterAnotherStoreReleasesIt(t *testing.T) {
	ctx := t.Context()
	url := "file://" + filepath.Join(t.TempDir(), "locks.db")
	holder, err := NewLibSQLStore(ctx, url, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	waiter, err := NewLibSQLStore(ctx, url, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiter.Close() }()

	target := Record{Kind: KindSecret, Namespace: "ns", Key: "runner-pool"}
	lock, owner, err := acquireRecordLock(ctx, holder, target)
	if err != nil {
		t.Fatal(err)
	}
	// The waiter caches the lock location while the holder still owns it.
	if _, err := waiter.Get(ctx, lock.Kind, lock.Namespace, lock.Key); err != nil {
		t.Fatal(err)
	}
	releaseRecordLock(ctx, holder, lock, owner)
	if _, err := waiter.Get(ctx, lock.Kind, lock.Namespace, lock.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after release = %v, want ErrNotFound", err)
	}

	timeout, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	current, newOwner, err := acquireRecordLock(timeout, waiter, target)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseRecordLock(ctx, waiter, current, newOwner)
	if err := holder.Delete(ctx, lock.Kind, lock.Namespace, lock.Key, lock.Version); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale delete = %v, want ErrConflict", err)
	}
}
