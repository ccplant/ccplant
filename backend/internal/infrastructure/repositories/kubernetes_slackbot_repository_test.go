package repositories

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	repoports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKubernetesSlackBotRepository_ListAllReturnsAllBots(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSlackBotRepository(fake.NewSimpleClientset(), "test-ns")

	userBot := entities.NewSlackBot("user-bot", "User Bot", "user-1")
	require.NoError(t, repo.Create(slackCreateContext(t, userBot), userBot))

	teamBot := entities.NewSlackBot("team-bot", "Team Bot", "user-2")
	teamBot.SetScope(entities.ScopeTeam)
	teamBot.SetTeamID("myorg/backend")
	require.NoError(t, repo.Create(slackCreateContext(t, teamBot), teamBot))

	bots, err := repo.ListAll(ctx)
	require.NoError(t, err)
	assert.Len(t, bots, 2)
	assert.ElementsMatch(t, []string{"user-bot", "team-bot"}, slackBotIDs(bots))
}

func TestKubernetesSlackBotRepository_ListUserFilterStillRestrictsTeamBots(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSlackBotRepository(fake.NewSimpleClientset(), "test-ns")

	userBot := entities.NewSlackBot("user-bot", "User Bot", "user-1")
	require.NoError(t, repo.Create(slackCreateContext(t, userBot), userBot))

	teamBot := entities.NewSlackBot("team-bot", "Team Bot", "user-2")
	teamBot.SetScope(entities.ScopeTeam)
	teamBot.SetTeamID("myorg/backend")
	require.NoError(t, repo.Create(slackCreateContext(t, teamBot), teamBot))

	bots, err := repo.List(ctx, repoports.SlackBotFilter{UserID: "user-1"})
	require.NoError(t, err)
	assert.Equal(t, []string{"user-bot"}, slackBotIDs(bots))
}

func TestKubernetesSlackBotRepository_PreservesSessionProfileID(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSlackBotRepository(fake.NewSimpleClientset(), "test-ns")

	bot := entities.NewSlackBot("profile-bot", "Profile Bot", "user-1")
	sessionConfig := entities.NewWebhookSessionConfig()
	sessionConfig.SetSessionProfileID("profile-slack")
	bot.SetSessionConfig(sessionConfig)
	require.NoError(t, repo.Create(slackCreateContext(t, bot), bot))

	loaded, err := repo.Get(ctx, "profile-bot")
	require.NoError(t, err)
	require.NotNil(t, loaded.SessionConfig())
	assert.Equal(t, "profile-slack", loaded.SessionConfig().SessionProfileID())
}

func slackBotIDs(bots []*entities.SlackBot) []string {
	ids := make([]string, 0, len(bots))
	for _, bot := range bots {
		ids = append(ids, bot.ID())
	}
	return ids
}

func TestSlackBotLegacyTeamsAreIgnored(t *testing.T) {
	repo := NewKubernetesSlackBotRepository(fake.NewSimpleClientset(), "test-ns")
	var record slackBotJSON
	if err := json.Unmarshal([]byte(`{"id":"bot","name":"bot","user_id":"owner","teams":["org/legacy"],"authorized_teams":["org/member"]}`), &record); err != nil {
		t.Fatal(err)
	}
	bot := repo.jsonToEntity(&record)
	if got := bot.Teams(); !slices.Equal(got, []string{"org/member"}) {
		t.Fatalf("loaded teams = %v", got)
	}
}

type slackTestActor struct {
	services.AuthService
	user *entities.User
}

