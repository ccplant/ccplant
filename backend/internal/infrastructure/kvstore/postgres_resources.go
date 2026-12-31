package kvstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const (
	postgresSessionIDHash  = `(metadata -> 'labels' ->> '` + sessionIDHashLabel + `')`
	postgresSecretTable    = "agentapi_secrets"
	postgresConfigMapTable = "agentapi_config_maps"
	postgresRecordColumns  = "namespace, key, version, value, updated_at, owner_scope, metadata"
)

func postgresDefaultTable(kind Kind) string {
	switch kind {
	case KindSecret:
		return postgresSecretTable
	case KindConfigMap:
		return postgresConfigMapTable
	default:
		return ""
	}
}

func postgresTableForRecord(record Record) string {
	table := libSQLTableForRecord(record)
	if table == libSQLFallbackTable {
		return postgresDefaultTable(record.Kind)
	}
	return table
}

func postgresTablesForKind(kind Kind) []string {
	fallback := postgresDefaultTable(kind)
	if fallback == "" {
		return nil
	}
	tables := []string{fallback}
	for _, resource := range libSQLResourceTables {
		if resource.kind == kind {
			tables = append(tables, resource.name)
		}
	}
	return tables
}

func initializePostgreSQLResourceTables(ctx context.Context, tx *sql.Tx) error {
	var oldKV, oldRecords bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('agentapi_kv') IS NOT NULL,
to_regclass('agentapi_records') IS NOT NULL`).Scan(&oldKV, &oldRecords); err != nil {
		return err
	}
	var legacyTable string
	switch {
	case oldKV && oldRecords:
		return fmt.Errorf("multiple legacy PostgreSQL resource tables exist")
	case oldKV:
		legacyTable = "agentapi_kv"
	case oldRecords:
		legacyTable = "agentapi_records"
	}
	if legacyTable != "" {
		// Block legacy writers until the migration commits. The staging table
		// also lets us reuse the names of the old partitions in the same transaction.
		if _, err := tx.ExecContext(ctx, "LOCK TABLE "+legacyTable+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			return err
		}
		route, args := postgresResourceRoutingSQL()
		if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE postgres_legacy_resources ON COMMIT DROP AS
SELECT `+route+` AS destination, kind, `+postgresRecordColumns+" FROM "+legacyTable, args...); err != nil {
			return err
		}
		var unsupported bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM postgres_legacy_resources WHERE destination IS NULL)`).Scan(&unsupported); err != nil {
			return err
		}
		if unsupported {
			return fmt.Errorf("legacy PostgreSQL storage contains unsupported resource kinds")
		}
		// Ensure a legacy partitioned database has at most one row for
		// each identity across all its partitions.
		if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX ON postgres_legacy_resources (kind, namespace, key)`); err != nil {
			return fmt.Errorf("validate legacy PostgreSQL identities: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE INDEX ON postgres_legacy_resources (destination)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `ANALYZE postgres_legacy_resources`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DROP TABLE "+legacyTable); err != nil {
			return err
		}
	}
	for _, kind := range []Kind{KindSecret, KindConfigMap} {
		for _, table := range postgresTablesForKind(kind) {
			if err := createPostgreSQLResourceTable(ctx, tx, table); err != nil {
				return err
			}
			if legacyTable != "" {
				if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+" ("+postgresRecordColumns+") SELECT "+
					postgresRecordColumns+" FROM postgres_legacy_resources WHERE destination = $1", table); err != nil {
					return fmt.Errorf("migrate %s: %w", table, err)
				}
			}
		}
	}
	// Move records written before context templates had a dedicated table.
	// A conflicting destination row aborts startup and rolls back the move.
	if _, err := tx.ExecContext(ctx, `WITH moved AS (
DELETE FROM agentapi_secrets
WHERE metadata -> 'labels' ->> $1::text = 'true' OR starts_with(key, $2)
RETURNING `+postgresRecordColumns+`
) INSERT INTO `+contextTemplateTable+` (`+postgresRecordColumns+`)
SELECT `+postgresRecordColumns+` FROM moved`, contextTemplateLabel, contextTemplateKeyPrefix); err != nil {
		return fmt.Errorf("migrate session context templates: %w", err)
	}
	// Preserve the original envelope, metadata and version. The table name
	// is independent of the record identity used for authenticated encryption.
	if _, err := tx.ExecContext(ctx, `WITH moved AS (
DELETE FROM agentapi_secrets WHERE starts_with(key, $1)
RETURNING `+postgresRecordColumns+`
) INSERT INTO `+encryptionKeyTable+` (`+postgresRecordColumns+`)
SELECT `+postgresRecordColumns+` FROM moved`, APISigningKeyPrefix); err != nil {
		return fmt.Errorf("migrate API signing keys: %w", err)
	}
	_, err := tx.ExecContext(ctx, postgresAuditIndex)
	return err
}

