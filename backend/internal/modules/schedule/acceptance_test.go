package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type sequenceIDs struct {
	mu  sync.Mutex
	ids []string
}

// enforceSecretResourceVersions adds the optimistic concurrency behavior of a
// real Kubernetes API server, which client-go's object tracker does not model.
func enforceSecretResourceVersions(client *fake.Clientset) {
	var mu sync.Mutex
	version := 0
	resource := corev1.SchemeGroupVersion.WithResource("secrets")
	client.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		update := action.(k8stesting.UpdateAction)
		candidate := update.GetObject().(*corev1.Secret)
		currentObject, err := client.Tracker().Get(resource, candidate.Namespace, candidate.Name)
		if err != nil {
			return true, nil, err
		}
		current := currentObject.(*corev1.Secret)
		if candidate.ResourceVersion != current.ResourceVersion {
			return true, nil, apierrors.NewConflict(
				schema.GroupResource{Resource: "secrets"},
				candidate.Name,
				fmt.Errorf("resource version changed"),
			)
		}
		version++
		updated := candidate.DeepCopy()
		updated.ResourceVersion = strconv.Itoa(version)
		if err := client.Tracker().Update(resource, updated, candidate.Namespace); err != nil {
			return true, nil, err
		}
		return true, updated, nil
	})
}

func (g *sequenceIDs) New() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.ids) == 0 {
		panic("schedule test exhausted deterministic IDs")
	}
	id := g.ids[0]
	g.ids = g.ids[1:]
	return id
}

// TestScheduleAcceptance_OneTimeLifecycle is the vertical schedule contract:
// create through HTTP, remain idle before the due time, launch once when due,
// and expose the completed execution through HTTP.
func TestScheduleAcceptance_OneTimeLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	start := time.Date(2026, time.September, 7, 9, 0, 0, 0, time.UTC)
	due := start.Add(time.Hour)
	clock := &fakeClock{now: start}
	ids := &sequenceIDs{ids: []string{"schedule-fixed", "execution-fixed", "session-fixed"}}
	manager := NewKubernetesManager(fake.NewSimpleClientset(), "default").WithRuntime(clock, ids)
	sessions := newMockProxySessionManager()
	handlers := NewHandlersWithTimezone(manager, sessions, nil, "UTC").WithRuntime(clock, ids)
	worker := NewWorker(manager, sessions, WorkerConfig{Enabled: true}, nil).WithRuntime(clock)

	e := echo.New()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			setTestUser(c, "user-fixed")
			return next(c)
		}
	})
	require.NoError(t, handlers.RegisterRoutes(e))

	body, err := json.Marshal(CreateScheduleRequest{
		Name:        "deterministic one-time schedule",
		ScheduledAt: &due,
		SessionConfig: SessionConfig{
			Tags: map[string]string{"qa": "acceptance"},
		},
	})
	require.NoError(t, err)

	create := httptest.NewRequest(http.MethodPost, "/schedules", bytes.NewReader(body))
	create.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	createRecorder := httptest.NewRecorder()
	e.ServeHTTP(createRecorder, create)
	require.Equal(t, http.StatusCreated, createRecorder.Code, createRecorder.Body.String())

	var created ScheduleResponse
	require.NoError(t, json.Unmarshal(createRecorder.Body.Bytes(), &created))
	require.Equal(t, "schedule-fixed", created.ID)
	require.Equal(t, due, *created.NextExecutionAt)

	processed, err := worker.ProcessDueSchedules(ctx)
	require.NoError(t, err)
	require.Zero(t, processed)
	require.Empty(t, sessions.sessions)

	clock.Advance(time.Hour)
	processed, err = worker.ProcessDueSchedules(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, processed)
	require.Contains(t, sessions.sessions, "session-fixed")
	require.Equal(t, "schedule-fixed", sessions.sessions["session-fixed"].tags["schedule_id"])

	get := httptest.NewRequest(http.MethodGet, "/schedules/schedule-fixed", nil)
	getRecorder := httptest.NewRecorder()
	e.ServeHTTP(getRecorder, get)
	require.Equal(t, http.StatusOK, getRecorder.Code, getRecorder.Body.String())

	var completed ScheduleResponse
	require.NoError(t, json.Unmarshal(getRecorder.Body.Bytes(), &completed))
	require.Equal(t, ScheduleStatusCompleted, completed.Status)
	require.Equal(t, 1, completed.ExecutionCount)
	require.NotNil(t, completed.LastExecution)
	require.Equal(t, "success", completed.LastExecution.Status)
	require.Equal(t, "session-fixed", completed.LastExecution.SessionID)
	require.Equal(t, due, completed.LastExecution.ExecutedAt)

	processed, err = worker.ProcessDueSchedules(ctx)
	require.NoError(t, err)
	require.Zero(t, processed)
	require.Len(t, sessions.sessions, 1)
}

