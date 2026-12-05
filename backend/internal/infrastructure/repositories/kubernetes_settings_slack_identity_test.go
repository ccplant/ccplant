package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSlackChallengeConsumeIsSingleUse(t *testing.T) {
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	settings := entities.NewSettings("owner")
	settings.SetSlackChallenge(&entities.SlackIdentityChallenge{Lookup: "ABCDEFGH", WorkspaceID: "T1", Salt: "salt", Hash: "expected", ExpiresAt: time.Now().Add(time.Minute), AttemptsRemaining: 5})
	require.NoError(t, repo.Save(context.Background(), settings))

	identity := &entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now()}
	require.NoError(t, repo.CompareAndSetSlackChallenge(context.Background(), "owner", "expected", nil, identity))
	require.Error(t, repo.CompareAndSetSlackChallenge(context.Background(), "owner", "expected", nil, identity))
	stored, err := repo.FindByName(context.Background(), "owner")
	require.NoError(t, err)
	require.Nil(t, stored.SlackChallenge())
	require.Equal(t, "dm_verified", stored.SlackIdentity().Assurance)
	require.True(t, stored.SlackHomeChannelEnabled())
}

func TestVerifiedSlackIdentityHasOneGlobalOwner(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	for _, owner := range []string{"owner-a", "owner-b"} {
		settings := entities.NewSettings(owner)
		settings.SetSlackChallenge(&entities.SlackIdentityChallenge{Lookup: "ABCDEFGH", WorkspaceID: "T1", Salt: "salt", Hash: owner + "-hash", ExpiresAt: time.Now().Add(time.Minute), AttemptsRemaining: 5})
		require.NoError(t, repo.Save(ctx, settings))
	}
	identityA := &entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now()}
	require.NoError(t, repo.ClaimVerifiedSlackIdentity(ctx, "owner-a", "owner-a-hash", identityA))
	identityB := &entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified", VerifiedAt: time.Now()}
	require.Error(t, repo.ClaimVerifiedSlackIdentity(ctx, "owner-b", "owner-b-hash", identityB))
	owner, err := repo.ResolveVerifiedSlackIdentity(ctx, "managed", "T1", "U1")
	require.NoError(t, err)
	require.Equal(t, "owner-a", owner)

	require.NoError(t, repo.ReleaseSlackIdentity(ctx, "owner-a", identityA))
	require.NoError(t, repo.ClaimVerifiedSlackIdentity(ctx, "owner-b", "owner-b-hash", identityB))
	owner, err = repo.ResolveVerifiedSlackIdentity(ctx, "managed", "T1", "U1")
	require.NoError(t, err)
	require.Equal(t, "owner-b", owner)
}
