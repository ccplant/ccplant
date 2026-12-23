package libsqlpool

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"modernc.org/sqlite"
)

var errFixtureStreamExpired = errors.New("STREAM_EXPIRED")

type expiringMigrationConnector struct {
	file string
	now  *time.Time
}

func (c expiringMigrationConnector) Driver() driver.Driver { return &sqlite.Driver{} }

func (c expiringMigrationConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.file)
	if err != nil {
		return nil, err
	}
	return &expiringMigrationConn{Conn: conn, now: c.now, lastRequest: *c.now}, nil
}

type expiringMigrationConn struct {
	driver.Conn
	now         *time.Time
	lastRequest time.Time
}

func (c *expiringMigrationConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.now.Sub(c.lastRequest) >= time.Second {
		return nil, errFixtureStreamExpired
	}
	c.lastRequest = *c.now
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func TestMigrationRowsCloseRemoteStreamBeforeSlowConsumer(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "source.db")
	local, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close() }()
	if _, err := local.ExecContext(ctx, `
CREATE TABLE first_table (namespace TEXT, key TEXT, PRIMARY KEY (namespace, key));
WITH RECURSIVE seq(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM seq WHERE n<599)
INSERT INTO first_table SELECT printf('%03d', n/100), printf('%03d', n%100) FROM seq;
CREATE TABLE next_table (key TEXT PRIMARY KEY);
INSERT INTO next_table VALUES ('next');`); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	remoteOpenerMu.Lock()
	previous := remoteOpener
	remoteOpenerMu.Unlock()
	t.Cleanup(func() { RegisterRemoteOpener(previous) })
	RegisterRemoteOpener(func(string, string) (*sql.DB, error) {
		return sql.OpenDB(expiringMigrationConnector{file: file, now: &now}), nil
	})
	const endpoint = "http://fixture.invalid"
	t.Run("normal pool reuses the expired stream", func(t *testing.T) {
		db, err := Open(endpoint, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		rows, err := db.QueryContext(ctx, "SELECT namespace, key FROM first_table")
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(12 * time.Second)
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, "SELECT key FROM next_table").Err(); !errors.Is(err, errFixtureStreamExpired) {
			t.Fatalf("expected STREAM_EXPIRED with the original pool, got %v", err)
		}
	})
	t.Run("migration pages and next table use fresh streams", func(t *testing.T) {
		db, err := OpenReadOnly(endpoint, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		next := MigrationRows(ctx, db, "first_table", "namespace, key", []string{"namespace", "key"}, func(rows *sql.Rows, keys []any) (int, error) {
			var namespace, key int
			err := rows.Scan(append([]any{&namespace, &key}, keys...)...)
			return namespace*100 + key, err
		})
		for expected := range 600 {
			item, ok, err := next()
			if err != nil || !ok || item != expected {
				t.Fatalf("row %d: got %d, present %t, error %v", expected, item, ok, err)
			}
			if expected%migrationPageSize == 0 {
				now = now.Add(12 * time.Second)
				if stats := db.Stats(); stats.OpenConnections != 0 {
					t.Errorf("page %d left a stream open", expected/migrationPageSize)
				}
			}
		}
		if _, ok, err := next(); ok || err != nil {
			t.Fatalf("expected end of first table, got row %t, error %v", ok, err)
		}
		var value string
		if err := db.QueryRowContext(ctx, "SELECT key FROM next_table").Scan(&value); err != nil || value != "next" {
			t.Fatalf("reading next table: value %q, error %v", value, err)
		}
	})
}

func TestMigrationRowsRejectsKeysThatWouldSkipRows(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, `
CREATE TABLE sample (key TEXT);
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<256)
INSERT INTO sample SELECT printf('%03d', n) FROM seq;
INSERT INTO sample VALUES ('256');`); err != nil {
		t.Fatal(err)
	}
	next := MigrationRows(ctx, db, "sample", "key", []string{"key"}, func(rows *sql.Rows, keys []any) (string, error) {
		var value string
		err := rows.Scan(append([]any{&value}, keys...)...)
		return value, err
	})
	for range migrationPageSize {
		if _, ok, err := next(); err != nil || !ok {
			t.Fatalf("first page did not complete: %t, %v", ok, err)
		}
	}
	if _, ok, err := next(); ok || err == nil {
		t.Fatal("a duplicate key at the page boundary must fail the migration")
	}
}
