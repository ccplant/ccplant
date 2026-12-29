package slackbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

// --- Mock SlackBot repository ---

type mockSlackBotRepository struct {
	bots         map[string]*entities.SlackBot
	errOn        string // if set, returns error for this method
	listAllCalls int
}

func newMockSlackBotRepository() *mockSlackBotRepository {
	return &mockSlackBotRepository{bots: make(map[string]*entities.SlackBot)}
}

func (r *mockSlackBotRepository) Create(_ context.Context, bot *entities.SlackBot) error {
	if r.errOn == "Create" {
		return errors.New("storage error")
	}
	r.bots[bot.ID()] = bot
	return nil
}

func (r *mockSlackBotRepository) Get(_ context.Context, id string) (*entities.SlackBot, error) {
	if r.errOn == "Get" {
		return nil, errors.New("storage error")
	}
	bot, ok := r.bots[id]
	if !ok {
		return nil, entities.ErrSlackBotNotFound{ID: id}
	}
	return bot, nil
}

func (r *mockSlackBotRepository) List(_ context.Context, filter portrepos.SlackBotFilter) ([]*entities.SlackBot, error) {
	if r.errOn == "List" {
		return nil, errors.New("storage error")
	}
	var result []*entities.SlackBot
	listAll := filter.UserID == "" &&
		len(filter.TeamIDs) == 0 &&
		filter.Status == "" &&
		filter.Scope == "" &&
		filter.TeamID == ""
	for _, bot := range r.bots {
		if listAll {
			result = append(result, bot)
			continue
		}

		accessible := false
		if bot.Scope() == entities.ScopeTeam && len(filter.TeamIDs) > 0 {
			for _, teamID := range filter.TeamIDs {
				if bot.TeamID() == teamID {
					accessible = true
					break
				}
			}
			if !accessible && filter.UserID != "" && bot.UserID() == filter.UserID {
				accessible = true
			}
		} else {
			if filter.UserID == "" || bot.UserID() == filter.UserID {
				accessible = true
			}
		}
		if !accessible {
			continue
		}
		// Apply additional explicit filters (mirrors KubernetesSlackBotRepository.List)
		if filter.Status != "" && bot.Status() != filter.Status {
			continue
		}
		if filter.Scope != "" && bot.Scope() != filter.Scope {
			continue
		}
		if filter.TeamID != "" && bot.TeamID() != filter.TeamID {
			continue
		}
		result = append(result, bot)
	}
	return result, nil
}

func (r *mockSlackBotRepository) ListAll(_ context.Context) ([]*entities.SlackBot, error) {
	r.listAllCalls++
	if r.errOn == "ListAll" {
		return nil, errors.New("storage error")
	}
	result := make([]*entities.SlackBot, 0, len(r.bots))
	for _, bot := range r.bots {
		result = append(result, bot)
	}
	return result, nil
}

func (r *mockSlackBotRepository) Update(_ context.Context, bot *entities.SlackBot) error {
	if r.errOn == "Update" {
		return errors.New("storage error")
	}
	if _, ok := r.bots[bot.ID()]; !ok {
		return entities.ErrSlackBotNotFound{ID: bot.ID()}
	}
	r.bots[bot.ID()] = bot
	return nil
}

func (r *mockSlackBotRepository) Delete(_ context.Context, id string) error {
	if r.errOn == "Delete" {
		return errors.New("storage error")
	}
	if _, ok := r.bots[id]; !ok {
		return entities.ErrSlackBotNotFound{ID: id}
	}
	delete(r.bots, id)
	return nil
}

// --- Test helpers ---

func makeSlackBotEchoContext(t *testing.T, method, path string, body interface{}, userID string) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	return makeSlackBotEchoContextWithTeams(t, method, path, body, userID, nil)
}

// makeSlackBotEchoContextWithTeams creates an echo context with user ID and team IDs set in auth context.
func makeSlackBotEchoContextWithTeams(t *testing.T, method, path string, body interface{}, userID string, teamIDs []string) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	e := echo.New()
	var reqBody *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		reqBody = bytes.NewReader(b)
	} else {
		reqBody = bytes.NewReader([]byte("{}"))
	}
	req := httptest.NewRequest(method, path, reqBody)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if userID != "" {
		user := entities.NewUser(entities.UserID(userID), entities.UserTypeAPIKey, userID)
		user.SetResolvedTeamIDs(teamIDs)
		authenticateBotFixture(t, c, user)
	}
	return c, rec
}

