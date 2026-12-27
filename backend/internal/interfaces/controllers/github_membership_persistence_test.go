package controllers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type membershipSnapshotRepo struct {
	snapshots []*entities.TeamMembershipSnapshot
}

func (r *membershipSnapshotRepo) Get(context.Context, string) (*entities.TeamMembershipSnapshot, bool, error) {
	return nil, false, nil
}
func (r *membershipSnapshotRepo) List(context.Context) ([]*entities.TeamMembershipSnapshot, error) {
	return r.snapshots, nil
}
func (r *membershipSnapshotRepo) ListForPrincipal(_ context.Context, principalID string) ([]*entities.TeamMembershipSnapshot, error) {
	result := make([]*entities.TeamMembershipSnapshot, 0)
	for _, snapshot := range r.snapshots {
		for _, member := range snapshot.Members {
			if member.PrincipalID == principalID {
				result = append(result, snapshot)
				break
			}
		}
	}
	return result, nil
}
func (r *membershipSnapshotRepo) AcquireSync(context.Context, string, string, time.Time) (*entities.TeamMembershipSnapshot, error) {
	panic("not used")
}
func (r *membershipSnapshotRepo) Replace(context.Context, *entities.TeamMembershipSnapshot, string) error {
	panic("not used")
}
func (r *membershipSnapshotRepo) ReleaseSync(context.Context, string, string) error {
	panic("not used")
}
func (r *membershipSnapshotRepo) Delete(context.Context, *entities.TeamConfig, auth.TeamMutation) error {
	panic("not used")
}

func TestResolveTeamMembershipsUsesPersistedSnapshotAndLinkedIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "")
	require.NoError(t, controller.saveConnection(ctx, githubConnection{ID: "github", Enabled: true}, "", ""))
	identity := githubIdentity{ID: "identity-1", PrincipalID: "principal-1", ConnectionID: "github", GitHubUserID: 42, Login: "alice"}
	created, err := controller.linkIdentity(ctx, identity, "token-that-must-not-be-used", nil)
	require.NoError(t, err)
	require.True(t, created)
	controller.SetMembershipRepository(&membershipSnapshotRepo{snapshots: []*entities.TeamMembershipSnapshot{{
		SyncedAt:        time.Now().UTC(),
		TeamPrincipalID: "team-01ARZ3NDEKTSV4RRFFQ69G5FAV",
		ExternalMembers: []entities.ExternalTeamMember{{ConnectionID: "github", GitHubUserID: 42, Login: "alice", Sources: []entities.ExternalTeamRef{{ConnectionID: "github", Organization: "acme", TeamSlug: "platform"}}}},
		Members:         []entities.TeamMember{{PrincipalID: "principal-1", Login: "alice", Sources: []entities.ExternalIdentityRef{{ConnectionID: "github", GitHubUserID: 42}}}},
	}}})
	client.ClearActions()

	memberships, linked, err := controller.ResolveTeamMemberships(ctx, "principal-1")
	require.NoError(t, err)
	require.True(t, linked)
	require.Len(t, memberships, 1)
	require.Equal(t, "acme", memberships[0].Organization)
	require.Equal(t, "platform", memberships[0].TeamSlug)
	for _, action := range client.Actions() {
		require.NotEqual(t, "list", action.GetVerb(), "authentication must not list every identity or principal")
	}

	require.NoError(t, controller.client.CoreV1().Secrets("test").Delete(ctx, identitySecretName("github", 42), metav1.DeleteOptions{}))
	memberships, _, err = controller.ResolveTeamMemberships(ctx, "principal-1")
	require.NoError(t, err)
	require.Empty(t, memberships, "unlinking the identity must revoke persisted membership")
}

