package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestHandlers_TriggerScheduleReturnsAndPersistsCreationError(t *testing.T) {
	e := echo.New()
	manager := NewKubernetesManager(fake.NewSimpleClientset(), "default")
	sessionManager := newMockProxySessionManager()
	sessionManager.createErr = errors.New("no healthy runner is available")
	handlers := NewHandlers(manager, sessionManager, nil)
	now := time.Now()
	require.NoError(t, manager.Create(context.Background(), &Schedule{
		ID: "test-schedule", Name: "Test Schedule", UserID: "test-user",
		Status: ScheduleStatusActive, ScheduledAt: &now,
		SessionConfig: SessionConfig{Params: &entities.SessionParams{Message: "test"}},
	}))

	req := httptest.NewRequest(http.MethodPost, "/schedules/test-schedule/trigger", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues("test-schedule")
	setTestUser(c, "test-user")

	require.NoError(t, handlers.TriggerSchedule(c))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "no healthy runner is available")

	got, err := manager.Get(context.Background(), "test-schedule")
	require.NoError(t, err)
	require.Equal(t, 1, got.ExecutionCount)
	require.Equal(t, ScheduleStatusCompleted, got.Status)
	require.NotNil(t, got.LastExecution)
	require.NotEmpty(t, got.LastExecution.ExecutionID)
	require.Equal(t, "failed", got.LastExecution.Status)
	require.Equal(t, "no healthy runner is available", got.LastExecution.Error)
	require.Len(t, got.ExecutionHistory, 1)
}

type cancelOnCreateSessionManager struct {
	*mockProxySessionManager
	cancel context.CancelFunc
}

func (m cancelOnCreateSessionManager) CreateSession(ctx context.Context, id string, req *entities.RunServerRequest, payload []byte) (entities.Session, error) {
	m.cancel()
	return nil, ctx.Err()
}

type contextCheckingScheduleManager struct {
	*KubernetesManager
}

func (m contextCheckingScheduleManager) FinalizeClaim(ctx context.Context, id, executionID string, expiresUnix int64, record ExecutionRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("missing finalization deadline")
	}
	return m.KubernetesManager.FinalizeClaim(ctx, id, executionID, expiresUnix, record)
}

func TestHandlers_TriggerScheduleFinalizesAfterRequestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	manager := contextCheckingScheduleManager{NewKubernetesManager(fake.NewSimpleClientset(), "default")}
	handlers := NewHandlers(manager, cancelOnCreateSessionManager{newMockProxySessionManager(), cancel}, nil)
	now := time.Now()
	require.NoError(t, manager.Create(ctx, &Schedule{
		ID: "canceled-trigger", Name: "Canceled trigger", UserID: "test-user",
		Status: ScheduleStatusActive, ScheduledAt: &now,
	}))

	req := httptest.NewRequest(http.MethodPost, "/schedules/canceled-trigger/trigger", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues("canceled-trigger")
	setTestUser(c, "test-user")

	require.NoError(t, handlers.TriggerSchedule(c))
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)

	got, err := manager.Get(context.Background(), "canceled-trigger")
	require.NoError(t, err)
	require.Nil(t, got.PendingExecution)
	require.NotNil(t, got.LastExecution)
	require.Equal(t, "failed", got.LastExecution.Status)
	require.Equal(t, context.Canceled.Error(), got.LastExecution.Error)
}