func TestSlackBotControllerSimulate(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "debug", "owner")
	bot.SetAllowedChannelNames([]string{"dev"})
	require.NoError(t, repo.Create(context.Background(), bot))
	controller := NewSlackBotController(repo)
	body := SlackBotSimulationRequest{ChannelName: "dev", Event: SlackEvent{Type: "app_mention", User: "U1", Channel: "C1", Text: "hello", Ts: "1.0"}}
	ctx, rec := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots/bot-1/simulate", body, "owner")
	ctx.SetParamNames("id")
	ctx.SetParamValues("bot-1")

	require.NoError(t, controller.SimulateSlackBot(ctx))
	assert.Equal(t, http.StatusOK, rec.Code)
	var response SlackBotSimulationResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.Equal(t, simulationDecisionCreateOrReuse, response.Decision)
	assert.True(t, response.DryRun)
}

func TestSlackBotControllerSimulateRejectsOtherOwner(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot-1", "debug", "owner")
	require.NoError(t, repo.Create(context.Background(), bot))
	controller := NewSlackBotController(repo)
	body := SlackBotSimulationRequest{Event: SlackEvent{Type: "message", User: "U1", Channel: "C1", Ts: "1.0"}}
	ctx, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots/bot-1/simulate", body, "other")
	ctx.SetParamNames("id")
	ctx.SetParamValues("bot-1")

	err := controller.SimulateSlackBot(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	assert.Equal(t, http.StatusForbidden, httpErr.Code)
}

// --- CreateSlackBot tests ---

func TestCreateSlackBot_Success(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	c, rec := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name: "My Bot",
	}, "user-1")

	err := controller.CreateSlackBot(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, rec.Code)

	var resp SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "My Bot", resp.Name)
	assert.Equal(t, "user-1", resp.UserID)
	assert.NotEmpty(t, resp.ID)
	assert.Equal(t, entities.SlackBotStatusActive, resp.Status)
}

func TestCreateSlackBot_PersonalFeaturesRequireDMVerification(t *testing.T) {
	repo := newMockSlackBotRepository()
	settingsRepo := &simulationSettingsRepo{settings: entities.NewSettings("user-1")}
	controller := NewSlackBotController(repo, settingsRepo)

	request := CreateSlackBotRequest{Name: "Personal Bot", PersonalFeaturesEnabled: true}
	c, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", request, "user-1")
	assertHTTPError(t, controller.CreateSlackBot(c), http.StatusConflict)

	settingsRepo.settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified",
	})
	c, rec := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", request, "user-1")
	require.NoError(t, controller.CreateSlackBot(c))
	assert.Equal(t, http.StatusCreated, rec.Code)
	var response SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.True(t, response.PersonalFeaturesEnabled)
}

func TestCreateSlackBot_PersonalFeaturesRejectTeamScope(t *testing.T) {
	settings := entities.NewSettings("user-1")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{
		ConnectionID: "managed", WorkspaceID: "T1", MemberID: "U1", Assurance: "dm_verified",
	})
	controller := NewSlackBotController(newMockSlackBotRepository(), &simulationSettingsRepo{settings: settings})

	teamRequest := CreateSlackBotRequest{Name: "Team Bot", Scope: entities.ScopeTeam, TeamID: "org/team", PersonalFeaturesEnabled: true}
	c, _ := makeSlackBotEchoContextWithTeams(t, http.MethodPost, "/slackbots", teamRequest, "user-1", []string{"org/team"})
	assertHTTPError(t, controller.CreateSlackBot(c), http.StatusBadRequest)
}

func TestCreateSlackBot_Paused(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	c, rec := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name:   "Paused Bot",
		Status: entities.SlackBotStatusPaused,
	}, "user-1")

	err := controller.CreateSlackBot(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, rec.Code)

	var resp SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, entities.SlackBotStatusPaused, resp.Status)
}

func TestCreateSlackBot_InvalidStatus(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	c, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name:   "Invalid Bot",
		Status: entities.SlackBotStatus("invalid"),
	}, "user-1")

	err := controller.CreateSlackBot(c)
	assertHTTPError(t, err, http.StatusBadRequest)
}

func TestCreateSlackBot_MissingName(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	c, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		// Name is missing
	}, "user-1")

	err := controller.CreateSlackBot(c)
	assertHTTPError(t, err, http.StatusBadRequest)
}

func TestCreateSlackBot_Unauthenticated(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	c, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name: "My Bot",
	}, "") // no user_id

	err := controller.CreateSlackBot(c)
	assertHTTPError(t, err, http.StatusUnauthorized)
}

type fixtureReferences struct{}

func (fixtureReferences) ValidateAutomation(_ context.Context, _ string, _ string, _ entities.ResourceScope, _ string, _, after schedule.SessionConfig, _ bool) ([]string, bool) {
	return nil, after.SessionProfileID == "profile-slack" && after.Params != nil && after.Params.Pool == "pool-a" && after.Params.ManagerID == "manager-a"
}

