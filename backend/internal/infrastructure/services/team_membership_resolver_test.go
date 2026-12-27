package services

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type memoryTeamConfigRepository struct {
	teams map[string]*entities.TeamConfig
}

type contextTeamConfigRepository struct {
	*memoryTeamConfigRepository
	contextValue any
}

type teamMembershipContextKey struct{}

func (r *contextTeamConfigRepository) ListRelevant(ctx context.Context, memberships []entities.GitHubTeamMembership, principalID string) ([]*entities.TeamConfig, error) {
	r.contextValue = ctx.Value(teamMembershipContextKey{})
	return r.memoryTeamConfigRepository.ListRelevant(ctx, memberships, principalID)
}

func (r *memoryTeamConfigRepository) Save(_ context.Context, team *entities.TeamConfig) error {
	if team.PrincipalID() == "" {
		id, err := entities.NewTeamPrincipalID()
		if err != nil {
			return err
		}
		team.SetPrincipalID(id)
	}
	r.teams[team.TeamID()] = team
	return nil
}
func (r *memoryTeamConfigRepository) FindByTeamID(_ context.Context, id string) (*entities.TeamConfig, error) {
	team, ok := r.teams[id]
	if !ok {
		return nil, errors.New("not found")
	}
	if team.PrincipalID() == "" {
		principalID, err := entities.NewTeamPrincipalID()
		if err != nil {
			return nil, err
		}
		team.SetPrincipalID(principalID)
	}
	return team, nil
}
func (r *memoryTeamConfigRepository) Delete(_ context.Context, id string) error {
	delete(r.teams, id)
	return nil
}
func (r *memoryTeamConfigRepository) Exists(_ context.Context, id string) (bool, error) {
	_, ok := r.teams[id]
	return ok, nil
}
func (r *memoryTeamConfigRepository) List(_ context.Context) ([]*entities.TeamConfig, error) {
	result := make([]*entities.TeamConfig, 0, len(r.teams))
	for _, team := range r.teams {
		result = append(result, team)
	}
	return result, nil
}
func (r *memoryTeamConfigRepository) ListRelevant(_ context.Context, memberships []entities.GitHubTeamMembership, principalID string) ([]*entities.TeamConfig, error) {
	result := make([]*entities.TeamConfig, 0)
	for _, team := range r.teams {
		if principalID != "" && team.IsOwner(principalID) {
			result = append(result, team)
			continue
		}
		for _, membership := range memberships {
			if team.TeamID() == strings.ToLower(membership.Organization+"/"+membership.TeamSlug) || matchesBinding(team.ExternalTeams(), "", membership.Organization, membership.TeamSlug) {
				result = append(result, team)
				break
			}
		}
	}
	return result, nil
}

func TestSimpleAuthServiceResolveTeamMembershipsPropagatesContext(t *testing.T) {
	repo := &contextTeamConfigRepository{memoryTeamConfigRepository: &memoryTeamConfigRepository{teams: map[string]*entities.TeamConfig{}}}
	service := NewSimpleAuthService()
	service.SetTeamMembershipResolver(repo, nil)
	user := entities.NewUser(entities.UserID("user-1"), entities.UserTypeRegular, "user-1")
	ctx := context.WithValue(context.Background(), teamMembershipContextKey{}, "request-context")

	require.NoError(t, service.ResolveTeamMemberships(ctx, user, nil))
	require.Equal(t, "request-context", repo.contextValue)
}

func TestSimpleAuthServiceAPIKeyRefreshesTeamOwnership(t *testing.T) {
	ctx := context.Background()
	repo := &memoryTeamConfigRepository{teams: map[string]*entities.TeamConfig{}}
	service := NewSimpleAuthService()
	service.SetTeamMembershipResolver(repo, nil)
	user := entities.NewUser("owner", entities.UserTypeRegular, "owner")
	service.AddUser(user)
	key, err := service.GenerateAPIKey(ctx, user.ID(), user.Permissions())
	require.NoError(t, err)

	team := entities.NewTeamConfig("created-team", nil, nil)
	team.SetOwnerIDs([]string{string(user.ID())})
	require.NoError(t, repo.Save(ctx, team))
	authenticated, err := service.ValidateAPIKey(ctx, key.Key)
	require.NoError(t, err)
	require.True(t, authenticated.IsMemberOfTeam(team.TeamID()))
	require.False(t, user.IsMemberOfTeam(team.TeamID()))

	// Simulate a login that had cached the team before it was deleted.
	user.SetResolvedTeamIDs([]string{team.TeamID()})
	require.NoError(t, repo.Delete(ctx, team.TeamID()))
	authenticated, err = service.ValidateAPIKey(ctx, key.Key)
	require.NoError(t, err)
	require.False(t, authenticated.IsMemberOfTeam(team.TeamID()))
}

func TestTeamMembershipResolverDiscoversLegacyTeamAndMapsSecondConnection(t *testing.T) {
	legacy := entities.NewTeamConfig("test/cc-users", nil, map[string]string{"KEEP_ME": "yes"})
	repo := &memoryTeamConfigRepository{teams: map[string]*entities.TeamConfig{"test/cc-users": legacy}}
	resolver := NewTeamMembershipResolver(repo, []config.TeamDiscoveryRule{{TeamPattern: "*/cc-users"}})

	teamIDs, resolved, err := resolver.Resolve(context.Background(), []entities.GitHubTeamMembership{{ConnectionID: "ghes", Organization: "test", TeamSlug: "cc-users"}})
	require.NoError(t, err)
	require.True(t, resolved)
	require.Equal(t, []string{"test/cc-users"}, teamIDs)
	require.Regexp(t, regexp.MustCompile(`^team-[0-9A-HJKMNP-TV-Z]{26}$`), legacy.PrincipalID())
	require.Equal(t, "yes", legacy.EnvVars()["KEEP_ME"])

	bindings := legacy.ExternalTeams()
	bindings = append(bindings, entities.ExternalTeamBinding{ConnectionID: "ghec", Organization: "myorg", TeamSlug: "test-cc-users", ManagedBy: "api"})
	legacy.SetExternalTeams(bindings)
	require.NoError(t, repo.Save(context.Background(), legacy))

	teamIDs, resolved, err = resolver.Resolve(context.Background(), []entities.GitHubTeamMembership{{ConnectionID: "ghec", Organization: "myorg", TeamSlug: "test-cc-users"}})
	require.NoError(t, err)
	require.True(t, resolved)
	sort.Strings(teamIDs)
	require.Equal(t, []string{"myorg/test-cc-users", "test/cc-users"}, teamIDs)
}

