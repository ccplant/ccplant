package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"
)

func TestScheduleLabelsRoundTripAndFilter(t *testing.T) {
	e := echo.New()
	manager := NewKubernetesManager(fake.NewSimpleClientset(), "default")
	handlers := NewHandlers(manager, nil, nil)
	body, err := json.Marshal(CreateScheduleRequest{
		Name: "Addon schedule", CronExpr: "0 9 * * *",
		Labels: map[string]string{"ccplant.io/addon": "review", "ccplant.io/addon-instance": "instance-1"},
	})
	require.NoError(t, err)
	create := e.NewContext(httptest.NewRequest(http.MethodPost, "/schedules", bytes.NewReader(body)), httptest.NewRecorder())
	create.Request().Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	setTestUser(create, "test-user")
	require.NoError(t, handlers.CreateSchedule(create))

	require.NoError(t, manager.Create(context.Background(), &Schedule{
		ID: "other", Name: "Other", UserID: "test-user", Status: ScheduleStatusActive,
		ScheduledAt: func() *time.Time { value := time.Now().Add(time.Hour); return &value }(),
		Labels:      map[string]string{"ccplant.io/addon": "other"},
	}))

	recorder := httptest.NewRecorder()
	list := e.NewContext(httptest.NewRequest(http.MethodGet, "/schedules?label=ccplant.io%2Faddon%3Dreview", nil), recorder)
	setTestUser(list, "test-user")
	require.NoError(t, handlers.ListSchedules(list))
	var response struct {
		Schedules []ScheduleResponse `json:"schedules"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Schedules, 1)
	require.Equal(t, "review", response.Schedules[0].Labels["ccplant.io/addon"])
}

func TestScheduleRejectsInvalidLabels(t *testing.T) {
	e := echo.New()
	handlers := NewHandlers(NewKubernetesManager(fake.NewSimpleClientset(), "default"), nil, nil)
	body := []byte(`{"name":"bad","cron_expr":"0 9 * * *","labels":{"bad key":"value"}}`)
	ctx := e.NewContext(httptest.NewRequest(http.MethodPost, "/schedules", bytes.NewReader(body)), httptest.NewRecorder())
	ctx.Request().Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	err := handlers.CreateSchedule(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code)
}