func TestCreateSlackBot_WithAllOptionalFields(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo, Connection{Name: "my-k8s-secret", Key: "xoxb-token"})
	controller.refs = fixtureReferences{}

	c, rec := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name:                "Full Bot",
		BotTokenSecretName:  "my-k8s-secret",
		BotTokenSecretKey:   "xoxb-token",
		AllowedEventTypes:   []string{"message", "app_mention"},
		AllowedChannelNames: []string{"dev-alerts"},
		MaxSessions:         5,
		SessionConfig: &SlackBotSessionConfig{
			InitialMessageTemplate: "Hello from Slack: {{.event.text}}",
			ReuseMessageTemplate:   "Continue: {{.event.text}}",
			Tags:                   map[string]string{"team": "engineering"},
			Environment:            map[string]string{"LOG_LEVEL": "debug"},
			SessionProfileID:       "profile-slack",
			Params:                 &SlackBotSessionParams{Pool: "pool-a", ManagerID: "manager-a"},
		},
	}, "user-1")

	err := controller.CreateSlackBot(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, rec.Code)

	var resp SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "Full Bot", resp.Name)
	assert.Equal(t, "my-k8s-secret", resp.BotTokenSecretName)
	assert.Equal(t, "xoxb-token", resp.BotTokenSecretKey)
	assert.Equal(t, []string{"message", "app_mention"}, resp.AllowedEventTypes)
	assert.Equal(t, []string{"dev-alerts"}, resp.AllowedChannelNames)
	assert.Equal(t, 5, resp.MaxSessions)
	require.NotNil(t, resp.SessionConfig)
	assert.Equal(t, "Hello from Slack: {{.event.text}}", resp.SessionConfig.InitialMessageTemplate)
	assert.Equal(t, "Continue: {{.event.text}}", resp.SessionConfig.ReuseMessageTemplate)
	assert.Equal(t, "engineering", resp.SessionConfig.Tags["team"])
	assert.Nil(t, resp.SessionConfig.Environment)
	assert.Equal(t, []string{"LOG_LEVEL"}, resp.SessionConfig.EnvironmentKeys)
	assert.Equal(t, "profile-slack", resp.SessionConfig.SessionProfileID)
	require.NotNil(t, resp.SessionConfig.Params)
	assert.Equal(t, "pool-a", resp.SessionConfig.Params.Pool)
	assert.Equal(t, "manager-a", resp.SessionConfig.Params.ManagerID)
}

func TestCreateSlackBot_WithTeamScope(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	c, rec := makeSlackBotEchoContextWithTeams(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name:   "Team Bot",
		Scope:  entities.ScopeTeam,
		TeamID: "myorg/backend",
	}, "user-1", []string{"myorg/backend"})

	err := controller.CreateSlackBot(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, rec.Code)

	var resp SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, string(entities.ScopeTeam), string(resp.Scope))
	assert.Equal(t, "myorg/backend", resp.TeamID)
}

func TestCreateSlackBot_StorageError(t *testing.T) {
	repo := newMockSlackBotRepository()
	repo.errOn = "Create"
	controller := NewSlackBotController(repo)

	c, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name: "My Bot",
	}, "user-1")

	err := controller.CreateSlackBot(c)
	assertHTTPError(t, err, http.StatusInternalServerError)
}

func TestCreateSlackBot_DefaultMaxSessions(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	c, rec := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name: "My Bot",
		// MaxSessions not set → should default to 10
	}, "user-1")

	err := controller.CreateSlackBot(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, rec.Code)

	var resp SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, 10, resp.MaxSessions)
}

func TestCreateSlackBotRejectsAmbiguousDefaultRoute(t *testing.T) {
	repo := newMockSlackBotRepository()
	existing := entities.NewSlackBot("existing", "Existing", "user-1")
	existing.SetAllowedChannelNames([]string{"general"})
	existing.SetAllowedUserIDs([]string{"U1"})
	repo.bots[existing.ID()] = existing
	controller := NewSlackBotController(repo)

	c, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name:                "Overlapping",
		AllowedChannelNames: []string{"#GENERAL"},
		AllowedUserIDs:      []string{"U1"},
	}, "user-1")

	err := controller.CreateSlackBot(c)
	assertHTTPError(t, err, http.StatusConflict)
}