func TestHandlers_TriggerScheduleReturnsAndPersistsRuntimeError(t *testing.T) {
	e := echo.New()
	manager := NewKubernetesManager(fake.NewSimpleClientset(), "default")
	sessionManager := newMockProxySessionManager()
	sessionManager.createStatus = entities.SessionStatusError
	sessionManager.statusMessage = "agentapi not ready: dial unix /tmp/ccplant/agent.sock: no such file or directory"
	handlers := NewHandlers(manager, sessionManager, nil).WithRuntimeReadiness(time.Second, time.Millisecond)
	now := time.Now()
	require.NoError(t, manager.Create(context.Background(), &Schedule{
		ID: "runtime-error", Name: "Runtime Error", UserID: "test-user",
		Status: ScheduleStatusActive, ScheduledAt: &now,
	}))

	req := httptest.NewRequest(http.MethodPost, "/schedules/runtime-error/trigger", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues("runtime-error")
	setTestUser(c, "test-user")

	require.NoError(t, handlers.TriggerSchedule(c))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "agent.sock")

	got, err := manager.Get(context.Background(), "runtime-error")
	require.NoError(t, err)
	require.Equal(t, ScheduleStatusCompleted, got.Status)
	require.NotNil(t, got.LastExecution)
	require.Equal(t, "failed", got.LastExecution.Status)
	require.Equal(t, sessionManager.statusMessage, got.LastExecution.Error)
	require.True(t, got.LastExecution.Retryable)

	// A known terminal runtime failure may be retried explicitly. It must reach
	// the runtime check again instead of being rejected as an unavailable
	// completed one-shot.
	retryReq := httptest.NewRequest(http.MethodPost, "/schedules/runtime-error/trigger", nil)
	retryRec := httptest.NewRecorder()
	retryContext := e.NewContext(retryReq, retryRec)
	retryContext.SetParamNames("id")
	retryContext.SetParamValues("runtime-error")
	setTestUser(retryContext, "test-user")
	require.NoError(t, handlers.TriggerSchedule(retryContext))
	require.Equal(t, http.StatusServiceUnavailable, retryRec.Code)
	require.Contains(t, retryRec.Body.String(), "agent.sock")

	got, err = manager.Get(context.Background(), "runtime-error")
	require.NoError(t, err)
	require.Equal(t, 2, got.ExecutionCount)
}

