package controllers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type adminUsageRepository struct {
	query   entities.UsageQuery
	summary entities.UsageSummary
}

func (r *adminUsageRepository) InsertEvents(context.Context, []entities.UsageEvent) (entities.UsageInsertResult, error) {
	return entities.UsageInsertResult{}, nil
}

func (r *adminUsageRepository) Aggregate(_ context.Context, query entities.UsageQuery) (entities.UsageSummary, error) {
	r.query = query
	return r.summary, nil
}

func (r *adminUsageRepository) ListEvents(context.Context, entities.UsageQuery) ([]entities.UsageEvent, error) {
	return nil, nil
}

func (r *adminUsageRepository) Close() error { return nil }

func TestUsageControllerGetAdminAggregatesWithoutTenantDimensions(t *testing.T) {
	repo := &adminUsageRepository{summary: entities.UsageSummary{
		Events: 3, InputTokens: 120, OutputTokens: 30, CachedInputTokens: 20,
		ByModel:   []entities.UsageBreakdown{{Key: "model-a", Events: 3, InputTokens: 120}},
		BySession: []entities.UsageBreakdown{{Key: "private-session", Events: 3, InputTokens: 120}},
	}}
	controller := NewUsageController(repo, nil)
	e := echo.New()
	request := httptest.NewRequest("GET", "/admin/usage?from=2026-11-01T00:00:00Z&to=2026-12-01T00:00:00Z", nil)
	recorder := httptest.NewRecorder()

	ctx := e.NewContext(request, recorder)
	authenticateUsageAdmin(t, ctx)
	if err := controller.GetAdmin(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != 200 {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if repo.query.UserID != "" || repo.query.TeamID != "" || repo.query.SessionID != "" {
		t.Fatalf("tenant dimensions must be empty: %#v", repo.query)
	}
	if !repo.query.OmitSessionBreakdown {
		t.Fatal("admin aggregation must not query session breakdowns")
	}
	if repo.query.From == nil || repo.query.To == nil || !repo.query.From.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("range was not bound: %#v", repo.query)
	}

	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"by_session", "team_id", "user_id", "session_id"} {
		if _, exists := response[forbidden]; exists {
			t.Fatalf("response leaked %q: %s", forbidden, recorder.Body.String())
		}
	}
	if _, exists := response["by_model"]; !exists {
		t.Fatalf("response omitted model aggregate: %s", recorder.Body.String())
	}
}

func authenticateUsageAdmin(t *testing.T, c echo.Context) {
	t.Helper()
	u := entities.NewUser("admin", entities.UserTypeRegular, "admin")
	if err := u.SetRoles([]entities.Role{entities.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	authenticateShareTest(t, c, u)
}