func TestCreateSlackBotAllowsDisjointUsersInSameChannel(t *testing.T) {
	repo := newMockSlackBotRepository()
	existing := entities.NewSlackBot("existing", "Existing", "user-1")
	existing.SetAllowedChannelNames([]string{"general"})
	existing.SetAllowedUserIDs([]string{"U1"})
	repo.bots[existing.ID()] = existing
	controller := NewSlackBotController(repo)

	c, rec := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{
		Name:                "Disjoint",
		AllowedChannelNames: []string{"general"},
		AllowedUserIDs:      []string{"U2"},
	}, "user-1")

	require.NoError(t, controller.CreateSlackBot(c))
	assert.Equal(t, http.StatusCreated, rec.Code)
}

func TestUpdateSlackBotRejectsAmbiguousSharedSecretRoute(t *testing.T) {
	repo := newMockSlackBotRepository()
	for id, userID := range map[string]string{"bot-a": "U1", "bot-b": "U2"} {
		bot := entities.NewSlackBot(id, id, "user-1")
		bot.SetSettingsSecret("shared", "bot-token", "app-token")
		bot.SetAllowedChannelNames([]string{"general"})
		bot.SetAllowedUserIDs([]string{userID})
		repo.bots[id] = bot
	}
	controller := NewSlackBotController(repo)
	c, _ := makeSlackBotEchoContext(t, http.MethodPut, "/slackbots/bot-b", UpdateSlackBotRequest{
		AllowedUserIDs: []string{"U1"},
	}, "user-1")
	c.SetParamNames("id")
	c.SetParamValues("bot-b")

	err := controller.UpdateSlackBot(c)
	assertHTTPError(t, err, http.StatusConflict)
}

// --- ListSlackBots team visibility tests ---

// TestListSlackBots_TeamMemberSeesTeamBot verifies that a team member can see
// a team-scoped bot created by another user in the same team.
func TestListSlackBots_TeamMemberSeesTeamBot(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	// user-a creates a team-scoped bot for "myorg/backend"
	botID := "bot-team-123"
	teamBot := entities.NewSlackBot(botID, "Team Bot", "user-a")
	teamBot.SetScope(entities.ScopeTeam)
	teamBot.SetTeamID("myorg/backend")
	repo.bots[botID] = teamBot

	// user-b is a member of "myorg/backend" and lists bots
	c, rec := makeSlackBotEchoContextWithTeams(t, http.MethodGet, "/slackbots", nil, "user-b", []string{"myorg/backend"})
	err := controller.ListSlackBots(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var bots []SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bots))
	assert.Len(t, bots, 1, "team member should see the team-scoped bot created by another user")
	assert.Equal(t, botID, bots[0].ID)
}

// TestListSlackBots_NonTeamMemberCannotSeeTeamBot verifies that a user NOT in the team
// cannot see the team-scoped bot.
func TestListSlackBots_NonTeamMemberCannotSeeTeamBot(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	botID := "bot-team-456"
	teamBot := entities.NewSlackBot(botID, "Team Bot", "user-a")
	teamBot.SetScope(entities.ScopeTeam)
	teamBot.SetTeamID("myorg/backend")
	repo.bots[botID] = teamBot

	// user-c is NOT in "myorg/backend"
	c, rec := makeSlackBotEchoContextWithTeams(t, http.MethodGet, "/slackbots", nil, "user-c", []string{"myorg/frontend"})
	err := controller.ListSlackBots(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var bots []SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bots))
	assert.Len(t, bots, 0, "user not in the team should not see the team-scoped bot")
}

// TestListSlackBots_CreatorSeesOwnTeamBot verifies that the creator can see their team bot.
func TestListSlackBots_CreatorSeesOwnTeamBot(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	botID := "bot-team-789"
	teamBot := entities.NewSlackBot(botID, "Team Bot", "user-a")
	teamBot.SetScope(entities.ScopeTeam)
	teamBot.SetTeamID("myorg/backend")
	repo.bots[botID] = teamBot

	// user-a is the creator and is also a member of "myorg/backend"
	c, rec := makeSlackBotEchoContextWithTeams(t, http.MethodGet, "/slackbots", nil, "user-a", []string{"myorg/backend"})
	err := controller.ListSlackBots(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var bots []SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bots))
	assert.Len(t, bots, 1, "creator should see their own team-scoped bot")
}

// --- ListSlackBots query parameter filter tests ---

// makeSlackBotEchoContextWithQuery creates an echo context with query parameters in the URL.
func makeSlackBotEchoContextWithQuery(t *testing.T, path string, userID string, teamIDs []string) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, path, bytes.NewReader([]byte("{}")))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if userID != "" {
		user := entities.NewUser(entities.UserID(userID), entities.UserTypeAPIKey, userID)
		user.SetResolvedTeamIDs(teamIDs)
		authenticateBotFixture(t, c, user)
	}
	return c, rec
}

