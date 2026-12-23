package kvstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqlpool"
)

// OpenLibSQLMigrationSource opens the source without running schema upgrades.
func OpenLibSQLMigrationSource(url, token string) (Store, error) {
	db, err := libsqlpool.OpenReadOnly(url, token)
	if err != nil {
		return nil, err
	}
	return &LibSQLStore{db: db}, nil
}

// MigrationTables lists physical user tables for the migration inventory.
func MigrationTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT GLOB 'sqlite_*' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

func migrationSource(store Store) (*LibSQLStore, *encryptedStore, error) {
	encrypted, _ := store.(*encryptedStore)
	if encrypted != nil {
		store = encrypted.backend
	}
	source, ok := store.(*LibSQLStore)
	if !ok {
		return nil, nil, errors.New("expected libSQL migration source")
	}
	return source, encrypted, nil
}

// InventoryDatabaseMigration validates the table inventory and returns the
// source connection for copying statistics co-located with the KV tables.
func InventoryDatabaseMigration(ctx context.Context, store Store, statistics []string) (*sql.DB, []string, error) {
	source, _, err := migrationSource(store)
	if err != nil {
		return nil, nil, err
	}
	tables, err := MigrationTables(ctx, source.db)
	if err != nil {
		return nil, nil, err
	}
	known := append(allLibSQLDataTables(), "agentapi_kv", "agentapi_kv_branch_keys", "agentapi_kv_schema_migrations")
	known = append(known, statistics...)
	for _, name := range tables {
		if !slices.Contains(known, name) {
			return nil, nil, fmt.Errorf("unmapped libSQL table %q", name)
		}
		if slices.Contains(allLibSQLDataTables(), name) || name == "agentapi_kv" {
			if _, err := resourceMigrationColumns(ctx, source.db, name); err != nil {
				return nil, nil, fmt.Errorf("inspect %s: %w", name, err)
			}
		}
	}
	if !slices.Contains(tables, "agentapi_kv") && !slices.Contains(tables, libSQLFallbackTable) {
		return nil, nil, errors.New("libSQL resource base table is missing")
	}
	return source.db, tables, nil
}

