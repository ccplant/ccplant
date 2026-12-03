// Package libsqldriver connects the server-only persistence boundary to the
// CGO-backed go-libsql driver.
package libsqldriver

import (
	"database/sql"
	"fmt"
	"net/url"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqlpool"
	_ "github.com/tursodatabase/go-libsql"
)

func init() {
	libsqlpool.RegisterRemoteOpener(openRemote)
}

func openRemote(databaseURL, authToken string) (*sql.DB, error) {
	dsn, err := remoteDSN(databaseURL, authToken)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("libsql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open remote libSQL database: %w", err)
	}
	return db, nil
}

func remoteDSN(databaseURL, authToken string) (string, error) {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return "", fmt.Errorf("parse libSQL database URL: %w", err)
	}
	if authToken != "" {
		query := u.Query()
		query.Set("authToken", authToken)
		u.RawQuery = query.Encode()
	}
	return u.String(), nil
}
