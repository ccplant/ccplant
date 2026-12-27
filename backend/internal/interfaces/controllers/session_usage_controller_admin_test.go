package controllers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type adminRuntimeRepository struct {
	query entities.SessionRuntimeQuery
}

func (r *adminRuntimeRepository) ListRuntimeEvents(_ context.Context, query entities.SessionRuntimeQuery) ([]entities.SessionStatusUsageEvent, error) {
	r.query = query
	return []entities.SessionStatusUsageEvent{
		{EventID: "one", SessionID: "private-session", PrincipalID: "private-team-principal", Status: "running", OccurredAt: query.From.Add(time.Hour)},
	}, nil
}

func (*adminRuntimeRepository) RuntimeCoverageStart(context.Context, string) (*time.Time, error) {
	return nil, nil
}

func (*adminRuntimeRepository) RuntimeCoverageStartAll(context.Context) (*time.Time, error) {
	return nil, nil
}

func TestAdminSessionRuntimeDashboardOmitsTenantDimensions(t *testing.T) {
	repository := &adminRuntimeRepository{}
	controller := NewSessionUsageController(repository, nil)
	controller.now = func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }
	e := echo.New()
	request := httptest.NewRequest("GET", "/admin/session-usage/dashboard?from=2026-12-01T00:00:00Z&to=2026-12-08T00:00:00Z&timezone=UTC", nil)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(request, recorder)

	authenticateUsageAdmin(t, ctx)
	require.NoError(t, controller.GetAdminDashboard(ctx))
	require.True(t, repository.query.AllPrincipals)
	require.Empty(t, repository.query.PrincipalID)

	var response map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.ElementsMatch(t, []string{"from", "to", "as_of", "is_partial", "timezone", "summary", "trend"}, mapKeys(response))
	require.NotContains(t, recorder.Body.String(), "private-session")
	require.NotContains(t, recorder.Body.String(), "private-team-principal")
	require.NotContains(t, recorder.Body.String(), "by_session")
	require.NotContains(t, recorder.Body.String(), "available_pools")
}

func mapKeys(values map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}
