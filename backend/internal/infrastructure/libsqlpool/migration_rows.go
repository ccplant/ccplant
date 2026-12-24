package libsqlpool

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const migrationPageSize = 256

// MigrationRows reads a page completely before yielding any of it to COPY.
// The writers-stopped contract keeps the unique, non-null keys stable across
// queries. Table, columns and keys must be trusted SQL fragments.
func MigrationRows[T any](ctx context.Context, db *sql.DB, table, columns string, keys []string, scan func(*sql.Rows, []any) (T, error)) func() (T, bool, error) {
	keyCount := len(keys)
	keyColumns := strings.Join(keys, ", ")
	cursorColumns := make([]string, keyCount)
	for i, key := range keys {
		// The remote driver parses date-like TEXT values into time.Time.
		// Read cursor keys as bytes to preserve the exact SQLite ordering.
		cursorColumns[i] = "CAST(" + key + " AS BLOB)"
	}
	query := "SELECT " + columns + ", " + strings.Join(cursorColumns, ", ") + " FROM " + table
	order := fmt.Sprintf(" ORDER BY %s LIMIT %d", keyColumns, migrationPageSize)
	after := " WHERE (" + keyColumns + ") > (?" + strings.Repeat(", ?", keyCount-1) + ")"
	var cursor []any
	keyValues := make([]string, keyCount)
	keyTargets := make([]any, keyCount)
	for i := range keyTargets {
		keyTargets[i] = &keyValues[i]
	}
	var page []T
	var expected, read int64
	more := true
	readPage := func() error {
		pageQuery := query
		if cursor != nil {
			pageQuery += after
		}
		rows, err := db.QueryContext(ctx, pageQuery+order, cursor...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		page = make([]T, 0, migrationPageSize)
		for rows.Next() {
			item, err := scan(rows, keyTargets)
			if err != nil {
				return err
			}
			page = append(page, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		read += int64(len(page))
		more = len(page) == migrationPageSize
		if !more && cursor != nil && read != expected {
			return fmt.Errorf("read %d of %d rows from %s using migration keys", read, expected, table)
		}
		return rows.Close()
	}
	return func() (T, bool, error) {
		var zero T
		if len(page) == 0 && more {
			if err := readPage(); err != nil {
				return zero, false, err
			}
			// A legacy table without the expected uniqueness can otherwise
			// lose rows if duplicate keys straddle a page boundary.
			if cursor == nil && more {
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&expected); err != nil {
					return zero, false, err
				}
			}
			cursor = make([]any, keyCount)
			for i, key := range keyValues {
				cursor[i] = key
			}
		}
		if len(page) == 0 {
			return zero, false, nil
		}
		item := page[0]
		page[0] = zero
		page = page[1:]
		return item, true, nil
	}
}
