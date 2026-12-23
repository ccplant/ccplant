package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqlpool"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
)

type statisticsMigrationSource struct {
	url, token string
	tables     []string
}

func (o kvStoreMigrateOptions) migrateDatabase(cmd *cobra.Command, primary, secondary migrationStoreConfig) error {
	if (primary.backend != "libsql" && primary.backend != "libsql-encrypted") || secondary.backend != "postgres-encrypted" {
		return errors.New("database mode requires libSQL to postgres-encrypted")
	}
	if o.overwrite || o.reconcile || o.deleteExtraneous || cmd.Flags().Changed("namespace") || o.destinationNamespace != "" || o.output != "text" {
		return errors.New("database mode uses all namespaces and requires text output")
	}
	if !o.dryRun && !o.writersStopped {
		return errors.New("stop writers to all source and destination databases, then pass --writers-stopped")
	}
	if primary.databaseURL == "" || secondary.databaseURL == "" {
		return errors.New("source and destination database URLs are required")
	}
	ctx := cmd.Context()
	source, err := kvstore.OpenLibSQLMigrationSource(primary.databaseURL, primary.authToken)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	statsSources := []statisticsMigrationSource{
		{o.usageSourceURL, o.usageSourceToken, []string{repositories.UsageMigrationTable}},
		{o.sessionCountSourceURL, o.sessionCountSourceToken, []string{repositories.SessionDimensionsMigrationTable, repositories.SessionEventsMigrationTable}},
	}
	var statsTables []string
	for _, item := range statsSources {
		statsTables = append(statsTables, item.tables...)
	}
	sourceDB, inventory, err := kvstore.InventoryDatabaseMigration(ctx, source, statsTables)
	if err != nil {
		return err
	}
	copySources := make(map[string]*sql.DB)
	for _, item := range statsSources {
		db := sourceDB
		tables := inventory
		if item.url != "" && item.url != primary.databaseURL {
			db, err = libsqlpool.OpenReadOnly(item.url, item.token)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()
			tables, err = kvstore.MigrationTables(ctx, db)
			if err != nil {
				return err
			}
			for _, table := range tables {
				if !slices.Contains(statsTables, table) {
					return fmt.Errorf("unmapped table %q in statistics source", table)
				}
				if !slices.Contains(item.tables, table) {
					otherURL := o.usageSourceURL
					if table != repositories.UsageMigrationTable {
						otherURL = o.sessionCountSourceURL
					}
					if otherURL != item.url {
						return fmt.Errorf("statistics table %q is present in an unconfigured source", table)
					}
				}
			}
		}
		for _, table := range item.tables {
			present := slices.Contains(tables, table)
			if !present && item.url != "" {
				return fmt.Errorf("missing statistics table %q in configured source", table)
			}
			if db != sourceDB && present && slices.Contains(inventory, table) {
				return fmt.Errorf("multiple sources contain statistics table %q", table)
			}
			if present {
				copySources[table] = db
			}
		}
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "libSQL KV source inventory: %v\n", inventory)
	var selectedStats []string
	for _, table := range statsTables {
		if copySources[table] != nil {
			selectedStats = append(selectedStats, table)
		}
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Statistics tables: %v\n", selectedStats)
	if (copySources[repositories.SessionDimensionsMigrationTable] == nil) != (copySources[repositories.SessionEventsMigrationTable] == nil) {
		return errors.New("both session count tables are required")
	}
	for _, table := range selectedStats {
		if err := repositories.ValidateStatisticsMigrationTable(ctx, copySources[table], table); err != nil {
			return fmt.Errorf("inspect %s: %w", table, err)
		}
	}
	if o.replaceDestination {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Destination mode: replace all KV rows and selected statistics rows")
	}
	if o.dryRun {
		return nil
	}
	source, err = encryptedMigrationDestination(ctx, source, backendRequiresEncryption(primary.backend), o.primaryEncryptionProvider, o.primaryEncryptionActiveKeyID, o.primaryEncryptionKMSRegion, o.primaryEncryptionKeysJSON, o.branchCacheMaxEntries)
	if err != nil {
		return fmt.Errorf("configure source encryption: %w", err)
	}
	conn, err := pgx.Connect(ctx, secondary.databaseURL)
	if err != nil {
		return fmt.Errorf("connect PostgreSQL for database migration: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var legacy bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass('agentapi_kv') IS NOT NULL OR to_regclass('agentapi_records') IS NOT NULL").Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		return errors.New("database mode requires a destination without legacy PostgreSQL tables")
	}
	destination, err := kvstore.NewPostgreSQLStore(ctx, secondary.databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = destination.Close() }()
	encrypted, err := encryptedMigrationDestination(ctx, destination, true, o.encryptionProvider, o.encryptionActiveKeyID, o.encryptionKMSRegion, o.encryptionKeysJSON, o.branchCacheMaxEntries)
	if err != nil {
		return fmt.Errorf("configure destination encryption: %w", err)
	}
	if err := repositories.InitializeStatisticsMigration(ctx, secondary.databaseURL, selectedStats); err != nil {
		return err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(694518391, 2)"); err != nil {
		return err
	}
	progress := func(table string, count int64) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Transferred %d row(s) from %s\n", count, table)
	}
	if err := kvstore.CopyDatabaseResources(ctx, tx, source, encrypted, inventory, o.replaceDestination, progress); err != nil {
		return err
	}
	for _, table := range selectedStats {
		count, err := repositories.CopyStatisticsTable(ctx, tx, copySources[table], table, o.replaceDestination)
		if err != nil {
			return fmt.Errorf("copy %s: %w", table, err)
		}
		progress(table, count)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), "Database migration committed")
	return err
}

func (o *kvStoreMigrateOptions) databaseFlags(command *cobra.Command) {
	flags := command.Flags()
	flags.StringVar(&o.mode, "mode", "records", "migration mode (records or database)")
	flags.BoolVar(&o.replaceDestination, "replace-destination", false, "replace all destination KV rows and selected statistics rows in database mode")
	flags.BoolVar(&o.writersStopped, "writers-stopped", false, "confirm that database mode has exclusive access to source and destination data")
	flags.StringVar(&o.usageSourceURL, "usage-source-url", os.Getenv("AGENTAPI_USAGE_DATABASE_URL"), "optional separate libSQL usage source")
	flags.StringVar(&o.usageSourceToken, "usage-source-token", os.Getenv("AGENTAPI_USAGE_AUTH_TOKEN"), "authentication token for the libSQL usage source")
	flags.StringVar(&o.sessionCountSourceURL, "session-count-source-url", os.Getenv("AGENTAPI_SESSION_COUNT_DATABASE_URL"), "optional separate libSQL session count source")
	flags.StringVar(&o.sessionCountSourceToken, "session-count-source-token", os.Getenv("AGENTAPI_SESSION_COUNT_AUTH_TOKEN"), "authentication token for the libSQL session count source")
}
