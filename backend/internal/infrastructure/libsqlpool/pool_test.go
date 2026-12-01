package libsqlpool

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestConfigureRemotePool(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	Configure(db, "https://libsql.example")
	if got := db.Stats().MaxOpenConnections; got != RemoteMaxOpenConnections {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, RemoteMaxOpenConnections)
	}
}

func TestConfigureLocalPool(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	Configure(db, "file:///tmp/local.db")
	if got := db.Stats().MaxOpenConnections; got != LocalMaxOpenConnections {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, LocalMaxOpenConnections)
	}
}

func TestIsRemote(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"libsql://example.turso.io", true},
		{"https://libsql.example", true},
		{"http://libsql:8080", true},
		{"file:///tmp/local.db", false},
		{"/tmp/local.db", false},
	} {
		if got := IsRemote(tc.url); got != tc.want {
			t.Errorf("IsRemote(%q) = %t, want %t", tc.url, got, tc.want)
		}
	}
}
