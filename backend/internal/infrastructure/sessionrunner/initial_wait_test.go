package sessionrunner

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
)

func TestInitialClaimDeadline(t *testing.T) {
	ctx := t.Context()
	s := NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "r", ManagerID: "A", Pool: "pool"}))
	for _, a := range []*core.Allocation{{SessionID: "expired"}, {SessionID: "retry", Attempts: 1, Generation: 2}} {
		a.Pool = "pool"
		a.AuthorizedManagerIDs = []string{"A"}
		require.NoError(t, s.Enqueue(ctx, a))
		if a.SessionID == "expired" {
			now = now.Add(core.InitialClaimWait)
			_, ok, err := s.ClaimNext(testRunnerClaim(ctx, s, "r"), "pool", "r", time.Minute)
			require.NoError(t, err)
			require.False(t, ok)
		}
	}
	now = now.Add(core.InitialClaimWait)
	got, claimed, err := s.ClaimNext(testRunnerClaim(ctx, s, "r"), "pool", "r", time.Minute)
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, "retry", got.SessionID)
	expired, err := s.GetAllocation(ctx, "expired")
	require.NoError(t, err)
	require.Zero(t, expired.Attempts)
}
