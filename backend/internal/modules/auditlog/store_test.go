package auditlog

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAppendReturnsKVConflict(t *testing.T) {
	store := NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "audit")
	event := Event{ID: uuid.NewString(), Kind: "executor", SessionID: uuid.NewString()}
	require.NoError(t, store.Append(t.Context(), event))
	require.ErrorIs(t, store.Append(t.Context(), event), kvstore.ErrConflict)
}
