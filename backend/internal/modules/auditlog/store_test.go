package auditlog

import (
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAppendReturnsKVConflict(t *testing.T) {
	store := NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "audit")
	event := Event{ID: uuid.NewString(), Kind: "executor", SessionID: uuid.NewString()}
	require.NoError(t, store.Append(t.Context(), event))
	require.ErrorIs(t, store.Append(t.Context(), event), kvstore.ErrConflict)
}

func TestAuditPageOmitsBashArgsUntilDetail(t *testing.T) {
	ctx := t.Context()
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "audit.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = backend.Close() })
	store := NewStore(backend, "audit")
	id, session := uuid.NewString(), uuid.NewString()
	args := []string{"bash", "-c", "echo audit-test"}
	require.NoError(t, store.Append(ctx, Event{
		ID: id, Kind: "executor", SessionID: session,
		Executor: &executorproxy.AuditEvent{Directory: "/workspace", Args: args},
	}))
	events, _, err := store.ListPage(ctx, "", 25)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "/workspace", events[0].Executor.Directory)
	require.Empty(t, events[0].Executor.Args)

	event, err := store.GetExecutor(ctx, session, id)
	require.NoError(t, err)
	require.Equal(t, args, event.Executor.Args)
}
