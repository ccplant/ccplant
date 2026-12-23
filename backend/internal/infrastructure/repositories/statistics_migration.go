package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
)

const (
	UsageMigrationTable             = "agentapi_usage_events"
	SessionDimensionsMigrationTable = "agentapi_session_count_dimensions"
	SessionEventsMigrationTable     = "agentapi_session_status_events"
)

var statisticsRequiredColumns = map[string][]string{
	UsageMigrationTable:             strings.Fields("event_id session_id agent_session_id turn_id response_id user_id scope team_id agent_type provider model input_tokens output_tokens cached_input_tokens cache_creation_tokens reasoning_tokens occurred_at received_at"),
	SessionDimensionsMigrationTable: {"pool", "principal_id"},
	SessionEventsMigrationTable:     strings.Fields("event_id occurred_at session_id pool scope principal_id status"),
}

var usageOptionalColumns = strings.Fields("owner_user_id triggered_user_id session_profile_id trigger_type trigger_id webhook_id schedule_id slackbot_id")

func InitializeStatisticsMigration(ctx context.Context, url string, tables []string) error {
	if slices.Contains(tables, UsageMigrationTable) {
		repo, err := openSQLUsageRepository(ctx, url, "", true)
		if err != nil {
			return err
		}
		if err := repo.Close(); err != nil {
			return err
		}
	}
	if slices.Contains(tables, SessionEventsMigrationTable) {
		repo, err := openSQLSessionCountRepository(ctx, url, "", true)
		if err != nil {
			return err
		}
		return repo.Close()
	}
	return nil
}

func CopyStatisticsTable(ctx context.Context, tx pgx.Tx, source *sql.DB, table string, replace bool) (int64, error) {
	if err := ValidateStatisticsMigrationTable(ctx, source, table); err != nil {
		return 0, err
	}
	if err := kvstore.PrepareMigrationTable(ctx, tx, table, replace); err != nil {
		return 0, err
	}
	rows, err := source.QueryContext(ctx, "SELECT * FROM "+table)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	stream := pgx.CopyFromFunc(func() ([]any, error) {
		if !rows.Next() {
			return nil, rows.Err()
		}
		values := make([]any, len(columns))
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		return values, nil
	})
	return tx.CopyFrom(ctx, pgx.Identifier{table}, columns, stream)
}

func ValidateStatisticsMigrationTable(ctx context.Context, source *sql.DB, table string) error {
	required, known := statisticsRequiredColumns[table]
	if !known {
		return fmt.Errorf("unmapped statistics table %q", table)
	}
	rows, err := source.QueryContext(ctx, "SELECT * FROM "+table+" LIMIT 0")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	for _, column := range columns {
		if !slices.Contains(required, column) && (table != UsageMigrationTable || !slices.Contains(usageOptionalColumns, column)) {
			return fmt.Errorf("unmapped statistics column %q", column)
		}
	}
	for _, column := range required {
		if !slices.Contains(columns, column) {
			return fmt.Errorf("missing statistics column %q", column)
		}
	}
	return rows.Err()
}
