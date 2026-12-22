package kvstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const postgresFallbackPartition = "agentapi_kv_unclassified"

func postgresPartitionForRecord(record Record) string {
	table := libSQLTableForRecord(record)
	if table == libSQLFallbackTable {
		return postgresFallbackPartition
	}
	return table
}

func initializePostgreSQLResourceTables(ctx context.Context, tx *sql.Tx) error {
	var exists, partitioned bool
	err := tx.QueryRowContext(ctx, `SELECT to_regclass('agentapi_kv') IS NOT NULL,
EXISTS (SELECT FROM pg_partitioned_table WHERE partrelid = to_regclass('agentapi_kv'))`).Scan(&exists, &partitioned)
	if err != nil || partitioned {
		return err
	}
	if exists {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE agentapi_kv RENAME TO agentapi_kv_before_partitioning`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE agentapi_kv (
resource_table TEXT NOT NULL,
kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL,
version BIGINT NOT NULL, value BYTEA NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
owner_scope TEXT NOT NULL DEFAULT '',
metadata JSONB NOT NULL DEFAULT '{"format":"agentapi-kv-metadata/v1","labels":{}}'::jsonb,
CONSTRAINT agentapi_kv_resource_pkey PRIMARY KEY (kind, namespace, key, resource_table)
) PARTITION BY LIST (resource_table)`); err != nil {
		return err
	}
	for _, resource := range libSQLResourceTables {
		if err := createPostgreSQLResourcePartition(ctx, tx, resource.name); err != nil {
			return err
		}
	}
	if err := createPostgreSQLResourcePartition(ctx, tx, postgresFallbackPartition); err != nil {
		return err
	}
	if !exists {
		return nil
	}

	// Use the same classification order as libSQLTableForRecord. The old
	// primary key guarantees that every logical identity occurs only once.
	var route strings.Builder
	route.WriteString("CASE")
	var args []any
	for _, resource := range libSQLResourceTables {
		args = append(args, resource.kind)
		fmt.Fprintf(&route, " WHEN kind = $%d", len(args))
		if resource.labelKey != "" {
			args = append(args, resource.labelKey, resource.labelValue)
			fmt.Fprintf(&route, " AND metadata -> 'labels' ->> $%d::text = $%d", len(args)-1, len(args))
		} else {
			args = append(args, resource.keyPrefix)
			fmt.Fprintf(&route, " AND starts_with(key, $%d)", len(args))
		}
		args = append(args, resource.name)
		fmt.Fprintf(&route, " THEN $%d", len(args))
	}
	args = append(args, postgresFallbackPartition)
	fmt.Fprintf(&route, " ELSE $%d END", len(args))
	const columns = "kind, namespace, key, version, value, updated_at, owner_scope, metadata"
	if _, err := tx.ExecContext(ctx, "INSERT INTO agentapi_kv (resource_table, "+columns+") SELECT "+
		route.String()+", "+columns+" FROM agentapi_kv_before_partitioning", args...); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DROP TABLE agentapi_kv_before_partitioning")
	return err
}

func createPostgreSQLResourcePartition(ctx context.Context, tx *sql.Tx, table string) error {
	// The name and bound are from the static resource table registry.
	_, err := tx.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %s PARTITION OF agentapi_kv FOR VALUES IN ('%s')", table, table))
	return err
}
