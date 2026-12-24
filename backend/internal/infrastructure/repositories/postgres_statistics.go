package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqlpool"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

func openStatisticsDB(databaseURL, authToken string, postgres bool) (*sql.DB, error) {
	if postgres {
		return sql.Open("pgx", databaseURL)
	}
	return libsqlpool.Open(databaseURL, authToken)
}

// Queries are defined in the statistics repositories. Their only question
// marks are placeholders, and their insert statements end at VALUES.
func statisticsPostgresQuery(statement string) string {
	insert := strings.HasPrefix(statement, "INSERT OR IGNORE ")
	statement = strings.Replace(statement, "INSERT OR IGNORE ", "INSERT ", 1)
	var query strings.Builder
	for index, character := range strings.Split(statement, "?") {
		if index > 0 {
			fmt.Fprintf(&query, "$%d", index)
		}
		query.WriteString(character)
	}
	if insert {
		query.WriteString(" ON CONFLICT DO NOTHING")
	}
	return query.String()
}

func NewUsageRepository(ctx context.Context, databaseURL, authToken string) (portrepos.UsageRepository, error) {
	if strings.HasPrefix(databaseURL, "postgres://") || strings.HasPrefix(databaseURL, "postgresql://") {
		return openSQLUsageRepository(ctx, databaseURL, "", true)
	}
	return NewLibSQLUsageRepository(ctx, databaseURL, authToken)
}

func initializePostgresStatistics(ctx context.Context, db *sql.DB, statements []string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(694518391, 3)"); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize PostgreSQL statistics schema: %w", err)
		}
	}
	return tx.Commit()
}