// CopyDatabaseResources stages encrypted records and loads the destination in
// the caller's transaction. Both applications must have their writers stopped.
func CopyDatabaseResources(ctx context.Context, tx pgx.Tx, sourceStore, destination Store, inventory []string, replace bool, progress func(string, int64)) error {
	source, decoder, err := migrationSource(sourceStore)
	if err != nil {
		return err
	}
	encoder, ok := destination.(*encryptedStore)
	if !ok {
		return errors.New("database migration requires an encrypted PostgreSQL destination")
	}
	if _, ok := encoder.backend.(*PostgreSQLStore); !ok {
		return errors.New("expected PostgreSQL migration destination")
	}
	destinations := append(postgresTablesForKind(KindSecret), postgresTablesForKind(KindConfigMap)...)
	for _, table := range destinations {
		if err := PrepareMigrationTable(ctx, tx, table, replace); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE database_migration_resources (
destination TEXT NOT NULL, kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL,
version BIGINT NOT NULL, value BYTEA NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
owner_scope TEXT NOT NULL, metadata JSONB NOT NULL, PRIMARY KEY (kind, namespace, key)
) ON COMMIT DROP`); err != nil {
		return err
	}
	tables := append(allLibSQLDataTables(), "agentapi_kv")
	for _, table := range tables {
		if !slices.Contains(inventory, table) {
			continue
		}
		n, err := copyLibSQLResourceTable(ctx, tx, source.db, decoder, encoder, table)
		if err != nil {
			return fmt.Errorf("stage %s: %w", table, err)
		}
		progress(table, n)
	}
	if _, err := tx.Exec(ctx, "CREATE INDEX ON database_migration_resources (destination)"); err != nil {
		return err
	}
	for _, table := range destinations {
		if _, err := tx.Exec(ctx, "INSERT INTO "+table+" ("+postgresRecordColumns+") SELECT "+postgresRecordColumns+
			" FROM database_migration_resources WHERE destination = $1", table); err != nil {
			return fmt.Errorf("load %s: %w", table, err)
		}
		var mismatch bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT "+postgresRecordColumns+
			" FROM database_migration_resources WHERE destination = $1 EXCEPT SELECT "+postgresRecordColumns+" FROM "+table+")", table).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify %s: %w", table, err)
		}
		if mismatch {
			return fmt.Errorf("destination table %s differs from staged data", table)
		}
	}
	return nil
}

func PrepareMigrationTable(ctx context.Context, tx pgx.Tx, table string, replace bool) error {
	name := pgx.Identifier{table}.Sanitize()
	if _, err := tx.Exec(ctx, "LOCK TABLE "+name+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return err
	}
	if replace {
		if _, err := tx.Exec(ctx, "DELETE FROM "+name); err != nil {
			return fmt.Errorf("clear migration destination table %s: %w", table, err)
		}
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM "+name+")").Scan(&exists); err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("migration destination table %s is not empty", table)
	}
	return nil
}

func copyLibSQLResourceTable(ctx context.Context, tx pgx.Tx, source *sql.DB, decoder, encoder *encryptedStore, table string) (int64, error) {
	columns, err := resourceMigrationColumns(ctx, source, table)
	if err != nil {
		return 0, err
	}
	kind := "kind"
	if resource, dedicated := libSQLResourceTableNamed(table); dedicated && !columns["kind"] {
		kind = "'" + string(resource.kind) + "'"
	}
	metadata, scope := "metadata", "owner_scope"
	if !columns["metadata"] {
		metadata = "NULL"
	}
	if !columns["owner_scope"] {
		scope = "''"
	}
	keys := []string{"namespace", "key"}
	if columns["kind"] {
		keys = append([]string{"kind"}, keys...)
	}
	type resourceRow struct {
		record    Record
		timestamp string
		metadata  []byte
	}
	next := libsqlpool.MigrationRows(ctx, source, table,
		kind+", CAST(namespace AS BLOB), CAST(key AS BLOB), version, value, CAST(updated_at AS BLOB), CAST("+scope+" AS BLOB), "+metadata, keys,
		func(rows *sql.Rows, cursor []any) (resourceRow, error) {
			var row resourceRow
			record := &row.record
			dest := []any{&record.Kind, &record.Namespace, &record.Key, &record.Version, &record.Value, &row.timestamp, &record.OwnerScope, &row.metadata}
			err := rows.Scan(append(dest, cursor...)...)
			return row, err
		})
	stream := pgx.CopyFromFunc(func() ([]any, error) {
		for {
			row, ok, err := next()
			if err != nil || !ok {
				return nil, err
			}
			record, timestamp, metadata := row.record, row.timestamp, row.metadata
			if record.Kind != KindSecret && record.Kind != KindConfigMap {
				return nil, errors.New("unsupported resource kind")
			}
			if decoder != nil {
				record.Labels, err = unmarshalRecordMetadata(metadata)
			} else {
				record.Labels, err = documentLabels(record.Kind, record.Value)
			}
			if err != nil {
				return nil, err
			}
			if decoder != nil {
				if err := decoder.open(ctx, &record); err != nil {
					return nil, err
				}
			}
			if IsReplicationRecordLock(record) {
				clear(record.Value)
				continue
			}
			updated, err := time.Parse(time.RFC3339Nano, timestamp)
			if err != nil {
				clear(record.Value)
				return nil, fmt.Errorf("parse resource timestamp: %w", err)
			}
			plaintext := record.Value
			value, err := encoder.seal(ctx, &record)
			clear(plaintext)
			if err != nil {
				return nil, err
			}
			metadata, err = marshalRecordMetadata(record.Labels)
			if err != nil {
				return nil, err
			}
			return []any{postgresTableForRecord(record), string(record.Kind), record.Namespace, record.Key, record.Version,
				value, updated, record.OwnerScope, metadata}, nil
		}
	})
	return tx.CopyFrom(ctx, pgx.Identifier{"database_migration_resources"},
		[]string{"destination", "kind", "namespace", "key", "version", "value", "updated_at", "owner_scope", "metadata"}, stream)
}

func resourceMigrationColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	columns, err := libSQLTableColumns(ctx, db, table)
	if err != nil {
		return nil, err
	}
	for column := range columns {
		switch column {
		case "kind", "namespace", "key", "version", "value", "updated_at", "metadata", "owner_scope",
			"principal_id", "creator_id", "resource_scope", "slack_channel", "slack_thread_ts",
			"runner_pool", "runner_manager", "runner_status", "runner_dind":
		default:
			return nil, fmt.Errorf("unmapped column %q", column)
		}
	}
	for _, name := range []string{"namespace", "key", "version", "value", "updated_at"} {
		if !columns[name] {
			return nil, fmt.Errorf("missing required column %q", name)
		}
	}
	if _, dedicated := libSQLResourceTableNamed(table); !dedicated && !columns["kind"] {
		return nil, errors.New("missing required kind column")
	}
	return columns, nil
}
