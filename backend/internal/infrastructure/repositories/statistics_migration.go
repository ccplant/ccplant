package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqlpool"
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
	columns, err := statisticsMigrationColumns(ctx, source, table)
	if err != nil {
		return 0, err
	}
	if err := kvstore.PrepareMigrationTable(ctx, tx, table, replace); err != nil {
		return 0, err
	}
	keys := []string{"event_id"}
	if table == SessionDimensionsMigrationTable {
		keys = []string{"pool", "principal_id"}
	}
	// libSQL's remote driver interprets date-like values in any TEXT column
	// as time.Time. Read text as bytes and pass the original text to PostgreSQL.
	projection := make([]string, len(columns))
	for i, column := range columns {
		switch column {
		case "input_tokens", "output_tokens", "cached_input_tokens", "cache_creation_tokens", "reasoning_tokens":
			projection[i] = column
		default:
			projection[i] = "CAST(" + column + " AS BLOB)"
		}
	}
	next := libsqlpool.MigrationRows(ctx, source, table, strings.Join(projection, ", "), keys, func(rows *sql.Rows, cursor []any) ([]any, error) {
		values := make([]any, len(columns))
		dest := make([]any, len(values), len(values)+len(cursor))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(append(dest, cursor...)...); err != nil {
			return nil, err
		}
		for i, value := range values {
			if data, ok := value.([]byte); ok {
				values[i] = string(data)
			}
		}
		return values, nil
	})
	stream := pgx.CopyFromFunc(func() ([]any, error) {
		values, _, err := next()
		return values, err
	})
	return tx.CopyFrom(ctx, pgx.Identifier{table}, columns, stream)
}

func ValidateStatisticsMigrationTable(ctx context.Context, source *sql.DB, table string) error {
	_, err := statisticsMigrationColumns(ctx, source, table)
	return err
}

func statisticsMigrationColumns(ctx context.Context, source *sql.DB, table string) ([]string, error) {
	required, known := statisticsRequiredColumns[table]
	if !known {
		return nil, fmt.Errorf("unmapped statistics table %q", table)
	}
	rows, err := source.QueryContext(ctx, "SELECT * FROM "+table+" LIMIT 0")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	for _, column := range columns {
		if !slices.Contains(required, column) && (table != UsageMigrationTable || !slices.Contains(usageOptionalColumns, column)) {
			return nil, fmt.Errorf("unmapped statistics column %q", column)
		}
	}
	for _, column := range required {
		if !slices.Contains(columns, column) {
			return nil, fmt.Errorf("missing statistics column %q", column)
		}
	}
	return columns, rows.Err()
}
