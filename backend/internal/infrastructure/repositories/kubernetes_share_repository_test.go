package repositories

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type shareSessionManager struct {
	ports.SessionManager
	err error
}

func (m shareSessionManager) DeleteSession(string) error { return m.err }

func TestLegacyShareCleanup(t *testing.T) {
	ctx := context.Background()
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: ShareConfigMapName, Namespace: "test"}, Data: map[string]string{
		ShareConfigMapDataKey: `{"shares":{"legacy":{"token":"legacy","session_id":"s"},"expired":{"token":"expired","session_id":"s","expires_at":"2000-01-01T00:00:00Z"}},"session_to_token":{"s":"legacy"}}`,
	}}
	repo := NewKubernetesShareRepository(fake.NewSimpleClientset(cm), "test")
	req := httptest.NewRequest("GET", "/s/legacy/messages", nil)
	grant, ok := auth.AuthorizeLegacyShare(req, "legacy")
	require.True(t, ok)
	_, err := repo.FindByToken(req.Clone(ctx), "legacy", grant)
	require.Error(t, err)
	n, err := repo.CleanupExpired()
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Error(t, repo.CleanupSession(ports.DeletedSession{}))
	require.Error(t, ports.DeleteSessionAndShare(shareSessionManager{err: errors.New("not deleted")}, repo, "s"))
	row, err := repo.FindByToken(req, "legacy", grant)
	require.NoError(t, err)
	require.Equal(t, "s", row.SessionID())
	require.False(t, row.IsExpiredAt(time.Now()))
	require.NoError(t, ports.DeleteSessionAndShare(shareSessionManager{}, repo, "s"))
	_, err = repo.FindByToken(req, "legacy", grant)
	require.Error(t, err)
}