func TestTeamMembershipResolverMatchesBindingAcrossConnections(t *testing.T) {
	team := entities.NewTeamConfig("shared/team", nil, nil)
	team.SetExternalTeams([]entities.ExternalTeamBinding{{ConnectionID: "ghes", Organization: "example", TeamSlug: "developers", ManagedBy: "api"}})
	repo := &memoryTeamConfigRepository{teams: map[string]*entities.TeamConfig{"shared/team": team}}
	resolver := NewTeamMembershipResolver(repo, nil)

	teamIDs, resolved, err := resolver.Resolve(context.Background(), []entities.GitHubTeamMembership{{ConnectionID: "github-com", Organization: "example", TeamSlug: "developers"}})
	require.NoError(t, err)
	require.True(t, resolved)
	require.Equal(t, []string{"example/developers", "shared/team"}, teamIDs)
}

func TestTeamMembershipResolverPreservesUnmappedGitHubTeams(t *testing.T) {
	team := entities.NewTeamConfig("team-01ARZ3NDEKTSV4RRFFQ69G5FAV", nil, nil)
	team.SetPrincipalID(team.TeamID())
	team.SetExternalTeams([]entities.ExternalTeamBinding{{Organization: "example", TeamSlug: "mapped", ManagedBy: "api"}})
	repo := &memoryTeamConfigRepository{teams: map[string]*entities.TeamConfig{team.TeamID(): team}}
	resolver := NewTeamMembershipResolver(repo, nil)

	teamIDs, resolved, err := resolver.Resolve(context.Background(), []entities.GitHubTeamMembership{
		{Organization: "example", TeamSlug: "mapped"},
		{Organization: "takutaka-lab", TeamSlug: "developers"},
	})
	require.NoError(t, err)
	require.True(t, resolved)
	require.Equal(t, []string{"example/mapped", "takutaka-lab/developers", team.TeamID()}, teamIDs)
}

func TestTeamMembershipResolverIncludesOwnedTeam(t *testing.T) {
	team := entities.NewTeamConfig("team-01ARZ3NDEKTSV4RRFFQ69G5FAV", nil, nil)
	team.SetPrincipalID(team.TeamID())
	team.SetName("自由な名前")
	team.SetOwnerIDs([]string{"user-1"})
	repo := &memoryTeamConfigRepository{teams: map[string]*entities.TeamConfig{team.TeamID(): team}}
	resolver := NewTeamMembershipResolver(repo, nil)

	teamIDs, resolved, err := resolver.ResolveForPrincipal(context.Background(), nil, "user-1")
	require.NoError(t, err)
	require.True(t, resolved)
	require.Equal(t, []string{team.TeamID()}, teamIDs)
}

type membershipSource struct {
	direct []string
	err    error
}

func (m *membershipSource) ResolveTeamMemberships(context.Context, string) ([]auth.GitHubTeamMembership, bool, error) {
	return nil, false, nil
}
func (m *membershipSource) ApplicationMemberships(context.Context, string) ([]auth.GitHubTeamMembership, bool, error) {
	return []auth.GitHubTeamMembership{{Organization: "org", TeamSlug: "dev"}}, false, m.err
}
func (m *membershipSource) DirectTeamIDs(context.Context, string) ([]string, error) {
	return m.direct, nil
}

func TestMembershipAPIKeyRefreshAndDirectIsolation(t *testing.T) {
	service := NewSimpleAuthService()
	team := entities.NewTeamConfig("team-1", nil, nil)
	team.SetPrincipalID(team.TeamID())
	team.SetOwnerIDs([]string{"owner"})
	team.SetExternalTeams([]entities.ExternalTeamBinding{{Organization: "org", TeamSlug: "private"}})
	repo := &memoryTeamConfigRepository{teams: map[string]*entities.TeamConfig{team.TeamID(): team}}
	service.SetTeamMembershipResolver(repo, nil)
	source := &membershipSource{direct: []string{team.TeamID()}}
	service.SetGitHubMembershipResolver(source)
	token := entities.NewAPIToken("id", "fixture-membership", "fixture", "test", entities.APITokenScopeUser, "alice", "", entities.MembershipPermissions(), nil, "alice")
	require.NoError(t, service.LoadAPIToken(t.Context(), token))
	user, err := service.ValidateAPIKey(t.Context(), token.Secret())
	require.NoError(t, err)
	require.True(t, user.IsMemberOfTeam("team-1"))
	require.True(t, user.IsMemberOfTeam("org/dev"))
	require.False(t, user.IsMemberOfTeam("org/private"))
	source.err = context.DeadlineExceeded
	source.direct = nil
	current, err := service.ValidateAPIKey(t.Context(), token.Secret())
	require.NoError(t, err)
	require.False(t, current.IsMemberOfTeam("org/dev"))
	require.False(t, current.IsMemberOfTeam("team-1"))
	require.True(t, user.IsMemberOfTeam("team-1"))
}