func TestHandlers_CreateSchedule(t *testing.T) {
	e := echo.New()
	client := fake.NewSimpleClientset()
	manager := NewKubernetesManager(client, "default")
	handlers := NewHandlers(manager, nil, nil)

	tests := []struct {
		name       string
		body       CreateScheduleRequest
		wantStatus int
	}{
		{
			name: "valid one-time schedule",
			body: CreateScheduleRequest{
				Name:        "Test Schedule",
				ScheduledAt: timePtr(time.Now().Add(time.Hour)),
				SessionConfig: SessionConfig{
					Tags: map[string]string{"test": "true"},
				},
			},
			wantStatus: http.StatusCreated,
		},
		{
			name: "valid recurring schedule",
			body: CreateScheduleRequest{
				Name:     "Daily Schedule",
				CronExpr: "0 9 * * *",
				Timezone: "UTC",
				SessionConfig: SessionConfig{
					Tags: map[string]string{"test": "true"},
				},
			},
			wantStatus: http.StatusCreated,
		},
		{
			name: "valid paused schedule",
			body: CreateScheduleRequest{
				Name:        "Paused Schedule",
				Status:      statusPtr(ScheduleStatusPaused),
				ScheduledAt: timePtr(time.Now().Add(time.Hour)),
			},
			wantStatus: http.StatusCreated,
		},
		{
			name: "invalid status",
			body: CreateScheduleRequest{
				Name:        "Invalid Status",
				Status:      statusPtr(ScheduleStatusCompleted),
				ScheduledAt: timePtr(time.Now().Add(time.Hour)),
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing name",
			body: CreateScheduleRequest{
				ScheduledAt: timePtr(time.Now().Add(time.Hour)),
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing schedule",
			body: CreateScheduleRequest{
				Name: "No Schedule",
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "invalid cron expression",
			body: CreateScheduleRequest{
				Name:     "Bad Cron",
				CronExpr: "invalid",
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "invalid timezone",
			body: CreateScheduleRequest{
				Name:     "Bad Timezone",
				CronExpr: "0 9 * * *",
				Timezone: "Invalid/Zone",
			},
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(tt.body)
			req := httptest.NewRequest(http.MethodPost, "/schedules", bytes.NewReader(body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)

			setTestUser(c, "test-user")
			err := handlers.CreateSchedule(c)
			if err != nil {
				he, ok := err.(*echo.HTTPError)
				if !ok {
					t.Fatalf("unexpected error type: %T", err)
				}
				if he.Code != tt.wantStatus {
					t.Errorf("got status %d, want %d", he.Code, tt.wantStatus)
				}
				return
			}

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.body.Status != nil {
				var response ScheduleResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
					t.Fatalf("failed to decode response: %v", err)
				}
				if response.Status != *tt.body.Status {
					t.Errorf("got schedule status %q, want %q", response.Status, *tt.body.Status)
				}
			}
		})
	}
}

func TestHandlers_ListSchedules(t *testing.T) {
	e := echo.New()
	client := fake.NewSimpleClientset()
	manager := NewKubernetesManager(client, "default")
	handlers := NewHandlers(manager, nil, nil)

	// Create some schedules
	ctx := context.Background()
	now := time.Now()
	for i := 0; i < 3; i++ {
		schedule := &Schedule{
			ID:          "schedule-" + string(rune('a'+i)),
			Name:        "Schedule " + string(rune('A'+i)),
			UserID:      "test-user",
			Status:      ScheduleStatusActive,
			ScheduledAt: &now,
		}
		if err := manager.Create(ctx, schedule); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/schedules", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	setTestUser(c, "test-user")

	err := handlers.ListSchedules(c)
	if err != nil {
		t.Fatalf("ListSchedules() error = %v", err)
	}

	if rec.Code != http.StatusOK {
		t.Errorf("got status %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string][]ScheduleResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if len(response["schedules"]) != 3 {
		t.Errorf("got %d schedules, want 3", len(response["schedules"]))
	}
}

func TestHandlers_GetSchedule(t *testing.T) {
	e := echo.New()
	client := fake.NewSimpleClientset()
	manager := NewKubernetesManager(client, "default")
	handlers := NewHandlers(manager, nil, nil)

	// Create a schedule
	ctx := context.Background()
	now := time.Now()
	schedule := &Schedule{
		ID:          "test-schedule",
		Name:        "Test Schedule",
		UserID:      "test-user",
		Status:      ScheduleStatusActive,
		ScheduledAt: &now,
	}
	if err := manager.Create(ctx, schedule); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	tests := []struct {
		name       string
		scheduleID string
		wantStatus int
	}{
		{
			name:       "existing schedule",
			scheduleID: "test-schedule",
			wantStatus: http.StatusOK,
		},
		{
			name:       "non-existent schedule",
			scheduleID: "not-found",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/schedules/"+tt.scheduleID, nil)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			c.SetParamNames("id")
			c.SetParamValues(tt.scheduleID)
			setTestUser(c, "test-user")

			err := handlers.GetSchedule(c)
			if err != nil {
				he, ok := err.(*echo.HTTPError)
				if !ok {
					t.Fatalf("unexpected error type: %T", err)
				}
				if he.Code != tt.wantStatus {
					t.Errorf("got status %d, want %d", he.Code, tt.wantStatus)
				}
				return
			}

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

func TestHandlers_UpdateSchedule(t *testing.T) {
	e := echo.New()
	client := fake.NewSimpleClientset()
	manager := NewKubernetesManager(client, "default")
	handlers := NewHandlers(manager, nil, nil)

	// Create a schedule
	ctx := context.Background()
	now := time.Now()
	schedule := &Schedule{
		ID:          "test-schedule",
		Name:        "Test Schedule",
		UserID:      "test-user",
		Status:      ScheduleStatusActive,
		ScheduledAt: &now,
	}
	if err := manager.Create(ctx, schedule); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Update the schedule
	updateReq := UpdateScheduleRequest{
		Name:   strPtr("Updated Schedule"),
		Status: statusPtr(ScheduleStatusPaused),
	}
	body, _ := json.Marshal(updateReq)
	req := httptest.NewRequest(http.MethodPut, "/schedules/test-schedule", bytes.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues("test-schedule")
	setTestUser(c, "test-user")

	err := handlers.UpdateSchedule(c)
	if err != nil {
		t.Fatalf("UpdateSchedule() error = %v", err)
	}

	if rec.Code != http.StatusOK {
		t.Errorf("got status %d, want %d", rec.Code, http.StatusOK)
	}

	// Verify the update
	updated, _ := manager.Get(ctx, "test-schedule")
	if updated.Name != "Updated Schedule" {
		t.Errorf("got name %q, want %q", updated.Name, "Updated Schedule")
	}
	if updated.Status != ScheduleStatusPaused {
		t.Errorf("got status %v, want %v", updated.Status, ScheduleStatusPaused)
	}
}

func TestHandlers_DeleteSchedule(t *testing.T) {
	e := echo.New()
	client := fake.NewSimpleClientset()
	manager := NewKubernetesManager(client, "default")
	handlers := NewHandlers(manager, nil, nil)

	// Create a schedule
	ctx := context.Background()
	now := time.Now()
	schedule := &Schedule{
		ID:          "test-schedule",
		Name:        "Test Schedule",
		UserID:      "test-user",
		Status:      ScheduleStatusActive,
		ScheduledAt: &now,
	}
	if err := manager.Create(ctx, schedule); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/schedules/test-schedule", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues("test-schedule")
	setTestUser(c, "test-user")

	err := handlers.DeleteSchedule(c)
	if err != nil {
		t.Fatalf("DeleteSchedule() error = %v", err)
	}

	if rec.Code != http.StatusOK {
		t.Errorf("got status %d, want %d", rec.Code, http.StatusOK)
	}

	// Verify deletion
	_, getErr := manager.Get(ctx, "test-schedule")
	if getErr == nil {
		t.Error("schedule should be deleted")
	}
}

// Helper functions for tests
func timePtr(t time.Time) *time.Time {
	return &t
}

func strPtr(s string) *string {
	return &s
}

func statusPtr(s ScheduleStatus) *ScheduleStatus {
	return &s
}

// setTestUser sets a test user in the echo context for testing
func setTestUser(c echo.Context, userID string) {
	// Create a test user with necessary permissions
	user := entities.NewUser(entities.UserID(userID), entities.UserTypeAPIKey, userID)
	user.SetPermissions([]entities.Permission{
		entities.PermissionSessionCreate,
		entities.PermissionSessionRead,
		entities.PermissionSessionUpdate,
		entities.PermissionSessionDelete,
	})
	c.Request().Header.Set("X-API-Key", "schedule-fixture")
	if err := auth.AuthMiddleware(&config.Config{}, fixtureAuth{user: user})(func(echo.Context) error { return nil })(c); err != nil {
		panic(err)
	}
}

type cancelAfterReservationManager struct {
	Manager
	cancel context.CancelFunc
}

func (m cancelAfterReservationManager) BeginManualExecution(ctx context.Context, schedule *Schedule, now time.Time) (*PendingExecution, error) {
	pending, err := m.Manager.BeginManualExecution(ctx, schedule, now)
	m.cancel()
	return pending, err
}

func (m cancelAfterReservationManager) FinalizeClaim(ctx context.Context, id, executionID string, expiresUnix int64, record ExecutionRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("finalization context has no deadline")
	}
	return m.Manager.FinalizeClaim(ctx, id, executionID, expiresUnix, record)
}

func TestTriggerScheduleFinalizesAfterRequestCancellation(t *testing.T) {
	manager := NewKubernetesManager(fake.NewSimpleClientset(), "default")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sessions := newMockProxySessionManager()
	sessions.createErr = context.Canceled
	handlers := NewHandlers(cancelAfterReservationManager{Manager: manager, cancel: cancel}, sessions, nil)
	now := time.Now()
	require.NoError(t, manager.Create(ctx, &Schedule{
		ID: "canceled-trigger", Name: "Canceled Trigger", UserID: "test-user",
		Status: ScheduleStatusActive, ScheduledAt: &now,
	}))

	req := httptest.NewRequest(http.MethodPost, "/schedules/canceled-trigger/trigger", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues("canceled-trigger")
	setTestUser(c, "test-user")

	require.NoError(t, handlers.TriggerSchedule(c))
	require.ErrorIs(t, ctx.Err(), context.Canceled)

	got, err := manager.Get(context.Background(), "canceled-trigger")
	require.NoError(t, err)
	require.Nil(t, got.PendingExecution)
	require.Equal(t, ScheduleStatusCompleted, got.Status)
	require.Len(t, got.ExecutionHistory, 1)
	require.Equal(t, "failed", got.ExecutionHistory[0].Status)
}

type fixtureAuth struct {
	services.AuthService
	user *entities.User
}

func (a fixtureAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}