// TestListSlackBots_ScopeFilter verifies that the scope query parameter filters results correctly.
func TestListSlackBots_ScopeFilter(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	// Add a user-scoped bot and a team-scoped bot owned by the same user
	userBot := entities.NewSlackBot("bot-user-scope", "User Bot", "user-1")
	userBot.SetScope(entities.ScopeUser)
	repo.bots["bot-user-scope"] = userBot

	teamBot := entities.NewSlackBot("bot-team-scope", "Team Bot", "user-1")
	teamBot.SetScope(entities.ScopeTeam)
	teamBot.SetTeamID("myorg/backend")
	repo.bots["bot-team-scope"] = teamBot

	// Filter by scope=user — should only return the user-scoped bot
	c, rec := makeSlackBotEchoContextWithQuery(t, "/slackbots?scope=user", "user-1", []string{"myorg/backend"})
	err := controller.ListSlackBots(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var bots []SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bots))
	assert.Len(t, bots, 1, "scope=user should return only user-scoped bots")
	assert.Equal(t, "bot-user-scope", bots[0].ID)
}

// TestListSlackBots_TeamIDFilter verifies that the team_id query parameter filters results correctly.
func TestListSlackBots_TeamIDFilter(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	// Add two team-scoped bots for different teams
	backendBot := entities.NewSlackBot("bot-backend", "Backend Bot", "user-1")
	backendBot.SetScope(entities.ScopeTeam)
	backendBot.SetTeamID("myorg/backend")
	repo.bots["bot-backend"] = backendBot

	frontendBot := entities.NewSlackBot("bot-frontend", "Frontend Bot", "user-1")
	frontendBot.SetScope(entities.ScopeTeam)
	frontendBot.SetTeamID("myorg/frontend")
	repo.bots["bot-frontend"] = frontendBot

	// Filter by team_id=myorg/backend — should only return the backend bot
	c, rec := makeSlackBotEchoContextWithQuery(t, "/slackbots?team_id=myorg%2Fbackend", "user-1", []string{"myorg/backend", "myorg/frontend"})
	err := controller.ListSlackBots(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var bots []SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bots))
	assert.Len(t, bots, 1, "team_id filter should return only bots for that team")
	assert.Equal(t, "bot-backend", bots[0].ID)
}

// TestListSlackBots_StatusFilter verifies that the status query parameter filters results correctly.
func TestListSlackBots_StatusFilter(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	activeBot := entities.NewSlackBot("bot-active", "Active Bot", "user-1")
	activeBot.SetStatus(entities.SlackBotStatusActive)
	repo.bots["bot-active"] = activeBot

	pausedBot := entities.NewSlackBot("bot-paused", "Paused Bot", "user-1")
	pausedBot.SetStatus(entities.SlackBotStatusPaused)
	repo.bots["bot-paused"] = pausedBot

	// Filter by status=paused — should only return the paused bot
	c, rec := makeSlackBotEchoContextWithQuery(t, "/slackbots?status=paused", "user-1", nil)
	err := controller.ListSlackBots(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var bots []SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bots))
	assert.Len(t, bots, 1, "status filter should return only paused bots")
	assert.Equal(t, "bot-paused", bots[0].ID)
}

// --- UpdateSlackBot tests ---

func TestUpdateSlackBotRejectsUnknownStatusWithoutMutation(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)
	bot := entities.NewSlackBot("bot-status", "Test Bot", "user-1")
	repo.bots[bot.ID()] = bot

	c, _ := makeSlackBotEchoContext(t, http.MethodPut, "/slackbots/bot-status", map[string]string{"status": "unknown"}, "user-1")
	c.SetParamNames("id")
	c.SetParamValues(bot.ID())

	err := controller.UpdateSlackBot(c)
	assertHTTPError(t, err, http.StatusBadRequest)
	require.Equal(t, entities.SlackBotStatusActive, repo.bots[bot.ID()].Status())
}

