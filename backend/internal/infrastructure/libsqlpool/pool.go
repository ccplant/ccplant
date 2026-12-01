package libsqlpool

import (
	"database/sql"
	"strings"
	"time"
)

const (
	RemoteMaxOpenConnections = 16
	RemoteMaxIdleConnections = 16
	RemoteConnectionIdleTime = 8 * time.Second
	LocalMaxOpenConnections  = 8
)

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
