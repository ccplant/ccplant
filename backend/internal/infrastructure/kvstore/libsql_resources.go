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
// resource independently instead of mixing every document in agentapi_extension_records.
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

const (
	githubBrokerLeaseTable  = "agentapi_github_broker_leases"
	githubBrokerLeaseLabel  = "agentapi.ccplant.io/github-broker-lease"
	sessionIDHashLabel      = "agentapi.ccplant.io/session-id-hash"
	brokerLeaseSessionIndex = githubBrokerLeaseTable + "_session_hash_idx"
	libSQLSessionIDHash     = `json_extract(metadata, '$.labels."` + sessionIDHashLabel + `"')`
)

const (
	contextTemplateTable     = "agentapi_session_context_templates"
	contextTemplateLabel     = "agentapi.proxy/context-template"
	contextTemplateKeyPrefix = "agentapi-context-template-"
	sessionCompletionTable   = "agentapi_session_completions"
	sessionCompletionPending = `json_extract(metadata, '$.labels."agentapi.proxy/session-completion-pending"')`
)

var libSQLResourceTables = []libSQLResourceTable{
	{name: githubBrokerLeaseTable, kind: KindSecret, labelKey: githubBrokerLeaseLabel, labelValue: "true", keyPrefix: "github-broker-"},
	{name: "agentapi_github_connections", kind: KindSecret, labelKey: "agentapi.ccplant.io/github-connection", labelValue: "true", keyPrefix: "github-connection-"},
	{name: "agentapi_github_identities", kind: KindSecret, labelKey: "agentapi.ccplant.io/github-identity", labelValue: "true", keyPrefix: "github-identity-"},
	{name: "agentapi_github_principals", kind: KindSecret, labelKey: "agentapi.ccplant.io/github-principal", labelValue: "true", keyPrefix: "github-principal-"},
	{name: "agentapi_github_oauth_states", kind: KindSecret, labelKey: "agentapi.ccplant.io/github-oauth-state", labelValue: "true", keyPrefix: "github-oauth-state-"},
	{name: "agentapi_google_connections", kind: KindSecret, labelKey: "agentapi.ccplant.io/google-connection", labelValue: "true", keyPrefix: "agentapi-google-connection-"},
	{name: "agentapi_google_identities", kind: KindSecret, labelKey: "agentapi.ccplant.io/google-identity", labelValue: "true", keyPrefix: "agentapi-google-identity-"},
	{name: "agentapi_google_oauth_states", kind: KindSecret, labelKey: "agentapi.ccplant.io/google-oauth-state", labelValue: "true", keyPrefix: "agentapi-google-oauth-state-"},
	{name: "agentapi_one_time_secrets", kind: KindSecret, labelKey: "agentapi.proxy/one-time-secret", labelValue: "true", keyPrefix: "agentapi-ots-"},
	{name: "agentapi_tasks", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "task", keyPrefix: "agentapi-task-"},
	{name: "agentapi_memories", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "memory", keyPrefix: "agentapi-memory-"},
	{name: "agentapi_antigravity_auth_attempts", kind: KindSecret, labelKey: "agentapi.proxy/antigravity-auth-attempt", labelValue: "true", keyPrefix: "agentapi-antigravity-auth-"},
	{name: "agentapi_slack_channel_caches", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "slack-channel-cache", keyPrefix: "agentapi-slack-channel-cache"},
	{name: "agentapi_slack_identities", kind: KindSecret, keyPrefix: "agentapi-slack-identity-"},
	{name: "agentapi_managed_slack_workspaces", kind: KindConfigMap, labelKey: "agentapi.proxy/managed-slack-workspace", labelValue: "true", keyPrefix: "agentapi-managed-slack-workspace"},
	{name: "agentapi_worker_settings", kind: KindSecret, keyPrefix: "agentapi-worker-"},
	{name: "agentapi_team_addons", kind: KindConfigMap, labelKey: "agentapi.proxy/team-addon", labelValue: "true", keyPrefix: "agentapi-team-addon-"},
	{name: "agentapi_system_addons", kind: KindConfigMap, labelKey: "agentapi.proxy/system-addon", labelValue: "true", keyPrefix: "agentapi-system-addon-"},
	{name: "agentapi_session_profile_graph_revisions", kind: KindConfigMap, labelKey: "agentapi.proxy/session-profile-graph-revision", labelValue: "true", keyPrefix: "agentapi-session-profile-graph-revision"},
	{name: contextTemplateTable, kind: KindSecret, labelKey: contextTemplateLabel, labelValue: "true", keyPrefix: contextTemplateKeyPrefix},
	{name: sessionCompletionTable, kind: KindSecret, labelKey: "agentapi.proxy/session-completion", labelValue: "true", keyPrefix: "agentapi-session-completion-"},
	{name: "agentapi_notification_subscriptions", kind: KindSecret, keyPrefix: "notification-subscriptions-"},
	{name: "agentapi_notification_history", kind: KindSecret, keyPrefix: "notification-history-"},
	{name: "agentapi_audit_retention", kind: KindConfigMap, keyPrefix: "ccplant-retention-audit-"},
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
	{name: "agentapi_session_managers", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "manager", keyPrefix: "agentapi-session-manager-"},
	{name: "agentapi_session_logical_pools", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "logical-pool", keyPrefix: "agentapi-session-logical-pool-", indexColumns: []string{"runner_pool"}},
	{name: "agentapi_session_pool_suppliers", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "pool-supplier", keyPrefix: "agentapi-session-pool-supplier-", indexColumns: []string{"runner_pool"}},
	{name: "agentapi_session_pool_bindings", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "binding", keyPrefix: "agentapi-session-pool-binding-", indexColumns: []string{"runner_pool"}},
	{name: "agentapi_session_runners", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "runner", keyPrefix: "agentapi-session-runner-", indexColumns: []string{"runner_pool", "runner_manager", "runner_status", "runner_dind"}},
	{name: "agentapi_session_allocation_requests", kind: KindSecret, labelKey: "agentapi.proxy/session-allocation", labelValue: "true"},
	{name: "agentapi_provision_requests", kind: KindSecret, labelKey: "agentapi.proxy/provision-request", labelValue: "true", keyPrefix: "agentapi-provision-request-"},
	{name: "agentapi_session_allocations", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "allocation", keyPrefix: "agentapi-session-allocation-pool-", indexColumns: []string{"runner_pool", "runner_manager", "runner_status", "runner_dind"}},
	{name: "agentapi_session_configurations", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "configuration", keyPrefix: "agentapi-session-configuration-"},
	{name: "agentapi_session_allocation_settings", kind: KindSecret, labelKey: "agentapi.proxy/session-runner-resource", labelValue: "allocation-settings", keyPrefix: "agentapi-session-allocation-settings-"},
	{name: "agentapi_session_ttl_deletions", kind: KindConfigMap, labelKey: "agentapi.proxy/session-ttl-deletion", labelValue: "true", alternateLabelValue: "v2"},
	{name: "agentapi_esm_frames", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-frame"},
	{name: "agentapi_esm_request_owners", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-request-owner"},
	{name: "agentapi_esm_commands", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-command"},
	{name: "agentapi_esm_connections", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-connection"},
	{name: "agentapi_esm_command_acks", kind: KindConfigMap, labelKey: "agentapi.proxy/type", labelValue: "esm-command-ack"},
	{name: "agentapi_slack_posting_deliveries", kind: KindConfigMap, keyPrefix: "slack-posting-delivery-", labelKey: "agentapi.proxy/slack-posting-delivery", labelValue: "true"},
	{name: "agentapi_slack_posting_grants", kind: KindConfigMap, keyPrefix: "slack-posting-grant-", labelKey: "agentapi.proxy/slack-posting-grant", labelValue: "true"},
	{name: "agentapi_deliveries", kind: KindConfigMap, labelKey: "agentapi.proxy/delivery", labelValue: "true"},
	{name: "agentapi_delivery_events", kind: KindConfigMap, labelKey: "agentapi.proxy/delivery-event", labelValue: "true"},
}

const libSQLFallbackTable = "agentapi_extension_records"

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
	for _, resource := range libSQLResourceTables {
		if resource.labelKey == "agentapi.proxy/session-runner-resource" && resource.keyPrefix != "" && strings.HasPrefix(key, resource.keyPrefix) {
			return resource.name, true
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

// resourceTableForList selects the physical table from a resource label or
// the resource's registered key prefix. Unclassified records use the extension
// table, where they are written.
func resourceTableForList(query Query, selector labels.Selector) string {
	if table := resourceTableForKey(query.Kind, query.KeyPrefix); table != "" {
		return table
	}
	requirements, _ := selector.Requirements()
	for _, resource := range libSQLResourceTables {
		if resource.kind != query.Kind || resource.labelKey == "" {
			continue
		}
		for _, requirement := range requirements {
			if requirement.Key() != resource.labelKey {
				continue
			}
			switch requirement.Operator() {
			case selection.Equals, selection.DoubleEquals, selection.In:
				values := requirement.Values().Clone()
				values.Delete(resource.labelValue)
				if resource.alternateLabelValue != "" {
					values.Delete(resource.alternateLabelValue)
				}
				if len(values) == 0 {
					return resource.name
				}
			}
		}
	}
	return ""
}

func resourceTableForKey(kind Kind, key string) string {
	for _, resource := range libSQLResourceTables {
		if resource.kind == kind && resource.keyPrefix != "" && strings.HasPrefix(key, resource.keyPrefix) {
			return resource.name
		}
	}
	return ""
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
		if table == githubBrokerLeaseTable {
			if _, err := db.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS "+brokerLeaseSessionIndex+" ON "+table+" (namespace, "+libSQLSessionIDHash+")"); err != nil {
				return fmt.Errorf("initialize libSQL broker lease session index: %w", err)
			}
		}
		if table == sessionCompletionTable {
			if _, err := db.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS "+table+"_pending_idx ON "+table+" (namespace, "+sessionCompletionPending+", key)"); err != nil {
				return fmt.Errorf("initialize libSQL session completion index: %w", err)
			}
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
	columns := "namespace, key, version, value, updated_at, owner_scope, metadata, " + strings.Join(libSQLQueryColumns, ", ")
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
		}
		if resource.keyPrefix != "" {
			prefix := `substr(key, 1, length(?)) = ?`
			if predicate == "" {
				predicate = prefix
			} else {
				predicate = "(" + predicate + " OR " + prefix + ")"
			}
			args = append(args, resource.keyPrefix, resource.keyPrefix)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin libSQL resource migration: %w", err)
		}
		insert := fmt.Sprintf(`INSERT OR IGNORE INTO %s (%s)
SELECT %s FROM agentapi_extension_records WHERE kind = ? AND %s`, resource.name, columns, columns, predicate)
		migrationArgs := append([]any{resource.kind}, args...)
		if _, err = tx.ExecContext(ctx, insert, migrationArgs...); err == nil {
			remove := fmt.Sprintf(`DELETE FROM agentapi_extension_records WHERE kind = ? AND %s AND EXISTS (
SELECT 1 FROM %s target WHERE target.namespace = agentapi_extension_records.namespace
AND target.key = agentapi_extension_records.key AND target.version = agentapi_extension_records.version
AND target.value = agentapi_extension_records.value AND target.updated_at = agentapi_extension_records.updated_at
AND target.owner_scope = agentapi_extension_records.owner_scope AND target.metadata = agentapi_extension_records.metadata)`, predicate, resource.name)
			_, err = tx.ExecContext(ctx, remove, migrationArgs...)
		}
		if err == nil {
			var conflicting bool
			err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM agentapi_extension_records WHERE kind = ? AND "+predicate+")", migrationArgs...).Scan(&conflicting)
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