func TestPrincipalForExternalIdentityUsesExistingBuiltInOAuthPrincipal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	principal, err := controller.getOrCreatePrincipal(ctx, "github:42")
	require.NoError(t, err)

	got, found, err := controller.PrincipalForExternalIdentity(ctx, "", 42)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, principal.ID, got)

	_, found, err = controller.PrincipalForExternalIdentity(ctx, "", 99)
	require.NoError(t, err)
	require.False(t, found)
	_, err = controller.loadPrincipal(ctx, "github:99")
	require.Error(t, err, "sync must not create principals for unknown GitHub members")
}

func TestResolveTeamMembershipsForBuiltInOAuthUser(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	principal, err := controller.getOrCreatePrincipal(ctx, "github:42")
	require.NoError(t, err)
	controller.SetMembershipRepository(&membershipSnapshotRepo{snapshots: []*entities.TeamMembershipSnapshot{{
		SyncedAt:        time.Now().UTC(),
		ExternalMembers: []entities.ExternalTeamMember{{GitHubUserID: 42, Sources: []entities.ExternalTeamRef{{Organization: "acme", TeamSlug: "platform"}}}},
		Members:         []entities.TeamMember{{PrincipalID: principal.ID, Sources: []entities.ExternalIdentityRef{{GitHubUserID: 42}}}},
	}}})

	memberships, linked, err := controller.ResolveTeamMembershipsForGitHubUser(ctx, 42)
	require.NoError(t, err)
	require.True(t, linked)
	require.Equal(t, []auth.GitHubTeamMembership{{Organization: "acme", TeamSlug: "platform"}}, memberships)
}

func TestResolveTeamMembershipsForBuiltInOAuthUserFallsBackWithoutSnapshotMembership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	_, err := controller.getOrCreatePrincipal(ctx, "github:42")
	require.NoError(t, err)
	controller.SetMembershipRepository(&membershipSnapshotRepo{})

	memberships, resolved, err := controller.ResolveTeamMembershipsForGitHubUser(ctx, 42)
	require.NoError(t, err)
	require.False(t, resolved, "live teams fetched by the built-in provider must be preserved until a snapshot contains memberships")
	require.Empty(t, memberships)
}

func TestResolveTeamMembershipsFallsBackForLinkedConnectionWithoutSnapshotMembership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	created, err := controller.linkIdentity(ctx, githubIdentity{
		ID: "identity-1", PrincipalID: "principal-1", ConnectionID: "ghes", GitHubUserID: 42, Login: "alice",
	}, "enterprise-token", nil)
	require.NoError(t, err)
	require.True(t, created)
	controller.SetMembershipRepository(&membershipSnapshotRepo{})

	memberships, resolved, err := controller.ResolveTeamMemberships(ctx, "principal-1")
	require.NoError(t, err)
	require.False(t, resolved, "live GHES teams must be preserved until a durable snapshot contains memberships")
	require.Empty(t, memberships)
}

func TestMembershipExpiryDoesNotRestoreSnapshotOnProviderFailure(t *testing.T) {
	now := time.Now()
	s := &entities.TeamMembershipSnapshot{SyncedAt: now, TeamPrincipalID: "team-a", Members: []entities.TeamMember{{PrincipalID: "alice", Sources: []entities.ExternalIdentityRef{{GitHubUserID: 42}}}}, ExternalMembers: []entities.ExternalTeamMember{{GitHubUserID: 42, Sources: []entities.ExternalTeamRef{{Organization: "org", TeamSlug: "dev"}}}}}
	require.True(t, s.Fresh(now.Add(5*time.Minute-time.Nanosecond)))
	require.False(t, s.Fresh(now.Add(5*time.Minute)))
	require.False(t, s.Fresh(now.Add(-time.Second)))
	s.SyncedAt = now.Add(-5 * time.Minute)
	client := fake.NewSimpleClientset()
	client.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, context.DeadlineExceeded })
	c := NewGitHubConnectionsController(client, "test", "")
	c.SetMembershipRepository(&membershipSnapshotRepo{snapshots: []*entities.TeamMembershipSnapshot{s}})
	got, _, err := c.ResolveTeamMemberships(t.Context(), "alice")
	require.Error(t, err)
	require.Empty(t, got)
}
