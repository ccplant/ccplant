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
	var exists, legacy, partitioned bool
	err := tx.QueryRowContext(ctx, `SELECT to_regclass('agentapi_records') IS NOT NULL,
to_regclass('agentapi_kv') IS NOT NULL,
EXISTS (SELECT FROM pg_partitioned_table
WHERE partrelid = COALESCE(to_regclass('agentapi_records'), to_regclass('agentapi_kv')))`).Scan(&exists, &legacy, &partitioned)
	if err != nil {
		return err
	}
	if legacy {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE agentapi_kv RENAME TO agentapi_records`); err != nil {
			return err
		}
		exists = true
	}
	if partitioned {
		return extendPostgreSQLResourceTables(ctx, tx)
	}
	if exists {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE agentapi_records RENAME TO agentapi_kv_before_partitioning`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE agentapi_records (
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

	route, args := postgresResourceRoutingSQL()
	const columns = "kind, namespace, key, version, value, updated_at, owner_scope, metadata"
	if _, err := tx.ExecContext(ctx, "INSERT INTO agentapi_records (resource_table, "+columns+") SELECT "+
		route+", "+columns+" FROM agentapi_kv_before_partitioning", args...); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DROP TABLE agentapi_kv_before_partitioning")
	return err
}

func extendPostgreSQLResourceTables(ctx context.Context, tx *sql.Tx) error {
	addedPartition := false
	for _, resource := range libSQLResourceTables {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
SELECT FROM pg_inherits WHERE inhparent = to_regclass('agentapi_records') AND inhrelid = to_regclass($1))`,
			resource.name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if err := createPostgreSQLResourcePartition(ctx, tx, resource.name); err != nil {
				return err
			}
			addedPartition = true
		}
	}
	if !addedPartition {
		return nil
	}
	route, args := postgresResourceRoutingSQL()
	_, err := tx.ExecContext(ctx, `WITH classified AS (
SELECT kind, namespace, key, `+route+` AS destination FROM `+postgresFallbackPartition+`
)
UPDATE agentapi_records AS kv SET resource_table = classified.destination
FROM classified
WHERE kv.resource_table = '`+postgresFallbackPartition+`'
AND classified.destination <> kv.resource_table
AND kv.kind = classified.kind AND kv.namespace = classified.namespace AND kv.key = classified.key`, args...)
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
		fmt.Fprintf(&route, " THEN $%d", len(args))
	}
	args = append(args, postgresFallbackPartition)
	fmt.Fprintf(&route, " ELSE $%d END", len(args))
	return route.String(), args
}

func createPostgreSQLResourcePartition(ctx context.Context, tx *sql.Tx, table string) error {
	// The name and bound are from the static resource table registry.
	_, err := tx.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %s PARTITION OF agentapi_records FOR VALUES IN ('%s')", table, table))
	return err
}
