package repositories

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCleanupExpiredSharesPreservesActiveShares(t *testing.T) {
	repo := NewKubernetesShareRepository(fake.NewSimpleClientset(), "test")
	now := time.Now().UTC()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	data := &shareDataJSON{
		Shares: map[string]*shareJSON{
			"expired":   {Token: "expired", SessionID: "s1", ExpiresAt: &past},
			"active":    {Token: "active", SessionID: "s2", ExpiresAt: &future},
			"permanent": {Token: "permanent", SessionID: "s3"},
		},
		SessionToToken: map[string]string{"s1": "expired", "s2": "active", "s3": "permanent"},
	}
	require.NoError(t, repo.saveData(t.Context(), data))

	n, err := repo.CleanupExpired()
	require.NoError(t, err)
	require.Equal(t, 1, n)
	got, err := repo.loadData(t.Context())
	require.NoError(t, err)
	delete(data.Shares, "expired")
	delete(data.SessionToToken, "s1")
	require.Equal(t, data.Shares, got.Shares)
	require.Equal(t, data.SessionToToken, got.SessionToToken)
}