func TestUpdateSlackBot_ClearBotTokenSecretName(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	// Create a bot with a custom bot_token_secret_name
	bot := entities.NewSlackBot("bot-1", "Test Bot", "user-1")
	bot.SetBotTokenSecretName("my-custom-secret")
	bot.SetBotTokenSecretKey("my-token-key")
	repo.bots["bot-1"] = bot

	// Update: clear bot_token_secret_name by passing empty string ""
	emptyStr := ""
	c, rec := makeSlackBotEchoContext(t, http.MethodPut, "/slackbots/bot-1", UpdateSlackBotRequest{
		BotTokenSecretName: &emptyStr,
		BotTokenSecretKey:  &emptyStr,
	}, "user-1")
	c.SetParamNames("id")
	c.SetParamValues("bot-1")

	err := controller.UpdateSlackBot(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var resp SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	// BotTokenSecretName should be cleared (empty means use global default)
	assert.Empty(t, resp.BotTokenSecretName, "bot_token_secret_name should be cleared")
	// BotTokenSecretKey returns "bot-token" as default even when cleared;
	// the important thing is BotTokenSecretName is empty so the global default is used.

	// Verify stored entity is cleared too
	stored, err := repo.Get(context.Background(), "bot-1")
	require.NoError(t, err)
	assert.Empty(t, stored.BotTokenSecretName(), "stored bot_token_secret_name should be empty")
}

func TestUpdateSlackBot_NilBotTokenSecretNameDoesNotClear(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)

	// Create a bot with a custom bot_token_secret_name
	bot := entities.NewSlackBot("bot-2", "Test Bot", "user-1")
	bot.SetBotTokenSecretName("my-custom-secret")
	repo.bots["bot-2"] = bot

	// Update: do not include bot_token_secret_name at all (nil = not provided)
	c, rec := makeSlackBotEchoContext(t, http.MethodPut, "/slackbots/bot-2", UpdateSlackBotRequest{
		Name: "Updated Name",
	}, "user-1")
	c.SetParamNames("id")
	c.SetParamValues("bot-2")

	err := controller.UpdateSlackBot(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	var resp SlackBotResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	// BotTokenSecretName should be preserved (not cleared)
	assert.Equal(t, "my-custom-secret", resp.BotTokenSecretName, "bot_token_secret_name should be preserved when not provided")
	assert.Equal(t, "Updated Name", resp.Name)
}

func TestSlackBotTeamsUsesAuthorizedMemberships(t *testing.T) {
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/slackbots", nil), httptest.NewRecorder())
	c.Set("authz_context", &auth.AuthorizationContext{
		TeamScope: auth.TeamScopeAuth{Teams: []string{"org/one", "org/two"}, IsAdmin: true},
	})

	teams, err := slackBotTeams(c, entities.ScopeUser, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"org/one", "org/two"}, teams)

	teams, err = slackBotTeams(c, entities.ScopeUser, []string{"org/two"})
	require.NoError(t, err)
	assert.Equal(t, []string{"org/two"}, teams)

	teams, err = slackBotTeams(c, entities.ScopeUser, []string{})
	require.NoError(t, err)
	assert.Empty(t, teams)

	_, err = slackBotTeams(c, entities.ScopeUser, []string{"org/one", "org/other"})
	assertHTTPError(t, err, http.StatusForbidden)
}

func TestWorkerSecretRegistrationDenied(t *testing.T) {
	repo := newMockSlackBotRepository()
	controller := NewSlackBotController(repo)
	name := "agentapi-worker-control"
	c, _ := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots", CreateSlackBotRequest{Name: "test", BotTokenSecretName: name}, "owner")
	var denied *echo.HTTPError
	require.ErrorAs(t, controller.CreateSlackBot(c), &denied)
	require.Equal(t, http.StatusForbidden, denied.Code)
	require.Empty(t, repo.bots)
	repo.bots["bot"] = entities.NewSlackBot("bot", "test", "owner")
	c, _ = makeSlackBotEchoContext(t, http.MethodPut, "/slackbots/bot", UpdateSlackBotRequest{BotTokenSecretName: &name}, "owner")
	c.SetParamNames("id")
	c.SetParamValues("bot")
	require.ErrorAs(t, controller.UpdateSlackBot(c), &denied)
	require.Equal(t, http.StatusForbidden, denied.Code)
	require.Empty(t, repo.bots["bot"].BotTokenSecretName())
	resolver := NewSlackChannelResolver(nil, "ns")
	_, err := resolver.GetBotToken(context.Background(), name, "bot-token")
	require.Error(t, err)
}

type botAuthFixture struct {
	services.AuthService
	user *entities.User
}

func (a botAuthFixture) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}
func authenticateBotFixture(t *testing.T, c echo.Context, user *entities.User) {
	t.Helper()
	c.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, botAuthFixture{user: user})(func(echo.Context) error { return nil })(c))
}