// TestScheduleAcceptance_ConcurrentClaim guarantees that horizontally scaled
// workers receive a single execution job for a due schedule.
func TestScheduleAcceptance_ConcurrentClaim(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	now := time.Date(2026, time.September, 7, 9, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: now}
	client := fake.NewSimpleClientset()
	enforceSecretResourceVersions(client)
	manager := NewKubernetesManager(client, "default").WithRuntime(clock, &sequenceIDs{ids: []string{"execution-fixed", "session-fixed"}})
	due := now.Add(-time.Minute)
	require.NoError(t, manager.Create(ctx, &Schedule{
		ID:              "schedule-fixed",
		Name:            "concurrent schedule",
		UserID:          "user-fixed",
		Status:          ScheduleStatusActive,
		CronExpr:        "* * * * *",
		Timezone:        "UTC",
		NextExecutionAt: &due,
	}))

	start := make(chan struct{})
	results := make(chan []*Schedule, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	workers := []*KubernetesManager{
		manager,
		NewKubernetesManager(client, "default").WithRuntime(clock, &sequenceIDs{ids: []string{"execution-fixed", "session-fixed"}}),
	}
	for _, workerManager := range workers {
		wg.Add(1)
		go func(workerManager *KubernetesManager) {
			defer wg.Done()
			<-start
			claimed, err := workerManager.ClaimDueSchedules(ctx, clock.Now(), 5*time.Minute)
			results <- claimed
			errs <- err
		}(workerManager)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}
	claimedCount := 0
	for claimed := range results {
		claimedCount += len(claimed)
		if len(claimed) == 1 {
			require.Equal(t, "execution-fixed", claimed[0].PendingExecution.ExecutionID)
			require.Equal(t, "session-fixed", claimed[0].PendingExecution.SessionID)
		}
	}
	require.Equal(t, 1, claimedCount)
}

func TestScheduleAcceptance_ConsumedOneShotSurvivesLeaderChange(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	enforceSecretResourceVersions(client)
	now := time.Now().UTC().Truncate(time.Second)
	clock := &fakeClock{now: now}
	oldLeader := NewKubernetesManager(client, "default").WithRuntime(clock, nil)
	newLeader := NewKubernetesManager(client, "default").WithRuntime(clock, nil)
	require.NoError(t, oldLeader.Create(ctx, &Schedule{
		ID: "oneshot", Name: "Example", UserID: "alice", Status: ScheduleStatusActive,
		ScheduledAt: &now, NextExecutionAt: &now,
	}))

	staleEdit, err := newLeader.Get(ctx, "oneshot")
	require.NoError(t, err)
	claimed, err := oldLeader.ClaimDueSchedules(ctx, now, ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	first := claimed[0].PendingExecution

	start := make(chan struct{})
	results := make(chan error, 2)
	for _, replica := range []*KubernetesManager{oldLeader, newLeader} {
		go func(replica *KubernetesManager) {
			<-start
			results <- replica.BeginClaim(ctx, "oneshot", first.ExecutionID, first.SessionID, first.ExpiresAt.Unix())
		}(replica)
	}
	close(start)
	var started int
	for range 2 {
		if <-results == nil {
			started++
		}
	}
	require.Equal(t, 1, started)

	clock.Advance(ExecutionLeaseDuration)
	reclaimed, err := newLeader.ClaimDueSchedules(ctx, clock.Now(), ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Len(t, reclaimed, 1)
	second := reclaimed[0].PendingExecution
	require.Equal(t, first.ExecutionID, second.ExecutionID)
	require.Equal(t, first.SessionID, second.SessionID)
	require.False(t, second.AwaitingStart)
	require.ErrorIs(t, newLeader.BeginClaim(ctx, "oneshot", second.ExecutionID, second.SessionID, second.ExpiresAt.Unix()), ErrExecutionUnavailable)
	failed := ExecutionRecord{Status: "failed", Error: "original dispatch outcome unknown"}
	require.ErrorIs(t, oldLeader.FinalizeClaim(ctx, "oneshot", first.ExecutionID, first.ExpiresAt.Unix(), failed), ErrExecutionUnavailable)
	require.NoError(t, newLeader.FinalizeClaim(ctx, "oneshot", second.ExecutionID, second.ExpiresAt.Unix(), failed))
	require.NoError(t, newLeader.FinalizeClaim(ctx, "oneshot", second.ExecutionID, second.ExpiresAt.Unix(), failed))
	require.ErrorIs(t, oldLeader.Update(ctx, staleEdit), ErrExecutionUnavailable)

	finished, err := newLeader.Get(ctx, "oneshot")
	require.NoError(t, err)
	require.Equal(t, ScheduleStatusCompleted, finished.Status)
	require.Nil(t, finished.NextExecutionAt)
	require.Equal(t, 1, finished.ExecutionCount)
	require.Len(t, finished.ExecutionHistory, 1)
	require.Equal(t, first.ExecutionID, finished.ExecutionHistory[0].ExecutionID)
	_, err = oldLeader.BeginManualExecution(ctx, finished, clock.Now())
	require.ErrorIs(t, err, ErrExecutionUnavailable)
	finished.Status = ScheduleStatusActive
	require.ErrorIs(t, newLeader.Update(ctx, finished), ErrExecutionUnavailable)
	none, err := newLeader.ClaimDueSchedules(ctx, clock.Now().Add(time.Hour), ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Empty(t, none)
}

func TestScheduleAcceptance_PauseAndExpiredUnstartedClaim(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	enforceSecretResourceVersions(client)
	now := time.Now().UTC().Truncate(time.Second)
	clock := &fakeClock{now: now}
	manager := NewKubernetesManager(client, "default").WithRuntime(clock, nil)
	require.NoError(t, manager.Create(ctx, &Schedule{
		ID: "due", Name: "Due", UserID: "alice", Status: ScheduleStatusActive,
		ScheduledAt: &now, NextExecutionAt: &now,
	}))
	claimed, err := manager.ClaimDueSchedules(ctx, now, ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	first := claimed[0].PendingExecution
	current, err := manager.Get(ctx, "due")
	require.NoError(t, err)
	current.Status = ScheduleStatusPaused
	require.NoError(t, manager.Update(ctx, current))
	require.ErrorIs(t, manager.BeginClaim(ctx, "due", first.ExecutionID, first.SessionID, first.ExpiresAt.Unix()), ErrExecutionUnavailable)
	clock.Advance(ExecutionLeaseDuration)
	paused, err := manager.ClaimDueSchedules(ctx, clock.Now(), ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Empty(t, paused)
	_, err = manager.BeginManualExecution(ctx, current, clock.Now())
	require.ErrorIs(t, err, ErrExecutionUnavailable)

	current, err = manager.Get(ctx, "due")
	require.NoError(t, err)
	current.Status = ScheduleStatusActive
	require.NoError(t, manager.Update(ctx, current))
	reclaimed, err := manager.ClaimDueSchedules(ctx, clock.Now(), ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Len(t, reclaimed, 1)
	second := reclaimed[0].PendingExecution
	require.Equal(t, first.ExecutionID, second.ExecutionID)
	require.Equal(t, first.SessionID, second.SessionID)
	require.True(t, second.AwaitingStart)
	require.ErrorIs(t, manager.BeginClaim(ctx, "due", first.ExecutionID, first.SessionID, first.ExpiresAt.Unix()), ErrExecutionUnavailable)
	require.NoError(t, manager.BeginClaim(ctx, "due", second.ExecutionID, second.SessionID, second.ExpiresAt.Unix()))
}

// TestScheduleAcceptance_ScheduledSessionAdmission composes the persisted
// schedule lease with the session side effect. An admitted one-shot is
// terminal even when session creation fails, while pause/delete racing with
// BeginClaim can only linearize before or after the single admission.
func TestScheduleAcceptance_ScheduledSessionAdmission(t *testing.T) {
	t.Run("create failure is terminal and is not retried", func(t *testing.T) {
		ctx := context.Background()
		now := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
		clock := &fakeClock{now: now}
		manager := NewKubernetesManager(fake.NewSimpleClientset(), "default").WithRuntime(clock,
			&sequenceIDs{ids: []string{"execution-failed", "session-failed"}})
		repository := newMockProxySessionManager()
		repository.createErr = fmt.Errorf("injected session start failure")
		worker := NewWorker(manager, repository, WorkerConfig{Enabled: true}, nil).WithRuntime(clock)
		require.NoError(t, manager.Create(ctx, &Schedule{
			ID: "failed-one-shot", Name: "failed", UserID: "alice", Status: ScheduleStatusActive,
			ScheduledAt: &now, NextExecutionAt: &now,
		}))

		processed, err := worker.ProcessDueSchedules(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, processed)
		finished, err := manager.Get(ctx, "failed-one-shot")
		require.NoError(t, err)
		require.Equal(t, ScheduleStatusCompleted, finished.Status)
		require.Equal(t, 1, finished.ExecutionCount)
		require.Len(t, finished.ExecutionHistory, 1)
		require.Equal(t, "failed", finished.ExecutionHistory[0].Status)
		require.Equal(t, "execution-failed", finished.ExecutionHistory[0].ExecutionID)
		require.Empty(t, repository.sessions)

		processed, err = worker.ProcessDueSchedules(ctx)
		require.NoError(t, err)
		require.Zero(t, processed)
		_, err = manager.BeginManualExecution(ctx, finished, now)
		require.ErrorIs(t, err, ErrExecutionUnavailable)
	})

	for _, terminal := range []ScheduleStatus{ScheduleStatusPaused, ScheduleStatusCompleted} {
		t.Run("admission races with "+string(terminal), func(t *testing.T) {
			ctx := context.Background()
			now := time.Date(2026, time.December, 1, 1, 0, 0, 0, time.UTC)
			client := fake.NewSimpleClientset()
			enforceSecretResourceVersions(client)
			manager := NewKubernetesManager(client, "default").WithRuntime(&fakeClock{now: now},
				&sequenceIDs{ids: []string{"execution-race", "session-race"}})
			replica := NewKubernetesManager(client, "default").WithRuntime(&fakeClock{now: now}, nil)
			require.NoError(t, manager.Create(ctx, &Schedule{
				ID: "race", Name: "race", UserID: "alice", Status: ScheduleStatusActive,
				ScheduledAt: &now, NextExecutionAt: &now,
			}))
			claimed, err := manager.ClaimDueSchedules(ctx, now, ExecutionLeaseDuration)
			require.NoError(t, err)
			require.Len(t, claimed, 1)
			pending := claimed[0].PendingExecution
			edit, err := replica.Get(ctx, "race")
			require.NoError(t, err)
			edit.Status = terminal

			start := make(chan struct{})
			results := make(chan error, 2)
			go func() {
				<-start
				results <- manager.BeginClaim(ctx, "race", pending.ExecutionID, pending.SessionID, pending.ExpiresAt.Unix())
			}()
			go func() {
				<-start
				results <- replica.Update(ctx, edit)
			}()
			close(start)
			first, second := <-results, <-results
			successes := 0
			for _, result := range []error{first, second} {
				if result == nil {
					successes++
				} else {
					require.True(t, errors.Is(result, ErrExecutionUnavailable) || apierrors.IsConflict(result), result)
				}
			}
			require.GreaterOrEqual(t, successes, 1)

			current, err := manager.Get(ctx, "race")
			require.NoError(t, err)
			if current.Status != ScheduleStatusActive {
				require.ErrorIs(t, manager.BeginClaim(ctx, "race", pending.ExecutionID, pending.SessionID, current.PendingExecution.ExpiresAt.Unix()), ErrExecutionUnavailable)
			}
		})
	}

	t.Run("delete fences unconsumed claim", func(t *testing.T) {
		ctx := context.Background()
		now := time.Date(2026, time.December, 1, 2, 0, 0, 0, time.UTC)
		manager := NewKubernetesManager(fake.NewSimpleClientset(), "default").WithRuntime(&fakeClock{now: now},
			&sequenceIDs{ids: []string{"execution-delete", "session-delete"}})
		require.NoError(t, manager.Create(ctx, &Schedule{ID: "delete", Name: "delete", UserID: "alice", Status: ScheduleStatusActive, ScheduledAt: &now, NextExecutionAt: &now}))
		claimed, err := manager.ClaimDueSchedules(ctx, now, ExecutionLeaseDuration)
		require.NoError(t, err)
		pending := claimed[0].PendingExecution
		require.NoError(t, manager.Delete(ctx, "delete"))
		require.Error(t, manager.BeginClaim(ctx, "delete", pending.ExecutionID, pending.SessionID, pending.ExpiresAt.Unix()))
		none, err := manager.ClaimDueSchedules(ctx, now.Add(time.Hour), ExecutionLeaseDuration)
		require.NoError(t, err)
		require.Empty(t, none)
	})
}

func TestScheduleConcurrentRecurringExecutions(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, time.September, 7, 9, 0, 0, 0, time.UTC)
	client := fake.NewSimpleClientset()
	enforceSecretResourceVersions(client)
	clock := &fakeClock{now: now}
	firstManager := NewKubernetesManager(client, "default").WithRuntime(clock, nil)
	secondManager := NewKubernetesManager(client, "default").WithRuntime(clock, nil)
	require.NoError(t, firstManager.Create(ctx, &Schedule{
		ID: "recurring", Name: "Recurring", UserID: "alice", Scope: "team", TeamID: "org/team", Status: ScheduleStatusActive,
		CronExpr: "0 * * * *", NextExecutionAt: &now,
	}))
	firstView, err := firstManager.Get(ctx, "recurring")
	require.NoError(t, err)
	secondView, err := secondManager.Get(ctx, "recurring")
	require.NoError(t, err)
	claimed, err := firstManager.ClaimDueSchedules(ctx, now, ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	automatic := claimed[0].PendingExecution

	firstManual, err := firstManager.BeginManualExecution(ctx, firstView, now)
	require.NoError(t, err)
	secondManual, err := secondManager.BeginManualExecution(ctx, secondView, now)
	require.NoError(t, err)
	for _, execution := range []*PendingExecution{firstManual, secondManual, automatic} {
		lease := execution.ExpiresAt.Unix()
		require.NoError(t, firstManager.BeginClaim(ctx, "recurring", execution.ExecutionID, execution.SessionID, lease))
		require.ErrorIs(t, secondManager.BeginClaim(ctx, "recurring", execution.ExecutionID, execution.SessionID, lease), ErrExecutionUnavailable)
	}
	finish := func(execution *PendingExecution) {
		t.Helper()
		require.NoError(t, secondManager.FinalizeClaim(ctx, "recurring", execution.ExecutionID, execution.ExpiresAt.Unix(), ExecutionRecord{
			Status: "success", SessionID: execution.SessionID, ExecutedAt: now,
		}))
	}
	finish(secondManual)
	beforeAutomatic, err := firstManager.Get(ctx, "recurring")
	require.NoError(t, err)
	require.NotNil(t, beforeAutomatic.PendingExecution)
	require.Equal(t, automatic.ExecutionID, beforeAutomatic.PendingExecution.ExecutionID)
	require.NotNil(t, beforeAutomatic.NextExecutionAt)
	require.True(t, beforeAutomatic.NextExecutionAt.Equal(now))
	finish(automatic)
	finish(firstManual)
	finish(secondManual)

	got, err := firstManager.Get(ctx, "recurring")
	require.NoError(t, err)
	require.Equal(t, ScheduleStatusActive, got.Status)
	require.Equal(t, 3, got.ExecutionCount)
	require.Len(t, got.ExecutionHistory, 3)
	require.Empty(t, got.ManualExecutions)
	require.Nil(t, got.PendingExecution)
	require.NotNil(t, got.NextExecutionAt)
	require.True(t, got.NextExecutionAt.After(now))
}

func TestScheduleOneShotCompletesWithParallelManualExecution(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, time.September, 7, 9, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: now}
	manager := NewKubernetesManager(fake.NewSimpleClientset(), "default").WithRuntime(clock, nil)
	item := &Schedule{ID: "one-shot", Name: "One-shot", UserID: "alice", Status: ScheduleStatusActive, ScheduledAt: &now, NextExecutionAt: &now}
	require.NoError(t, manager.Create(ctx, item))

	claimed, err := manager.ClaimDueSchedules(ctx, now, ExecutionLeaseDuration)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	automatic := claimed[0].PendingExecution
	manual, err := manager.BeginManualExecution(ctx, item, now)
	require.NoError(t, err)
	for _, execution := range []*PendingExecution{automatic, manual} {
		expires := execution.ExpiresAt.Unix()
		require.NoError(t, manager.BeginClaim(ctx, item.ID, execution.ExecutionID, execution.SessionID, expires))
		require.NoError(t, manager.FinalizeClaim(ctx, item.ID, execution.ExecutionID, expires, ExecutionRecord{
			Status: "success", SessionID: execution.SessionID, ExecutedAt: now,
		}))
	}
	got, err := manager.Get(ctx, item.ID)
	require.NoError(t, err)
	require.Equal(t, ScheduleStatusCompleted, got.Status)
	require.Equal(t, 2, got.ExecutionCount)
	require.Nil(t, got.NextExecutionAt)
	require.Empty(t, got.ManualExecutions)
	_, err = manager.BeginManualExecution(ctx, got, now)
	require.ErrorIs(t, err, ErrExecutionUnavailable)
}

func TestScheduleTimingEditAfterReservationExpires(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	clock := &fakeClock{now: now}
	manager := NewKubernetesManager(fake.NewSimpleClientset(), "default").WithRuntime(clock, nil)
	scheduledAt := now.Add(time.Hour)
	require.NoError(t, manager.Create(ctx, &Schedule{
		ID: "reschedule", Name: "Reschedule", UserID: "alice", Status: ScheduleStatusActive,
		ScheduledAt: &scheduledAt, NextExecutionAt: &scheduledAt,
	}))
	snapshot, err := manager.Get(ctx, "reschedule")
	require.NoError(t, err)
	pending, err := manager.BeginManualExecution(ctx, snapshot, now)
	require.NoError(t, err)

	edit, err := manager.Get(ctx, "reschedule")
	require.NoError(t, err)
	next := scheduledAt.Add(time.Hour)
	edit.ScheduledAt = &next
	edit.NextExecutionAt = &next
	require.ErrorIs(t, manager.Update(ctx, edit), ErrExecutionUnavailable)

	clock.Advance(pending.ExpiresAt.Sub(now))
	require.NoError(t, manager.Update(ctx, edit))

	got, err := manager.Get(ctx, "reschedule")
	require.NoError(t, err)
	require.True(t, next.Equal(*got.ScheduledAt))
	require.Equal(t, pending.ExecutionID, got.PendingExecution.ExecutionID)
}
