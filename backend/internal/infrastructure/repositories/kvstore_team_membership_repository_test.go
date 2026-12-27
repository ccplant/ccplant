package repositories

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKVStoreTeamMembershipRepositoryRecordNameIsDNS1123Safe(t *testing.T) {
	t.Parallel()
	repo := NewKVStoreTeamMembershipRepository(nil, "test")
	teamPrincipalID := "team-01M481XBB903JZEVSR3MGBKCCQ"

	name := repo.recordName(teamPrincipalID)

	require.Equal(t, "agentapi-team-membership-team-01m481xbb903jzevsr3mgbkccq", name)
	require.Empty(t, validation.IsDNS1123Subdomain(name))
}

func TestKVStoreTeamMembershipRepositoryPersistsAndRateLimitsSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	repo := NewKVStoreTeamMembershipRepository(store, "test")
	now := time.Now().UTC()

	leased, err := repo.AcquireSync(ctx, "team-01ARZ3NDEKTSV4RRFFQ69G5FAV", "operation-1", now)
	require.NoError(t, err)
	require.Equal(t, "operation-1", leased.OperationID)

	_, err = repo.AcquireSync(ctx, leased.TeamPrincipalID, "operation-2", now.Add(time.Second))
	require.ErrorIs(t, err, ports.ErrTeamSyncInProgress)

	snapshot := &entities.TeamMembershipSnapshot{
		TeamPrincipalID: leased.TeamPrincipalID,
		ExternalMembers: []entities.ExternalTeamMember{{ConnectionID: "github", GitHubUserID: 42, Login: "alice"}},
		Members:         []entities.TeamMember{{PrincipalID: "user-alice", Login: "alice"}},
		SyncedAt:        now.Add(2 * time.Second),
		SyncedBy:        "user-admin",
		SyncReason:      "manual",
	}
	require.NoError(t, repo.Replace(ctx, snapshot, "operation-1"))

	stored, found, err := repo.Get(ctx, leased.TeamPrincipalID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, int64(1), stored.Generation)
	require.Equal(t, "user-alice", stored.Members[0].PrincipalID)
	require.Empty(t, stored.OperationID)

	forAlice, err := repo.ListForPrincipal(ctx, "user-alice")
	require.NoError(t, err)
	require.Len(t, forAlice, 1)
	forBob, err := repo.ListForPrincipal(ctx, "user-bob")
	require.NoError(t, err)
	require.Empty(t, forBob)

	_, err = repo.AcquireSync(ctx, leased.TeamPrincipalID, "operation-3", now.Add(30*time.Second))
	require.ErrorIs(t, err, ports.ErrTeamSyncRateLimited)

	_, err = repo.AcquireSync(ctx, leased.TeamPrincipalID, "operation-4", now.Add(time.Minute))
	require.NoError(t, err)
}

func TestKVStoreTeamMembershipRepositoryRejectsStaleOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := NewKVStoreTeamMembershipRepository(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	now := time.Now().UTC()
	leased, err := repo.AcquireSync(ctx, "team-01ARZ3NDEKTSV4RRFFQ69G5FAV", "current", now)
	require.NoError(t, err)

	err = repo.Replace(ctx, &entities.TeamMembershipSnapshot{TeamPrincipalID: leased.TeamPrincipalID}, "stale")
	require.True(t, errors.Is(err, ports.ErrTeamSyncConflict))
}

func TestKVStoreTeamMembershipRepositoryUsesLibSQLDirectly(t *testing.T) {
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "memberships.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	repo := NewKVStoreTeamMembershipRepository(store, "test")

	leased, err := repo.AcquireSync(ctx, "team-01ARZ3NDEKTSV4RRFFQ69G5FAV", "operation-1", time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, "operation-1", leased.OperationID)

	listed, err := repo.List(ctx)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, leased.TeamPrincipalID, listed[0].TeamPrincipalID)
}

type membershipTeams struct {
	ports.TeamConfigRepository
	team *entities.TeamConfig
}

func (t membershipTeams) FindByTeamID(context.Context, string) (*entities.TeamConfig, error) {
	return t.team, nil
}

func TestMembershipDirectCASAndSyncIsolation(t *testing.T) {
	ctx := sandboxTestRequest(t)
	team := entities.NewTeamConfig("team-A", nil, nil)
	team.SetOwnerIDs([]string{"alice"})
	team.SetPrincipalID(team.TeamID())
	team.SetRevision("revision")
	teams := membershipTeams{team: team}
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "membership.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	repo := NewKVStoreTeamMembershipRepository(store, "test")
	s := &entities.TeamMembershipSnapshot{TeamPrincipalID: team.PrincipalID()}
	g, ok := auth.AuthorizeMembership[auth.MembershipAdd](ctx, team, s)
	require.True(t, ok)
	const id = "6768113a-de09-4c8c-a2da-d41d5adbb74f"
	change, ok := auth.BindMembershipChange(ctx, g, team, s, id, "member", 0)
	require.True(t, ok)
	team.SetRevision("replaced")
	require.ErrorIs(t, repo.Change(ctx, teams, team.TeamID(), change), ports.ErrTeamSyncConflict)
	team.SetRevision("revision")
	require.NoError(t, repo.Change(ctx, teams, team.TeamID(), change))
	require.ErrorIs(t, repo.Change(ctx, teams, team.TeamID(), change), ports.ErrTeamSyncConflict)
	leased, err := repo.AcquireSync(ctx, team.TeamID(), "sync", time.Now())
	require.NoError(t, err)
	snapshot := &entities.TeamMembershipSnapshot{TeamPrincipalID: team.TeamID(), SyncedAt: time.Now(), Direct: []entities.DirectTeamMember{{PrincipalID: id, Role: "admin"}}}
	require.NoError(t, repo.Replace(ctx, snapshot, leased.OperationID))
	list, err := repo.ListForPrincipal(ctx, id)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "member", list[0].DirectRole(id))
	require.Equal(t, int64(2), list[0].Generation)
}