func TestSlackBotOperationIsolation(t *testing.T) {
	repo := newMockSlackBotRepository()
	bot := entities.NewSlackBot("bot", "fixture", "owner")
	bot.SetAllowedUserIDs([]string{"U1"})
	bot.SetSettingsSecret("existing", "bot-token", "app-token")
	require.NoError(t, repo.Create(context.Background(), bot))
	controller := NewSlackBotController(repo)
	actor := func(body any, perms ...entities.Permission) (echo.Context, *httptest.ResponseRecorder) {
		c, r := makeSlackBotEchoContext(t, http.MethodPut, "/slackbots/bot", body, "")
		u := entities.NewUser("owner", entities.UserTypeAPIKey, "owner")
		u.MarkNamedAPIToken()
		u.SetPermissions(perms)
		authenticateBotFixture(t, c, u)
		c.SetParamNames("id")
		c.SetParamValues("bot")
		return c, r
	}
	c, _ := actor(nil, entities.PermissionSessionCreate, entities.PermissionSessionRead)
	require.Error(t, controller.GetSlackBot(c))
	c, r := actor(nil, entities.PermissionSlackBotRead)
	require.NoError(t, controller.GetSlackBot(c))
	require.NotContains(t, r.Body.String(), "existing")
	require.NotContains(t, r.Body.String(), "U1")
	c, r = actor(nil, entities.PermissionSlackBotRead, entities.PermissionSlackBotIdentities)
	require.NoError(t, controller.GetSlackBot(c))
	require.Contains(t, r.Body.String(), "U1")
	require.NotContains(t, r.Body.String(), "existing")
	c, _ = actor(map[string]any{"allowed_user_ids": []string{"U2"}}, entities.PermissionSlackBotUpdate)
	require.Error(t, controller.UpdateSlackBot(c))
	c, _ = actor(map[string]any{"name": "renamed"}, entities.PermissionSlackBotUpdate)
	require.NoError(t, controller.UpdateSlackBot(c))
	got, err := repo.Get(context.Background(), "bot")
	require.NoError(t, err)
	require.Equal(t, "existing", got.SettingsSecretID())
	require.Equal(t, []string{"U1"}, got.AllowedUserIDs())
	c, _ = actor(map[string]any{"dry_run": false, "event": SlackEvent{Type: "app_mention", User: "U1", Channel: "C1", Ts: "1.0"}}, entities.PermissionSlackBotSimulate)
	require.Error(t, controller.SimulateSlackBot(c))
}

func TestSlackBotLaunchReferences(t *testing.T) {
	bot := entities.NewSlackBot("id", "test", "owner")
	cfg := entities.NewWebhookSessionConfig()
	cfg.SetParams(&entities.SessionParams{RepoFullName: "org/configured", Pool: "pool"})
	bot.SetSessionConfig(cfg)
	req := entities.StartRequest{Params: &entities.SessionParams{RepoFullName: "org/configured", Pool: "pool"}, Tags: map[string]string{"repository": "org/configured"}}
	require.True(t, MatchesLaunch(bot, req, false))
	req.Params.Pool = "other"
	require.False(t, MatchesLaunch(bot, req, false))
	req.Params.Pool = "pool"
	req.Params.RepoFullName = "org/other"
	require.False(t, MatchesLaunch(bot, req, false))
	req.Params.RepoFullName = "org/configured"
	req.Tags["repository"] = "org/other"
	require.False(t, MatchesLaunch(bot, req, false))
}

type simulationRouteFixture struct{ route *portrepos.SessionRoute }

func (f simulationRouteFixture) ListFiltered(context.Context, portrepos.SessionRouteFilter) ([]*portrepos.SessionRoute, error) {
	return []*portrepos.SessionRoute{f.route}, nil
}
func TestSlackBotOfflineThreadScope(t *testing.T) {
	bot := entities.NewSlackBot("bot", "test", "alice")
	bot.SetRevision("v1")
	bot.SetStatus(entities.SlackBotStatusPaused)
	bot.SetSettingsSecret("shared", "bot", "app")
	bot.SetAllowedUserIDs([]string{"U1", "U2"})
	repo := newMockSlackBotRepository()
	require.NoError(t, repo.Create(t.Context(), bot))
	tags := map[string]string{"slackbot_id": "bot", "slackbot_revision": "v1", "slack_delivery_transport": "worker-rpc-v1", "slack_member_id": "U1", "slack_thread_ts": "1.2", "slack_channel": "C", "slack_workspace_id": "T", "description": "private"}
	route := &portrepos.SessionRoute{SessionID: "session", UserID: "alice", Scope: "user", Tags: tags, Status: "active"}
	target := &simulationRepo{SlackBotRepository: repo, routes: simulationRouteFixture{route}, id: "bot", valid: func(b *entities.SlackBot) bool { return b.ID() == "bot" && b.Revision() == "v1" }}
	m := simulationSessionManager{target: target, execute: true}
	filter := entities.SessionFilter{SlackReplyMemberID: "U2", Tags: map[string]string{"slack_channel": "C", "slack_thread_ts": "1.2", "slack_workspace_id": "T"}}
	sessions, err := m.ListSessionsContext(t.Context(), filter)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.NotContains(t, sessions[0].Tags(), "description")
	for _, key := range []string{"slackbot_id", "slack_member_id", "slackbot_revision", "slack_channel", "slack_thread_ts", "slack_workspace_id"} {
		prev := tags[key]
		tags[key] = "foreign"
		sessions, err = m.ListSessionsContext(t.Context(), filter)
		require.NoError(t, err)
		require.Empty(t, sessions)
		tags[key] = prev
	}
	route.UserID = "other"
	sessions, err = m.ListSessionsContext(t.Context(), filter)
	require.NoError(t, err)
	require.Empty(t, sessions)
}