func (a slackTestActor) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}
func slackActorContext(t *testing.T, id string, teams ...string) context.Context {
	t.Helper()
	user := entities.NewUser(entities.UserID(id), entities.UserTypeRegular, id)
	user.SetResolvedTeamIDs(teams)
	c := echo.New().NewContext(httptest.NewRequest("POST", "/slackbots", nil), httptest.NewRecorder())
	c.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, slackTestActor{user: user})(func(echo.Context) error { return nil })(c))
	return c.Request().Context()
}
func slackCreateContext(t *testing.T, b *entities.SlackBot) context.Context {
	ctx := slackActorContext(t, b.UserID(), b.TeamID())
	g, ok := auth.IssueSlackBot[auth.SlackBotCreate](ctx, b.ID(), b)
	require.True(t, ok)
	return g.Bind(ctx)
}
func TestSlackBotConcurrentWrites(t *testing.T) {
	repo := NewKubernetesSlackBotRepository(fake.NewSimpleClientset(), "test")
	bot := entities.NewSlackBot("fixture", "fixture", "alice")
	require.Error(t, repo.Create(t.Context(), bot))
	require.NoError(t, repo.Create(slackCreateContext(t, bot), bot))
	ctx := slackActorContext(t, "alice")
	update, ok := auth.IssueSlackBot[auth.SlackBotUpdate](ctx, bot.ID(), bot)
	require.True(t, ok)
	del, ok := auth.IssueSlackBot[auth.SlackBotDelete](ctx, bot.ID(), bot)
	require.True(t, ok)
	require.Error(t, repo.Delete(update.Bind(ctx), bot.ID()))
	require.Error(t, repo.Delete(del.Bind(slackActorContext(t, "alice")), bot.ID()))
	bot.SetName("changed")
	require.NoError(t, repo.Update(update.Bind(ctx), bot))
	require.Error(t, repo.Update(update.Bind(ctx), bot))
	require.Error(t, repo.Delete(del.Bind(ctx), bot.ID()))
	del, ok = auth.IssueSlackBot[auth.SlackBotDelete](ctx, bot.ID(), bot)
	require.True(t, ok)
	require.NoError(t, repo.Delete(del.Bind(ctx), bot.ID()))
	replacement := entities.NewSlackBot("fixture", "new", "alice")
	require.NoError(t, repo.Create(slackCreateContext(t, replacement), replacement))
	require.Error(t, repo.Delete(del.Bind(ctx), bot.ID()))
}

func TestSlackBotTransferDetachesSettingsAndRejectsRevokedGrant(t *testing.T) {
	repo := NewKubernetesSlackBotRepository(fake.NewSimpleClientset(), "test")
	bot := entities.NewSlackBot("bot", "fixture", "alice")
	bot.SetSettingsSecret("owner-local", "bot-token", "app-token")
	require.NoError(t, repo.Create(slackCreateContext(t, bot), bot))
	actor := slackActorContext(t, "alice", "team")
	ctx, cancel := context.WithCancel(actor)
	_, grant, err := auth.LoadSlackBot[auth.SlackBotTransfer](ctx, bot.ID(), repo.Get)
	require.NoError(t, err)
	from := repoports.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}
	to := repoports.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "team"}
	bound, ok := auth.BindSlackBotTransfer(ctx, grant, bot, to.Scope, to.OwnerID, to.TeamID)
	require.True(t, ok)
	cancel()
	require.Error(t, repo.TransferOwnership(bound, bot.ID(), from, to))
	_, grant, err = auth.LoadSlackBot[auth.SlackBotTransfer](actor, bot.ID(), repo.Get)
	require.NoError(t, err)
	bound, ok = auth.BindSlackBotTransfer(actor, grant, bot, to.Scope, to.OwnerID, to.TeamID)
	require.True(t, ok)
	require.NoError(t, repo.TransferOwnership(bound, bot.ID(), from, to))
	saved, _, err := auth.LoadSlackBot[auth.SlackBotRead](actor, bot.ID(), repo.Get)
	require.NoError(t, err)
	require.Empty(t, saved.SettingsSecretID())
	require.Equal(t, entities.SlackBotStatusPaused, saved.Status())
	_, _, err = auth.LoadSlackBot[auth.SlackBotRead](slackActorContext(t, "alice"), bot.ID(), repo.Get)
	require.ErrorIs(t, err, auth.ErrSlackBotDenied)
}
