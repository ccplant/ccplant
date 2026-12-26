package repositories

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSessionProfileVersionsRetainThreePreviousAndRollbackCreatesNewVersion(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSessionProfileRepository(fake.NewSimpleClientset(), "test")
	profile := entities.NewSessionProfile("profile", "v1", "alice")
	require.NoError(t, repo.create(ctx, profile, nil))

	for version := 2; version <= 5; version++ {
		loaded, err := repo.Get(ctx, profile.ID())
		require.NoError(t, err)
		loaded.SetName("v" + strconv.Itoa(version))
		require.NoError(t, repo.updateProfile(ctx, loaded, nil))
		require.Equal(t, version, loaded.Version())
	}

	versions, err := repo.ListVersions(ctx, profile.ID())
	require.NoError(t, err)
	require.Len(t, versions, 4)
	require.Equal(t, []int{5, 4, 3, 2}, []int{versions[0].Version(), versions[1].Version(), versions[2].Version(), versions[3].Version()})
	_, err = repo.GetVersion(ctx, profile.ID(), 1)
	require.Error(t, err)

	rolled, err := repo.rollback(ctx, profile.ID(), 2, nil)
	require.NoError(t, err)
	require.Equal(t, 6, rolled.Version())
	require.Equal(t, "v2", rolled.Name())

	versions, err = repo.ListVersions(ctx, profile.ID())
	require.NoError(t, err)
	require.Equal(t, []int{6, 5, 4, 3}, []int{versions[0].Version(), versions[1].Version(), versions[2].Version(), versions[3].Version()})
}

func TestSessionProfileOwnershipTransferDropsRestorableHistory(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSessionProfileRepository(fake.NewSimpleClientset(), "test")
	profile := entities.NewSessionProfile("profile", "private", "alice")
	require.NoError(t, repo.create(ctx, profile, nil))
	profile.SetName("current")
	require.NoError(t, repo.updateProfile(ctx, profile, nil))

	require.NoError(t, repo.transferOwnership(ctx, profile.ID(), portrepos.ResourceOwnership{
		Scope: entities.ScopeUser, OwnerID: "alice",
	}, portrepos.ResourceOwnership{
		Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team",
	}, nil))
	versions, err := repo.ListVersions(ctx, profile.ID())
	require.NoError(t, err)
	require.Len(t, versions, 1)
	require.Equal(t, entities.ScopeTeam, versions[0].Scope())
}

func TestDetachSettingsSecretUsesSettingsOwner(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSessionProfileRepository(fake.NewSimpleClientset(), "test")
	for _, id := range []string{"inheriting", "personal"} {
		profile := entities.NewSessionProfile(id, id, "alice")
		config := profile.Config()
		config.SetSecretIDs([]string{"remove", "keep"})
		if id == "inheriting" {
			config.SetSettingsTeamID("org/team")
		}
		profile.SetConfig(config)
		require.NoError(t, repo.create(ctx, profile, nil))
	}

	for range 2 {
		require.NoError(t, repo.detachSettingsSecret(ctx, "org/team", "remove"))
	}
	inheriting, err := repo.Get(ctx, "inheriting")
	require.NoError(t, err)
	inheritingConfig := inheriting.Config()
	require.Equal(t, []string{"keep"}, inheritingConfig.SecretIDs())
	require.Equal(t, 2, inheriting.Version())

	personal, err := repo.Get(ctx, "personal")
	require.NoError(t, err)
	personalConfig := personal.Config()
	require.Equal(t, []string{"remove", "keep"}, personalConfig.SecretIDs())
	require.Equal(t, 1, personal.Version())
}

func TestProfileWriteGrantRequiredAtRepository(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSessionProfileRepository(fake.NewSimpleClientset(), "test")
	profile := entities.NewSessionProfile("profile", "original", "alice")
	require.NoError(t, repo.create(ctx, profile, nil))
	profile.SetName("changed")
	require.ErrorIs(t, repo.Update(ctx, profile, auth.ProfileWriteGrant{}), kvstore.ErrAccessDenied)
	stored, err := repo.Get(ctx, profile.ID())
	require.NoError(t, err)
	require.Equal(t, "original", stored.Name())
	require.Equal(t, 1, stored.Version())
}

func TestSessionProfileMutationsRequireAuthenticatedRequest(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSessionProfileRepository(fake.NewSimpleClientset(), "test")
	profile := entities.NewSessionProfile("profile", "original", "alice")
	require.ErrorIs(t, repo.Create(ctx, profile, auth.ProfileCreateGrant{}), kvstore.ErrAccessDenied)
	require.NoError(t, repo.create(ctx, profile, nil))
	profile.SetName("current")
	require.NoError(t, repo.updateProfile(ctx, profile, nil))

	destination := entities.NewSessionProfile("copy", "copy", "alice")
	require.ErrorIs(t, repo.Copy(ctx, profile, destination, auth.ProfileCopyGrant{}), kvstore.ErrAccessDenied)
	from := portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}
	to := portrepos.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team"}
	require.ErrorIs(t, repo.TransferOwnership(ctx, profile.ID(), from, to, auth.ProfileTransferGrant{}), kvstore.ErrAccessDenied)
	require.ErrorIs(t, repo.DetachSettingsSecret(ctx, "alice", "secret", auth.ProfileSecretDetachGrant{}), kvstore.ErrAccessDenied)
	require.ErrorIs(t, repo.Delete(ctx, profile.ID(), auth.ProfileDeleteGrant{}), portrepos.ErrSessionProfileGraphConflict)
	_, err := repo.Rollback(ctx, profile.ID(), 1, auth.ProfileRollbackGrant{})
	require.ErrorIs(t, err, portrepos.ErrSessionProfileGraphConflict)

	stored, err := repo.Get(ctx, profile.ID())
	require.NoError(t, err)
	require.Equal(t, "current", stored.Name())
	require.Equal(t, 2, stored.Version())
}