func TestSlackHomePickerRequiresIdentityPermission(t *testing.T) {
	repo := newMockSlackBotRepository()
	b := entities.NewSlackBot("bot", "fixture", "owner")
	b.SetStatus(entities.SlackBotStatusPaused)
	b.SetAllowedEventTypes([]string{"message"})
	require.NoError(t, repo.Create(t.Context(), b))
	settings := entities.NewSettings("owner")
	settings.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: "managed", Assurance: "dm_verified", WorkspaceID: "T1", MemberID: "U1"})
	sessions := &commandSessionManager{mockSessionManager: &mockSessionManager{}, summaries: []SlackSessionSummary{{ID: "live", Status: "running"}}}
	controller := NewSlackBotController(repo)
	controller.settingsRepo = &simulationSettingsRepo{settings: settings}
	controller.sessionManager = sessions
	picker := func(perms ...entities.Permission) SlackBotSimulationResponse {
		t.Helper()
		body := SlackBotSimulationRequest{DefaultConnection: true, BotUserID: "U-BOT", TeamID: "T1", Event: SlackEvent{Type: "message", Channel: "D1", ChannelType: "im", User: "U1", Ts: "1.2", Text: "sessions"}}
		c, r := makeSlackBotEchoContext(t, http.MethodPost, "/slackbots/bot/simulate", body, "")
		u := entities.NewUser("owner", entities.UserTypeAPIKey, "owner")
		u.MarkNamedAPIToken()
		u.SetPermissions(perms)
		authenticateBotFixture(t, c, u)
		c.SetParamNames("id")
		c.SetParamValues("bot")
		require.NoError(t, controller.SimulateSlackBot(c))
		var response SlackBotSimulationResponse
		require.NoError(t, json.Unmarshal(r.Body.Bytes(), &response))
		return response
	}
	denied := picker(entities.PermissionSlackBotSimulate)
	require.Equal(t, simulationDecisionIgnore, denied.Decision)
	require.Empty(t, denied.SideEffects)
	require.Empty(t, denied.BlockActions)
	require.Empty(t, sessions.listed)
	allowed := picker(entities.PermissionSlackBotSimulate, entities.PermissionSlackBotIdentities)
	require.Len(t, allowed.BlockActions, 1)
	require.Equal(t, "ccplant_attach_session", allowed.BlockActions[0].ActionID)
	require.Len(t, sessions.listed, 1)
	require.Equal(t, "slack-home:owner", sessions.listed[0].BotID)
}

type slackMigrationStore struct {
	*simulationSettingsRepo
	additions []entities.SecretSetting
}

func (s *slackMigrationStore) AppendSettingsSecrets(ctx context.Context, owner string, items []entities.SecretSetting, grants []auth.SettingsSecretGrant) error {
	if owner != "alice" || len(items) != 1 || len(grants) != 1 || !grants[0].Matches(ctx, owner, items[0].ID, entities.PermissionSettingsSecretCreate) {
		return echo.ErrForbidden
	}
	s.additions = append(s.additions, items...)
	return nil
}

func TestSlackBotSecretMigration(t *testing.T) {
	ctx, _ := makeSlackBotEchoContext(t, "PUT", "/slackbots/example", nil, "alice")
	store := &slackMigrationStore{simulationSettingsRepo: &simulationSettingsRepo{}}
	controller := &SlackBotController{settingsRepo: store}
	bot := entities.NewSlackBot("example", "Example", "alice")
	bot.SetBotToken("fixture-bot")
	bot.SetAppToken("fixture-app")
	require.NoError(t, controller.bindSlackTokens(ctx.Request().Context(), bot))
	require.NoError(t, controller.bindSlackTokens(ctx.Request().Context(), bot))
	require.Len(t, store.additions, 1)
	require.Equal(t, store.additions[0].ID, bot.SettingsSecretID())
	require.Equal(t, "fixture-bot", store.additions[0].Values[bot.SettingsBotTokenKey()])
	require.Equal(t, "fixture-app", store.additions[0].Values[bot.SettingsAppTokenKey()])
	require.Empty(t, bot.BotToken())
	require.Empty(t, bot.AppToken())
}
