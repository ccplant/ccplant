package schedule

import (
	"context"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"k8s.io/client-go/kubernetes/fake"
	"net/http/httptest"
	"testing"
	"time"
)

func TestScheduleGrantBound(t *testing.T) {
	request := func(user string) echo.Context {
		c := echo.New().NewContext(httptest.NewRequest("PUT", "/schedules/id", nil), httptest.NewRecorder())
		c.SetParamNames("id")
		c.SetParamValues("id")
		setTestUser(c, user)
		return c
	}
	s := &Schedule{ID: "id", UserID: "alice"}
	c := request("alice")
	g, ok := permit[updateOp](c, s)
	require.True(t, ok)
	require.True(t, g.matches(c, s))
	require.False(t, g.matches(request("alice"), s))
	_, ok = permit[readOp](request("bob"), s)
	require.False(t, ok)
	s.ConfigVersion++
	require.False(t, g.matches(c, s))
	s.Scope = entities.ScopeTeam
	_, ok = permit[readOp](c, s)
	require.False(t, ok)
	s.TeamID = "other"
	_, ok = permit[triggerOp](c, s)
	require.False(t, ok)
}

type departedCreator struct{}

func (departedCreator) ScheduleTeams(context.Context, string) ([]string, error) {
	return nil, ErrExecutionUnavailable
}
func TestScheduleAdmissionOwnerAndConfiguration(t *testing.T) {
	ctx := context.Background()
	m := NewKubernetesManager(fake.NewSimpleClientset(), "default")
	m.refs.owners = departedCreator{}
	due := time.Now().Add(-time.Minute)
	s := &Schedule{ID: "job", Name: "job", UserID: "former", Scope: entities.ScopeTeam, TeamID: "team", ScheduledAt: &due, NextExecutionAt: &due, Status: ScheduleStatusActive, SessionConfig: SessionConfig{Params: &entities.SessionParams{Message: "stored"}}}
	require.NoError(t, m.Create(ctx, s))
	items, err := m.ClaimDueSchedules(ctx, time.Now(), time.Minute)
	require.NoError(t, err)
	require.Len(t, items, 1)
	p := items[0].PendingExecution
	claims := executiontoken.ExecutionClaims{ScheduleID: s.ID, ExecutionID: p.ExecutionID, SessionID: p.SessionID, UserID: s.UserID, TeamID: s.TeamID, Scope: s.Scope, Teams: []string{"team"}, ExpiresAt: p.ExpiresAt.Unix()}
	var req entities.StartRequest
	other := claims
	other.ScheduleProfileHash = "manual-only"
	require.Error(t, m.AdmitStart(ctx, other, &req))
	other = claims
	other.TeamID = "foreign"
	require.Error(t, m.AdmitStart(ctx, other, &req))
	other = claims
	other.Teams = []string{"foreign"}
	require.Error(t, m.AdmitStart(ctx, other, &req))
	req.Params = &entities.SessionParams{Message: "override"}
	require.NoError(t, m.AdmitStart(ctx, claims, &req))
	require.Equal(t, "stored", req.Params.Message)
	require.Error(t, m.AdmitStart(ctx, claims, &req))
	current, err := m.Get(ctx, s.ID)
	require.NoError(t, err)
	current.Name = "updated"
	require.NoError(t, m.Update(ctx, current))
	require.Error(t, m.FinalizeClaim(ctx, s.ID, p.ExecutionID, p.ExpiresAt.Unix(), ExecutionRecord{Status: "success", SessionID: p.SessionID}))
}

func TestScheduleChangedOrExpiredBeforeStart(t *testing.T) {
	ctx := context.Background()
	m := NewKubernetesManager(fake.NewSimpleClientset(), "default")
	due := time.Now().Add(-time.Minute)
	s := &Schedule{ID: "personal", Name: "job", UserID: "owner", ScheduledAt: &due, NextExecutionAt: &due, Status: ScheduleStatusActive, UserTeams: []string{"old"}}
	require.NoError(t, m.Create(ctx, s))
	items, err := m.ClaimDueSchedules(ctx, time.Now(), time.Minute)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Empty(t, items[0].UserTeams)
	p := items[0].PendingExecution
	claims := executiontoken.ExecutionClaims{ScheduleID: s.ID, ExecutionID: p.ExecutionID, SessionID: p.SessionID, UserID: s.UserID, Scope: s.GetScope(), ExpiresAt: p.ExpiresAt.Unix()}
	var req entities.StartRequest
	m.refs.owners = departedCreator{}
	claims.Teams = []string{"old"}
	require.ErrorIs(t, m.AdmitStart(ctx, claims, &req), ErrDispatchMembership)
	claims.Teams = nil
	m.refs.owners = nil
	current, err := m.Get(ctx, s.ID)
	require.NoError(t, err)
	current.Name = "changed"
	require.NoError(t, m.Update(ctx, current))
	require.Error(t, m.AdmitStart(ctx, claims, &req))
}

type slackMembershipFixture struct{ current []string }

func (f *slackMembershipFixture) ScheduleTeams(context.Context, string) ([]string, error) {
	return f.current, nil
}

func TestSlackBotDelegatesOnlyCurrentSelectedTeams(t *testing.T) {
	f := &slackMembershipFixture{current: []string{"kept", "unselected"}}
	m := &KubernetesManager{refs: references{owners: f}}
	b := entities.NewSlackBot("fixture", "fixture", "owner")
	b.SetTeams([]string{"old", "kept"})
	teams, ok := m.SlackBotTeams(t.Context(), b)
	require.True(t, ok)
	require.Equal(t, []string{"kept"}, teams)
	require.True(t, m.ValidateSlackBotDispatch(t.Context(), b, SessionConfig{}, teams))
	require.False(t, m.ValidateSlackBotDispatch(t.Context(), b, SessionConfig{}, []string{"unselected"}))
	f.current = nil
	require.False(t, m.ValidateSlackBotDispatch(t.Context(), b, SessionConfig{}, teams))
	b.SetOwnership(entities.ScopeTeam, "owner", "team")
	require.True(t, m.ValidateSlackBotDispatch(t.Context(), b, SessionConfig{}, []string{"team"}))
}
