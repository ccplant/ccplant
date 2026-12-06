package libsqlpool

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	RemoteMaxOpenConnections = 16
	RemoteMaxIdleConnections = 16
	RemoteConnectionIdleTime = 8 * time.Second
	LocalMaxOpenConnections  = 8
)

var (
	remoteOpenerMu sync.RWMutex
	remoteOpener   func(string, string) (*sql.DB, error)
)

// RegisterRemoteOpener installs the CGO-backed remote libSQL driver. It is
// called only by the ccplant-server dependency graph, keeping the ccplant CLI
// independent from go-libsql and CGO.
func RegisterRemoteOpener(opener func(string, string) (*sql.DB, error)) {
	remoteOpenerMu.Lock()
	defer remoteOpenerMu.Unlock()
	remoteOpener = opener
}

// Open creates a bounded database handle. Local file databases continue to
// use the pure-Go SQLite driver so tests and CLI maintenance commands work
// with CGO disabled; remote URLs require ccplant-server's registered driver.
func Open(databaseURL, authToken string) (*sql.DB, error) {
	if !IsRemote(databaseURL) {
		db, err := sql.Open("sqlite", databaseURL)
		if err != nil {
			return nil, fmt.Errorf("open local SQLite database: %w", err)
		}
		Configure(db, databaseURL)
		return db, nil
	}

	remoteOpenerMu.RLock()
	opener := remoteOpener
	remoteOpenerMu.RUnlock()
	if opener == nil {
		return nil, errors.New("remote libSQL requires the ccplant-server binary; use ccplant-server kv-store for maintenance operations")
	}
	db, err := opener(databaseURL, authToken)
	if err != nil {
		return nil, err
	}
	Configure(db, databaseURL)
	return db, nil
}

// Configure applies one connection policy to every libSQL database handle.
// Remote handles keep a bounded set of Hrana streams reusable. Their idle
// lifetime is shorter than libsql-server v0.24.32's ten-second stream expiry.
func Configure(db *sql.DB, databaseURL string) {
	if IsRemote(databaseURL) {
		db.SetMaxOpenConns(RemoteMaxOpenConnections)
		db.SetMaxIdleConns(RemoteMaxIdleConnections)
		db.SetConnMaxIdleTime(RemoteConnectionIdleTime)
		return
	}
	db.SetMaxOpenConns(LocalMaxOpenConnections)
}

func IsRemote(databaseURL string) bool {
	return strings.HasPrefix(databaseURL, "libsql://") ||
		strings.HasPrefix(databaseURL, "https://") ||
		strings.HasPrefix(databaseURL, "http://")
}
