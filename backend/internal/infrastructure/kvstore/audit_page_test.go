package kvstore

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLibSQLAuditPageUsesStableIndexedCursor(t *testing.T) {
	ctx := t.Context()
	url := "file://" + filepath.Join(t.TempDir(), "audit.db")
	store, err := NewLibSQLStore(ctx, url, "")
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `INSERT INTO agentapi_extension_records(kind, namespace, key, version, value, updated_at)
		VALUES('secret', 'app', ?, 1, '{}', '2026-12-21T00:00:00Z')`, AuditKeyPrefix+"a")
	require.NoError(t, err)
	require.NoError(t, store.Close())

	store, err = NewLibSQLStore(ctx, url, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	insert := func(namespace, key, timestamp string) {
		t.Helper()
		_, err := store.db.ExecContext(ctx, `INSERT INTO agentapi_audit_events(namespace, key, version, value, updated_at)
			VALUES(?, ?, 1, '{}', ?)`, namespace, key, timestamp)
		require.NoError(t, err)
	}
	insert("app", AuditKeyPrefix+"b", "2026-12-21T00:00:00.001Z")
	insert("app", AuditKeyPrefix+"c", "2026-12-21T00:00:00.001Z")
	insert("other", AuditKeyPrefix+"d", "2026-12-21T00:00:00.002Z")
	_, err = store.Create(ctx, Record{Kind: KindSecret, Namespace: "app", Key: "secret-not-an-audit-event", Value: []byte(`{}`)})
	require.NoError(t, err)

	first, cursor, err := store.ListAuditPage(ctx, "app", "", 1)
	require.NoError(t, err)
	require.Len(t, first, 1)
	require.Equal(t, AuditKeyPrefix+"c", first[0].Key)
	require.NotEmpty(t, cursor)

	insert("app", AuditKeyPrefix+"new", "2026-12-21T00:00:00.004Z")
	second, next, err := store.ListAuditPage(ctx, "app", cursor, 2)
	require.NoError(t, err)
	require.Len(t, second, 2)
	require.Equal(t, AuditKeyPrefix+"b", second[0].Key)
	require.Equal(t, AuditKeyPrefix+"a", second[1].Key)
	require.Empty(t, next)
	_, _, err = store.ListAuditPage(ctx, "app", "bad cursor", 2)
	require.ErrorIs(t, err, ErrInvalidAuditCursor)

	rows, err := store.db.QueryContext(ctx, "EXPLAIN QUERY PLAN SELECT "+auditPageColumns+
		" FROM "+auditTable+" WHERE namespace = ? AND "+libSQLAuditTime+" <= ? AND ("+
		libSQLAuditTime+", key) < (?, ?) ORDER BY "+libSQLAuditTime+" DESC, key DESC LIMIT 2",
		"app", "2026-12-21T00:00:00.001", "2026-12-21T00:00:00.001", AuditKeyPrefix+"c")
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())
	description := strings.Join(plan, "\n")
	require.Contains(t, description, "agentapi_audit_events_order")
	require.Contains(t, description, "<expr><?")
	require.NotContains(t, description, "TEMP B-TREE")
}
