package services

import (
	"context"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type fixedStatusRepository struct {
	status    string
	updatedAt time.Time
}

func (r fixedStatusRepository) SetStatus(context.Context, string, string, string, time.Time) (bool, error) {
	return true, nil
}
func (r fixedStatusRepository) GetStatus(context.Context, string) (string, time.Time, error) {
	return r.status, r.updatedAt, nil
}
func (r fixedStatusRepository) PublishStatusChange(context.Context, portrepos.StatusChangeEvent) error {
	return nil
}
func (r fixedStatusRepository) SubscribeGlobal(context.Context) (<-chan portrepos.StatusChangeEvent, error) {
	return make(chan portrepos.StatusChangeEvent), nil
}
func (r fixedStatusRepository) DeleteStatus(context.Context, string) error { return nil }

func newStatusRestoreTestSession(status string, updatedAt time.Time) *KubernetesSession {
	session := NewKubernetesSession(
		"session-1",
		&entities.RunServerRequest{UserID: "user-1"},
		"deployment-1", "service-1", "pvc-1", "namespace-1", 9000, nil, nil,
	)
	session.SetStatusSilentAt(status, updatedAt)
	return session
}

func TestRuntimeStatusOverrideFromRedisUsesNewerRuntimeStatusForRestoredStartingSession(t *testing.T) {
	workloadTime := time.Now().Add(-time.Minute)
	runtimeTime := workloadTime.Add(30 * time.Second)
	session := newStatusRestoreTestSession("starting", workloadTime)

	runtimeStatusOverrideFromRedis(fixedStatusRepository{status: "active", updatedAt: runtimeTime}, session)

	if got := session.Status(); got != "active" {
		t.Fatalf("status = %q, want active", got)
	}
	if got := session.UpdatedAt(); !got.Equal(runtimeTime) {
		t.Fatalf("updated_at = %v, want %v", got, runtimeTime)
	}
}

func TestRuntimeStatusOverrideFromRedisKeepsNewerWorkloadRestart(t *testing.T) {
	runtimeTime := time.Now().Add(-time.Minute)
	workloadTime := runtimeTime.Add(30 * time.Second)
	session := newStatusRestoreTestSession("starting", workloadTime)

	runtimeStatusOverrideFromRedis(fixedStatusRepository{status: "active", updatedAt: runtimeTime}, session)

	if got := session.Status(); got != "starting" {
		t.Fatalf("status = %q, want starting", got)
	}
}

func TestSetStatusSilentAtRejectsOutOfOrderAndConflictingEvents(t *testing.T) {
	newest := time.Now()
	session := newStatusRestoreTestSession("running", newest)

	if session.SetStatusSilentAt("active", newest.Add(-time.Second)) {
		t.Fatal("older event was accepted")
	}
	if got := session.Status(); got != "running" {
		t.Fatalf("older event changed status to %q", got)
	}
	if session.SetStatusSilentAt("active", newest) {
		t.Fatal("conflicting event with the same timestamp was accepted")
	}
	if got := session.Status(); got != "running" {
		t.Fatalf("conflicting event changed status to %q", got)
	}
	if !session.SetStatusSilentAt("active", newest.Add(time.Second)) {
		t.Fatal("newer event was not accepted")
	}
}

func TestSetStatusSilentAtOrdersCreatingAndIgnoresActivityTimestamp(t *testing.T) {
	now := time.Now()
	session := newStatusRestoreTestSession("creating", now.Add(-time.Minute))
	session.TouchUpdatedAt()
	if session.SetStatusSilentAt("active", now.Add(-2*time.Minute)) {
		t.Fatal("accepted an event older than the creating snapshot")
	}
	if !session.SetStatusSilentAt("stable", now.Add(-time.Second)) || session.Status() != "active" {
		t.Fatal("a fresh status was masked by activity, or stable was not normalized")
	}
}

func TestStatusSilentAtAndLocalStatusRespectDeletion(t *testing.T) {
	session := newStatusRestoreTestSession("active", time.Now())
	var notifications []string
	session.statusChangeCallback = func(_, status string, _ time.Time) {
		notifications = append(notifications, status)
	}

	session.SetStatus("terminating")
	applyAgentRuntimeStatus(session, "running")
	if session.Status() != "terminating" {
		t.Fatal("runtime status overwrote deletion in progress")
	}
	session.SetStatus("terminated")
	applyAgentRuntimeStatus(session, "stable")
	if session.SetStatusSilentAt("running", time.Now().Add(time.Second)) {
		t.Fatal("a newer replica event revived a terminated session")
	}
	if session.Status() != "terminated" || len(notifications) != 2 ||
		notifications[0] != "terminating" || notifications[1] != "terminated" {
		t.Fatalf("status = %q, callbacks = %v", session.Status(), notifications)
	}
}

func TestStatusSilentAtAndLocalStatusRejectUnknownAndPreserveOrder(t *testing.T) {
	future := time.Now().Add(time.Minute)
	session := newStatusRestoreTestSession("active", future)
	session.SetStatus("surprise")
	if session.SetStatusSilentAt("surprise", future.Add(time.Second)) || session.Status() != "active" {
		t.Fatal("unknown status entered the session")
	}

	session.SetStatus("running")
	if session.SetStatusSilentAt("active", future) || session.Status() != "running" {
		t.Fatal("local transition lost its ordering against a previously accepted timestamp")
	}
}