// Keep the SQL classification in the same order as libSQLTableForRecord.
func postgresResourceRoutingSQL() (string, []any) {
	var route strings.Builder
	route.WriteString("CASE")
	var args []any
	for _, resource := range libSQLResourceTables {
		args = append(args, resource.kind)
		fmt.Fprintf(&route, " WHEN kind = $%d", len(args))
		if resource.labelKey != "" {
			args = append(args, resource.labelKey, resource.labelValue)
			fmt.Fprintf(&route, " AND (metadata -> 'labels' ->> $%d::text IN ($%d", len(args)-1, len(args))
			if resource.alternateLabelValue != "" {
				args = append(args, resource.alternateLabelValue)
				fmt.Fprintf(&route, ", $%d", len(args))
			}
			route.WriteByte(')')
			if resource.keyPrefix != "" {
				args = append(args, resource.keyPrefix)
				fmt.Fprintf(&route, " OR starts_with(key, $%d)", len(args))
			}
			route.WriteByte(')')
		} else {
			args = append(args, resource.keyPrefix)
			fmt.Fprintf(&route, " AND starts_with(key, $%d)", len(args))
		}
		args = append(args, resource.name)
		fmt.Fprintf(&route, " THEN $%d::text", len(args))
	}
	fmt.Fprintf(&route, " WHEN kind = 'secret' THEN '%s' WHEN kind = 'configmap' THEN '%s' END",
		postgresSecretTable, postgresConfigMapTable)
	return route.String(), args
}

func createPostgreSQLResourceTable(ctx context.Context, tx *sql.Tx, table string) error {
	// Identifiers come from the resource registry or the two compatibility tables.
	statements := []string{
		"CREATE TABLE IF NOT EXISTS " + table + ` (
namespace TEXT NOT NULL, key TEXT COLLATE "C" NOT NULL,
version BIGINT NOT NULL, value BYTEA NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
owner_scope TEXT NOT NULL DEFAULT '',
metadata JSONB NOT NULL DEFAULT '{"format":"agentapi-kv-metadata/v1","labels":{}}'::jsonb,
PRIMARY KEY (namespace, key))`,
		"CREATE INDEX IF NOT EXISTS " + table + "_owner_scope_idx ON " + table + " (owner_scope, namespace)",
		"CREATE INDEX IF NOT EXISTS " + table + "_metadata_idx ON " + table + " USING GIN (metadata jsonb_path_ops)",
	}
	if table == githubBrokerLeaseTable {
		statements = append(statements, "CREATE INDEX IF NOT EXISTS "+brokerLeaseSessionIndex+" ON "+table+" (namespace, "+postgresSessionIDHash+")")
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize %s: %w", table, err)
		}
	}
	return nil
}

// Read all candidate tables in one statement so a concurrent move between
// tables cannot make a record disappear or appear twice.
func postgresResourceSelect(kind Kind, columns, predicate string) string {
	var queries []string
	for _, table := range postgresTablesForKind(kind) {
		projection := columns
		if projection == "" {
			projection = "'" + table + "'"
		}
		queries = append(queries, "SELECT "+projection+" FROM "+table+" WHERE "+predicate)
	}
	return strings.Join(queries, " UNION ALL ")
}
