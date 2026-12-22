package kvstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
)

// libSQLResourceTable is a physical persistence boundary. Repositories keep
// using the Kubernetes compatibility API, while libSQL stores each application
// resource independently instead of mixing every document in agentapi_kv.
type libSQLResourceTable struct {
	name, labelKey, labelValue, keyPrefix string
	alternateLabelValue                   string
	kind                                  Kind
	indexColumns                          []string
}

var libSQLQueryColumns = []string{
	"principal_id", "creator_id", "resource_scope",
	"slack_channel", "slack_thread_ts", "runner_pool", "runner_manager", "runner_status", "runner_dind",
}

var libSQLLabelColumns = map[string]string{
	"agentapi.proxy/user-id":                           "creator_id",
	"agentapi.proxy/session-profile-user-id":           "creator_id",
	"agentapi.proxy/session-route-user-id":             "creator_id",
	"agentapi.proxy/slackbot-user-id":                  "creator_id",
	"agentapi.proxy/webhook-user-id":                   "creator_id",
	"agentapi.proxy/schedule-user-id":                  "creator_id",
	"agentapi.proxy/team-id":                           "principal_id",
	"agentapi.proxy/session-profile-team-id-hash":      "principal_id",
	"agentapi.proxy/session-route-team-id-hash":        "principal_id",
	"agentapi.proxy/slackbot-team-id-hash":             "principal_id",
	"agentapi.proxy/webhook-team-id-hash":              "principal_id",
	"agentapi.proxy/team-hash":                         "principal_id",
	"agentapi.proxy/schedule-team-id":                  "principal_id",
	"agentapi.proxy/storage-team-hash":                 "principal_id",
	"agentapi.proxy/api-token-owner":                   "principal_id",
	"agentapi.proxy/owner-hash":                        "creator_id",
	"agentapi.proxy/api-token-scope":                   "resource_scope",
	"agentapi.proxy/scope":                             "resource_scope",
	"agentapi.proxy/session-profile-scope":             "resource_scope",
	"agentapi.proxy/session-route-scope":               "resource_scope",
	"agentapi.proxy/slackbot-scope":                    "resource_scope",
	"agentapi.proxy/webhook-scope":                     "resource_scope",
	"agentapi.proxy/schedule-scope":                    "resource_scope",
	"agentapi.proxy/session-route-tag-slack_channel":   "slack_channel",
	"agentapi.proxy/session-route-tag-slack_thread_ts": "slack_thread_ts",
	"agentapi.proxy/session-runner-pool-hash":          "runner_pool",
	"agentapi.proxy/session-runner-manager-hash":       "runner_manager",
	"agentapi.proxy/session-runner-status":             "runner_status",
	"agentapi.proxy/session-runner-dind":               "runner_dind",
}

var libSQLResourceTables = []libSQLResourceTable{
	{name: auditTable, kind: KindSecret, keyPrefix: AuditKeyPrefix},
	{name: "agentapi_settings", kind: KindSecret, labelKey: "agentapi.proxy/settings", labelValue: "true"},
	{name: "agentapi_credentials", kind: KindSecret, labelKey: "agentapi.proxy/credentials", labelValue: "true"},
	{name: "agentapi_shares", kind: KindConfigMap, labelKey: "agentapi.proxy/shares", labelValue: "true"},
	{name: "agentapi_share_secrets", kind: KindSecret, labelKey: "agentapi.proxy/share-secret", labelValue: "true"},
	{name: "agentapi_team_configs", kind: KindSecret, labelKey: "agentapi.proxy/team-config", labelValue: "true", indexColumns: []string{"principal_id"}},
	{name: "agentapi_team_memberships", kind: KindSecret, labelKey: "agentapi.proxy/team-membership", labelValue: "true", indexColumns: []string{"principal_id"}},
	{name: "agentapi_personal_api_keys", kind: KindSecret, labelKey: "agentapi.proxy/personal-api-key", labelValue: "true", indexColumns: []string{"principal_id"}},
	{name: "agentapi_api_tokens", kind: KindSecret, labelKey: "agentapi.proxy/api-token", labelValue: "true", indexColumns: []string{"principal_id", "resource_scope"}},
	{name: "agentapi_local_users", kind: KindSecret, labelKey: "agentapi.proxy/local-user", labelValue: "true"},
	{name: "agentapi_sandbox_policies", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "sandbox-policy", indexColumns: []string{"principal_id", "creator_id", "resource_scope"}},
	{name: "agentapi_storages", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "storage", indexColumns: []string{"principal_id", "creator_id", "resource_scope"}},
	{name: "agentapi_sandbox_domains", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "sandbox-domains"},
	{name: "agentapi_session_routes", kind: KindSecret, labelKey: "agentapi.proxy/session-route", labelValue: "true", indexColumns: []string{"principal_id", "creator_id", "resource_scope", "slack_channel", "slack_thread_ts"}},
	{name: "agentapi_user_files", kind: KindSecret, labelKey: "agentapi.proxy/user-files", labelValue: "true"},
	{name: "agentapi_session_profiles", kind: KindSecret, labelKey: "agentapi.proxy/session-profile", labelValue: "true", indexColumns: []string{"principal_id", "creator_id", "resource_scope"}},
	{name: "agentapi_slackbots", kind: KindSecret, labelKey: "agentapi.proxy/slackbot", labelValue: "true", indexColumns: []string{"principal_id", "creator_id", "resource_scope"}},
	{name: "agentapi_webhooks", kind: KindSecret, labelKey: "agentapi.proxy/webhook", labelValue: "true", indexColumns: []string{"principal_id", "creator_id", "resource_scope"}},
	{name: "agentapi_webhook_deliveries", kind: KindSecret, labelKey: "agentapi.proxy/webhook-delivery", labelValue: "true"},
	{name: "agentapi_user_team_mappings", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "user-team-mapping"},
	{name: "agentapi_codex_auth_attempts", kind: KindSecret, labelKey: "agentapi.proxy/codex-device-auth-attempt", labelValue: "true"},
	{name: "agentapi_codex_auth_locks", kind: KindSecret, labelKey: "agentapi.proxy/codex-device-auth-attempt", labelValue: "lock"},
	{name: "agentapi_schedules", kind: KindSecret, labelKey: "agentapi.proxy/schedule", labelValue: "true", indexColumns: []string{"principal_id", "creator_id", "resource_scope"}},
	{name: "agentapi_system_settings", kind: KindSecret, keyPrefix: "agentapi-admin-system-settings-"},
	{name: "agentapi_session_managers", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "manager"},
	{name: "agentapi_session_logical_pools", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "logical-pool", indexColumns: []string{"runner_pool"}},
	{name: "agentapi_session_pool_suppliers", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "pool-supplier", indexColumns: []string{"runner_pool"}},
	{name: "agentapi_session_pool_bindings", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "binding", indexColumns: []string{"runner_pool"}},
	{name: "agentapi_session_runners", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "runner", indexColumns: []string{"runner_pool", "runner_manager", "runner_status", "runner_dind"}},
	{name: "agentapi_session_allocations", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "allocation", indexColumns: []string{"runner_pool", "runner_manager", "runner_status", "runner_dind"}},
	{name: "agentapi_session_configurations", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "configuration"},
	{name: "agentapi_session_allocation_settings", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "allocation-settings"},
	{name: "agentapi_session_ttl_deletions", kind: KindConfigMap, labelKey: "agentapi.proxy/session-ttl-deletion", labelValue: "true", alternateLabelValue: "v2"},
	{name: "agentapi_esm_frames", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-frame"},
	{name: "agentapi_esm_request_owners", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-request-owner"},
	{name: "agentapi_esm_commands", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-command"},
	{name: "agentapi_esm_connections", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-connection"},
	{name: "agentapi_esm_command_acks", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-command-ack"},
	{name: "agentapi_deliveries", kind: KindConfigMap, labelKey: "agentapi.proxy/delivery", labelValue: "true"},
	{name: "agentapi_delivery_events", kind: KindConfigMap, labelKey: "agentapi.proxy/delivery-event", labelValue: "true"},
}

const libSQLFallbackTable = "agentapi_kv"

func libSQLResourceTableNamed(name string) (libSQLResourceTable, bool) {
	for _, resource := range libSQLResourceTables {
		if resource.name == name {
			return resource, true
		}
	}
	return libSQLResourceTable{}, false
}

func libSQLSessionRunnerTableForKey(kind Kind, key string) (string, bool) {
	if kind != KindSecret {
		return "", false
	}
	prefixes := []struct {
		prefix string
		table  string
	}{
		{"agentapi-session-manager-", "agentapi_session_managers"},
		{"agentapi-session-logical-pool-", "agentapi_session_logical_pools"},
		{"agentapi-session-pool-supplier-", "agentapi_session_pool_suppliers"},
		{"agentapi-session-pool-binding-", "agentapi_session_pool_bindings"},
		{"agentapi-session-runner-", "agentapi_session_runners"},
		{"agentapi-session-allocation-pool-", "agentapi_session_allocations"},
		{"agentapi-session-allocation-settings-", "agentapi_session_allocation_settings"},
		{"agentapi-session-configuration-", "agentapi_session_configurations"},
	}
	for _, candidate := range prefixes {
		if strings.HasPrefix(key, candidate.prefix) {
			return candidate.table, true
		}
	}
	return "", false
}

func allLibSQLDataTables() []string {
	tables := make([]string, 0, len(libSQLResourceTables)+1)
	for _, resource := range libSQLResourceTables {
		tables = append(tables, resource.name)
	}
	return append(tables, libSQLFallbackTable)
}

func libSQLTablesForSelector(selector labels.Selector) []string {
	requirements, selectable := selector.Requirements()
	if !selectable {
		return allLibSQLDataTables()
	}
	for _, requirement := range requirements {
		if requirement.Operator() != selection.Equals && requirement.Operator() != selection.DoubleEquals && requirement.Operator() != selection.In {
			continue
		}
		values := requirement.Values()
		for _, resource := range libSQLResourceTables {
			if resource.labelKey != requirement.Key() {
				continue
			}
			allowed := []string{resource.labelValue}
			if resource.alternateLabelValue != "" {
				allowed = append(allowed, resource.alternateLabelValue)
			}
			if len(values) > 0 && len(values.Clone().Delete(allowed...)) == 0 {
				return []string{resource.name}
			}
		}
	}
	return allLibSQLDataTables()
}

func libSQLTableForRecord(record Record) string {
	for _, resource := range libSQLResourceTables {
		if resource.kind != record.Kind {
			continue
		}
		value := record.Labels[resource.labelKey]
		if resource.labelKey != "" && (value == resource.labelValue ||
			resource.alternateLabelValue != "" && value == resource.alternateLabelValue) {
			return resource.name
		}
		if resource.keyPrefix != "" && strings.HasPrefix(record.Key, resource.keyPrefix) {
			return resource.name
		}
	}
	return libSQLFallbackTable
}

func ensureLibSQLResourceTables(ctx context.Context, db *sql.DB) error {
	for _, table := range allLibSQLDataTables() {
		statement := libSQLDataTableDDL(table, true)
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize libSQL resource table %s: %w", table, err)
		}
		if table != libSQLFallbackTable {
			if err := migrateLibSQLDedicatedTableKind(ctx, db, table); err != nil {
				return err
			}
		}
		if err := ensureLibSQLQueryColumns(ctx, db, table); err != nil {
			return err
		}
		columns := []string{"owner_scope"}
		for _, resource := range libSQLResourceTables {
			if resource.name == table {
				columns = append(columns, resource.indexColumns...)
				break
			}
		}
		if table == libSQLFallbackTable {
			columns = append(columns, libSQLQueryColumns...)
		}
		for _, column := range columns {
			index := table + "_" + column + "_lookup"
			trailingColumns := "namespace"
			if table == libSQLFallbackTable {
				trailingColumns = "kind, namespace"
			} else if column == "runner_pool" {
				// Runner lookups combine pool with a resource key prefix. Keep
				// both constraints and ordering in one index lookup.
				trailingColumns = "namespace, key"
			}
			// IF NOT EXISTS cannot evolve the older two-column pool index.
			if column == "runner_pool" {
				if _, err := db.ExecContext(ctx, fmt.Sprintf(`DROP INDEX IF EXISTS %s`, index)); err != nil {
					return fmt.Errorf("replace libSQL resource index %s: %w", index, err)
				}
			}
			if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s (%s, %s)`, index, table, column, trailingColumns)); err != nil {
				return fmt.Errorf("initialize libSQL resource index %s: %w", index, err)
			}
		}
	}
	if err := migrateLibSQLResourceTables(ctx, db); err != nil {
		return err
	}
	if err := backfillLibSQLQueryColumns(ctx, db); err != nil {
		return err
	}
	return backfillLibSQLSessionRunnerQueryColumns(ctx, db)
}

func libSQLDataTableDDL(table string, ifNotExists bool) string {
	prefix := "CREATE TABLE "
	if ifNotExists {
		prefix += "IF NOT EXISTS "
	}
	kindColumn := ""
	primaryKey := "namespace, key"
	if table == libSQLFallbackTable {
		kindColumn = "kind TEXT NOT NULL, "
		primaryKey = "kind, namespace, key"
	}
	return fmt.Sprintf(`%s%s (
%snamespace TEXT NOT NULL, key TEXT NOT NULL,
version INTEGER NOT NULL, value BLOB NOT NULL, updated_at TEXT NOT NULL,
owner_scope TEXT NOT NULL DEFAULT '',
principal_id TEXT NOT NULL DEFAULT '', creator_id TEXT NOT NULL DEFAULT '',
resource_scope TEXT NOT NULL DEFAULT '',
slack_channel TEXT NOT NULL DEFAULT '', slack_thread_ts TEXT NOT NULL DEFAULT '',
runner_pool TEXT NOT NULL DEFAULT '', runner_manager TEXT NOT NULL DEFAULT '', runner_status TEXT NOT NULL DEFAULT '',
runner_dind TEXT NOT NULL DEFAULT '',
metadata TEXT NOT NULL DEFAULT '{"format":"agentapi-kv-metadata/v1","labels":{}}' CHECK (json_valid(metadata)),
PRIMARY KEY (%s))`, prefix, table, kindColumn, primaryKey)
}

func migrateLibSQLDedicatedTableKind(ctx context.Context, db *sql.DB, table string) error {
	columns, err := libSQLTableColumns(ctx, db, table)
	if err != nil || !columns["kind"] {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin libSQL kind migration for %s: %w", table, err)
	}
	defer func() { _ = tx.Rollback() }()
	legacy := table + "_kind_legacy"
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s RENAME TO %s", table, legacy)); err != nil {
		return fmt.Errorf("rename libSQL table %s for kind migration: %w", table, err)
	}
	if _, err := tx.ExecContext(ctx, libSQLDataTableDDL(table, false)); err != nil {
		return fmt.Errorf("recreate libSQL table %s without kind: %w", table, err)
	}
	querySelects := make([]string, len(libSQLQueryColumns))
	for i, column := range libSQLQueryColumns {
		if columns[column] {
			querySelects[i] = column
		} else {
			querySelects[i] = "''"
		}
	}
	statement := fmt.Sprintf(`INSERT INTO %s
(namespace, key, version, value, updated_at, owner_scope, metadata, %s)
SELECT namespace, key, version, value, updated_at, owner_scope, metadata, %s FROM %s`,
		table, strings.Join(libSQLQueryColumns, ", "), strings.Join(querySelects, ", "), legacy)
	if _, err := tx.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("copy libSQL table %s without kind: %w", table, err)
	}
	if _, err := tx.ExecContext(ctx, "DROP TABLE "+legacy); err != nil {
		return fmt.Errorf("drop legacy libSQL table %s: %w", legacy, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit libSQL kind migration for %s: %w", table, err)
	}
	return nil
}

func libSQLTableColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, fmt.Errorf("inspect libSQL resource table %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	existing := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		existing[name] = true
	}
	return existing, rows.Err()
}

func ensureLibSQLQueryColumns(ctx context.Context, db *sql.DB, table string) error {
	existing, err := libSQLTableColumns(ctx, db, table)
	if err != nil {
		return err
	}
	for _, column := range libSQLQueryColumns {
		if !existing[column] {
			if _, err := db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s TEXT NOT NULL DEFAULT ''", table, column)); err != nil {
				// API, worker, and session-manager processes can initialize the same
				// remote database concurrently during a rolling deployment.
				if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
					return fmt.Errorf("add libSQL query column %s.%s: %w", table, column, err)
				}
			}
		}
	}
	return nil
}

func libSQLQueryColumnValues(metadata []byte) ([]string, error) {
	labels, err := unmarshalRecordMetadata(metadata)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, len(libSQLQueryColumns))
	for label, column := range libSQLLabelColumns {
		if value := labels[label]; value != "" {
			values[column] = value
		}
	}
	// A user-scoped resource is owned by its creator. Team-scoped resources
	// already receive their globally unique team ID through principal_id.
	if values["principal_id"] == "" {
		values["principal_id"] = values["creator_id"]
	}
	result := make([]string, len(libSQLQueryColumns))
	for i, column := range libSQLQueryColumns {
		result[i] = values[column]
	}
	return result, nil
}

func backfillLibSQLQueryColumns(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS agentapi_kv_schema_migrations (
name TEXT PRIMARY KEY, applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("initialize libSQL schema migration table: %w", err)
	}
	const migration = "materialized-principal-columns-v2"
	var applied int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_kv_schema_migrations WHERE name = ?`, migration).Scan(&applied); err != nil {
		return fmt.Errorf("inspect libSQL query column migration: %w", err)
	}
	if applied != 0 {
		return nil
	}
	for _, table := range allLibSQLDataTables() {
		hasKind := table == libSQLFallbackTable
		selectColumns := "namespace, key, metadata"
		if hasKind {
			selectColumns = "kind, " + selectColumns
		}
		rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s", selectColumns, table))
		if err != nil {
			return err
		}
		type pending struct {
			kind, namespace, key string
			values               []string
		}
		var updates []pending
		for rows.Next() {
			var item pending
			var metadata []byte
			destinations := []any{&item.namespace, &item.key, &metadata}
			if hasKind {
				destinations = append([]any{&item.kind}, destinations...)
			}
			if err := rows.Scan(destinations...); err != nil {
				_ = rows.Close()
				return err
			}
			item.values, err = libSQLQueryColumnValues(metadata)
			if err != nil {
				_ = rows.Close()
				return err
			}
			updates = append(updates, item)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		set := strings.Join(libSQLQueryColumns, " = ?, ") + " = ?"
		for _, item := range updates {
			args := make([]any, 0, len(item.values)+3)
			for _, value := range item.values {
				args = append(args, value)
			}
			where := "namespace = ? AND key = ?"
			if hasKind {
				where = "kind = ? AND " + where
				args = append(args, item.kind)
			}
			args = append(args, item.namespace, item.key)
			if _, err := db.ExecContext(ctx, fmt.Sprintf("UPDATE %s SET %s WHERE %s", table, set, where), args...); err != nil {
				return fmt.Errorf("backfill libSQL query columns in %s: %w", table, err)
			}
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO agentapi_kv_schema_migrations(name) VALUES (?)`, migration); err != nil {
		return fmt.Errorf("record libSQL query column migration: %w", err)
	}
	return nil
}

func backfillLibSQLSessionRunnerQueryColumns(ctx context.Context, db *sql.DB) error {
	const migration = "materialized-session-runner-columns-v1"
	var applied int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_kv_schema_migrations WHERE name = ?`, migration).Scan(&applied); err != nil {
		return fmt.Errorf("inspect libSQL session runner column migration: %w", err)
	}
	if applied == 0 {
		for _, resource := range libSQLResourceTables {
			if resource.labelKey != "agentapi.proxy/session-runner-resource" {
				continue
			}
			statement := fmt.Sprintf(`UPDATE %s SET
runner_pool = COALESCE(json_extract(metadata, '$.labels."agentapi.proxy/session-runner-pool-hash"'), ''),
runner_status = COALESCE(json_extract(metadata, '$.labels."agentapi.proxy/session-runner-status"'), ''),
runner_dind = COALESCE(json_extract(metadata, '$.labels."agentapi.proxy/session-runner-dind"'), '')`, resource.name)
			if _, err := db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("backfill libSQL session runner query columns in %s: %w", resource.name, err)
			}
		}
		if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO agentapi_kv_schema_migrations(name) VALUES (?)`, migration); err != nil {
			return fmt.Errorf("record libSQL session runner column migration: %w", err)
		}
	}
	const managerMigration = "materialized-session-runner-manager-column-v1"
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agentapi_kv_schema_migrations WHERE name = ?`, managerMigration).Scan(&applied); err != nil {
		return fmt.Errorf("inspect libSQL session runner manager column migration: %w", err)
	}
	if applied != 0 {
		return nil
	}
	for _, resource := range []string{"agentapi_session_runners", "agentapi_session_allocations"} {
		statement := fmt.Sprintf(`UPDATE %s SET runner_manager = COALESCE(json_extract(metadata, '$.labels."agentapi.proxy/session-runner-manager-hash"'), '')`, resource)
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("backfill libSQL session runner manager column in %s: %w", resource, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO agentapi_kv_schema_migrations(name) VALUES (?)`, managerMigration); err != nil {
		return fmt.Errorf("record libSQL session runner manager column migration: %w", err)
	}
	return nil
}

// migrateLibSQLResourceTables moves records created by older releases out of
// the catch-all table. Each resource moves in one transaction. Identical
// copies can be reconciled, while conflicting rows abort without data loss.
func migrateLibSQLResourceTables(ctx context.Context, db *sql.DB) error {
	for _, resource := range libSQLResourceTables {
		var predicate string
		var args []any
		if resource.labelKey != "" {
			predicate = `json_extract(metadata, '$.labels."' || ? || '"') IN (?, ?)`
			args = []any{resource.labelKey, resource.labelValue}
			alternate := resource.labelValue
			if resource.alternateLabelValue != "" {
				alternate = resource.alternateLabelValue
			}
			args = append(args, alternate)
		} else {
			predicate = `substr(key, 1, length(?)) = ?`
			args = []any{resource.keyPrefix, resource.keyPrefix}
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin libSQL resource migration: %w", err)
		}
		insert := fmt.Sprintf(`INSERT OR IGNORE INTO %s
(namespace, key, version, value, updated_at, owner_scope, metadata)
SELECT namespace, key, version, value, updated_at, owner_scope, metadata
FROM agentapi_kv WHERE kind = ? AND %s`, resource.name, predicate)
		migrationArgs := append([]any{resource.kind}, args...)
		if _, err = tx.ExecContext(ctx, insert, migrationArgs...); err == nil {
			remove := fmt.Sprintf(`DELETE FROM agentapi_kv WHERE kind = ? AND %s AND EXISTS (
SELECT 1 FROM %s target WHERE target.namespace = agentapi_kv.namespace
AND target.key = agentapi_kv.key AND target.version = agentapi_kv.version
AND target.value = agentapi_kv.value AND target.updated_at = agentapi_kv.updated_at
AND target.owner_scope = agentapi_kv.owner_scope AND target.metadata = agentapi_kv.metadata)`, predicate, resource.name)
			_, err = tx.ExecContext(ctx, remove, migrationArgs...)
		}
		if err == nil {
			var conflicting bool
			err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM agentapi_kv WHERE kind = ? AND "+predicate+")", migrationArgs...).Scan(&conflicting)
			if err == nil && conflicting {
				err = ErrConflict
			}
		}
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migrate libSQL resource table %s: %w", resource.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit libSQL resource migration for %s: %w", resource.name, err)
		}
	}
	return nil
}

func (s *LibSQLStore) tableContaining(ctx context.Context, kind Kind, namespace, key string) (string, error) {
	locationKey := libSQLLocationKey(kind, namespace, key)
	if cached, ok := s.tableLocations.Load(locationKey); ok {
		return cached.(string), nil
	}
	var statement strings.Builder
	var args []any
	wroteTable := false
	statement.WriteString("SELECT table_name FROM (")
	tables := allLibSQLDataTables()
	if table, ok := libSQLSessionRunnerTableForKey(kind, key); ok {
		// Keep fallback compatibility for rolling upgrades without probing every
		// unrelated resource table on each runner point read or write.
		tables = []string{table, libSQLFallbackTable}
	}
	for _, table := range tables {
		resource, dedicated := libSQLResourceTableNamed(table)
		if dedicated && resource.kind != kind {
			continue
		}
		if wroteTable {
			statement.WriteString(" UNION ALL ")
		}
		if dedicated {
			fmt.Fprintf(&statement, "SELECT '%s' AS table_name FROM %s WHERE namespace = ? AND key = ?", table, table)
			args = append(args, namespace, key)
		} else {
			fmt.Fprintf(&statement, "SELECT '%s' AS table_name FROM %s WHERE kind = ? AND namespace = ? AND key = ?", table, table)
			args = append(args, kind, namespace, key)
		}
		wroteTable = true
	}
	statement.WriteString(") LIMIT 1")
	var table string
	if err := s.db.QueryRowContext(ctx, statement.String(), args...).Scan(&table); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("locate libSQL resource: %w", err)
	}
	s.tableLocations.Store(locationKey, table)
	return table, nil
}

func libSQLLocationKey(kind Kind, namespace, key string) string {
	return string(kind) + "\x00" + namespace + "\x00" + key
}
