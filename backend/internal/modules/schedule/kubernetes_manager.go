package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/internal/core/kubelabel"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

const (
	// MaxExecutionHistory bounds persisted schedule history so long-running
	// recurring schedules do not grow their backing Secret indefinitely.
	MaxExecutionHistory = 20

	// LabelSchedule is the label key for schedule resources
	LabelSchedule = "agentapi.proxy/schedule"
	// LabelScheduleID is the label key for schedule ID
	LabelScheduleID = "agentapi.proxy/schedule-id"
	// LabelScheduleScope is the label key for schedule scope (user or team)
	LabelScheduleScope = "agentapi.proxy/schedule-scope"
	// LabelScheduleUserID is the label key for schedule user ID
	LabelScheduleUserID = "agentapi.proxy/schedule-user-id"
	// LabelScheduleTeamID is the label key for schedule team ID (hashed)
	LabelScheduleTeamID = "agentapi.proxy/schedule-team-id"
	// AnnotationScheduleTeamID is the annotation key for original schedule team ID
	AnnotationScheduleTeamID = "agentapi.proxy/schedule-team-id"
	// SecretKeySchedule is the key in the Secret data for single schedule JSON
	SecretKeySchedule = "schedule.json"
	// ScheduleSecretPrefix is the prefix for schedule Secret names
	ScheduleSecretPrefix = "agentapi-schedule-"
	// LegacyScheduleSecretName is the name of the legacy Secret containing all schedules
	LegacyScheduleSecretName = "agentapi-schedules"
	// LegacySecretKeySchedules is the key in the legacy Secret data for schedules JSON
	LegacySecretKeySchedules = "schedules.json"
)

// schedulesData is the JSON structure stored in the legacy Secret
type schedulesData struct {
	Schedules []*Schedule `json:"schedules"`
}

// scheduleSecretName returns the Secret name for a given schedule ID
func scheduleSecretName(id string) string {
	return ScheduleSecretPrefix + id
}

// KubernetesManager implements Manager using Kubernetes Secrets
type KubernetesManager struct {
	refs      references
	client    kubernetes.Interface
	namespace string
	mu        sync.RWMutex
	clock     Clock
	ids       IDGenerator
}

// NewKubernetesManager creates a new KubernetesManager
func NewKubernetesManager(client kubernetes.Interface, namespace string) *KubernetesManager {
	return &KubernetesManager{
		client:    client,
		namespace: namespace,
		clock:     realClock{},
		ids:       uuidGenerator{},
	}
}

// WithRuntime replaces time and ID sources used while persisting and claiming
// schedules. Production callers use the defaults from NewKubernetesManager.
func (m *KubernetesManager) WithRuntime(clock Clock, ids IDGenerator) *KubernetesManager {
	if clock != nil {
		m.clock = clock
	}
	if ids != nil {
		m.ids = ids
	}
	return m
}

// Create creates a new schedule
func (m *KubernetesManager) Create(ctx context.Context, schedule *Schedule) error {
	if err := schedule.Validate(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Check if schedule already exists
	secretName := scheduleSecretName(schedule.ID)
	_, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		return fmt.Errorf("schedule already exists: %s", schedule.ID)
	}
	if !errors.IsNotFound(err) {
		return fmt.Errorf("failed to check schedule existence: %w", err)
	}

	now := m.clock.Now()
	schedule.ConfigVersion = 1
	schedule.CreatedAt = now
	schedule.UpdatedAt = now

	if err := m.saveSchedule(ctx, schedule, false); err != nil {
		return fmt.Errorf("failed to save schedule: %w", err)
	}

	return nil
}

// Get retrieves a schedule by ID
func (m *KubernetesManager) Get(ctx context.Context, id string) (*Schedule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.loadSchedule(ctx, id)
}

// List retrieves schedules matching the filter
func (m *KubernetesManager) List(ctx context.Context, filter ScheduleFilter) ([]*Schedule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	selectorLabels := map[string]string{LabelSchedule: "true"}
	if filter.UserID != "" {
		selectorLabels[LabelScheduleUserID] = kubelabel.HashValue(filter.UserID)
	}
	if filter.Scope != "" {
		selectorLabels[LabelScheduleScope] = string(filter.Scope)
	}
	if filter.TeamID != "" {
		selectorLabels[LabelScheduleTeamID] = kubelabel.HashValue(filter.TeamID)
	}
	schedules, err := m.loadSchedules(ctx, labels.SelectorFromSet(selectorLabels).String())
	if err != nil {
		return nil, fmt.Errorf("failed to load schedules: %w", err)
	}

	var result []*Schedule
	for _, s := range schedules {
		if filter.UserID != "" && s.UserID != filter.UserID {
			continue
		}
		if filter.Status != "" && s.Status != filter.Status {
			continue
		}
		// Scope filter (use GetScope() to handle default value)
		if filter.Scope != "" && s.GetScope() != filter.Scope {
			continue
		}
		// TeamID filter
		if filter.TeamID != "" && s.TeamID != filter.TeamID {
			continue
		}
		// TeamIDs filter (for team-scoped schedules, check if schedule's team is in user's teams)
		if len(filter.TeamIDs) > 0 && s.GetScope() == entities.ScopeTeam {
			teamMatch := false
			for _, teamID := range filter.TeamIDs {
				if s.TeamID == teamID {
					teamMatch = true
					break
				}
			}
			if !teamMatch {
				continue
			}
		}
		result = append(result, s)
	}

	return result, nil
}

// Update updates an existing schedule
func (m *KubernetesManager) Update(ctx context.Context, schedule *Schedule) error {
	if err := schedule.Validate(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	current, err := m.loadSchedule(ctx, schedule.ID)
	if err != nil {
		return err
	}
	if current.ID != schedule.ID || current.UserID != schedule.UserID || current.TeamID != schedule.TeamID || current.GetScope() != schedule.GetScope() || current.ConfigVersion != schedule.ConfigVersion || current.resourceVersion != schedule.resourceVersion {
		return ErrExecutionUnavailable
	}
	if current.Status == ScheduleStatusCompleted && schedule.Status != ScheduleStatusCompleted {
		return ErrExecutionUnavailable
	}
	if schedule.Status == ScheduleStatusCompleted {
		schedule.NextExecutionAt = nil
		if current.Status != ScheduleStatusCompleted {
			for id, execution := range schedule.ManualExecutions {
				if execution.AwaitingStart {
					delete(schedule.ManualExecutions, id)
				}
			}
		}
	}
	now := m.clock.Now()
	if current.PendingExecution != nil && current.PendingExecution.ExpiresAt.After(now) &&
		(current.CronExpr != schedule.CronExpr || !sameScheduledTime(current.ScheduledAt, schedule.ScheduledAt)) {
		return ErrExecutionUnavailable
	}

	schedule.ConfigVersion++
	schedule.UpdatedAt = now

	if err := m.saveSchedule(ctx, schedule, true); err != nil {
		return fmt.Errorf("failed to save schedule: %w", err)
	}

	return nil
}

func sameScheduledTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// Delete removes a schedule by ID
func (m *KubernetesManager) Delete(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.deleteScheduleSecret(ctx, id)
}

// GetDueSchedules returns schedules that are due for execution
func (m *KubernetesManager) GetDueSchedules(ctx context.Context, now time.Time) ([]*Schedule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	schedules, err := m.loadAllSchedules(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load schedules: %w", err)
	}

	var due []*Schedule
	for _, s := range schedules {
		if s.IsDue(now) {
			due = append(due, s)
		}
	}

	return due, nil
}

func (m *KubernetesManager) ClaimDueSchedules(ctx context.Context, now time.Time, lease time.Duration) ([]*Schedule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	schedules, err := m.loadAllSchedules(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load schedules: %w", err)
	}
	claimed := make([]*Schedule, 0)
	for _, item := range schedules {
		// Avoid a Kubernetes GET/conditional UPDATE attempt for every schedule on
		// every worker tick. claimSchedule repeats this check against the latest
		// object, so this is only a safe candidate filter, not the claim fence.
		if !item.IsDue(now) {
			continue
		}
		item, ok, err := m.claimSchedule(ctx, item.ID, now, lease)
		if err != nil {
			return nil, err
		}
		if ok {
			claimed = append(claimed, item)
		}
	}
	return claimed, nil
}

// claimSchedule uses the Kubernetes resourceVersion as an optimistic lock.
// The in-process mutex above protects a single manager; resourceVersion makes
// the claim exclusive when multiple API pods race to claim the same schedule.
func (m *KubernetesManager) claimSchedule(ctx context.Context, id string, now time.Time, lease time.Duration) (*Schedule, bool, error) {
	secretName := scheduleSecretName(id)
	for range 3 {
		secret, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			if errors.IsNotFound(err) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("failed to load schedule for claim: %w", err)
		}
		data, ok := secret.Data[SecretKeySchedule]
		if !ok {
			return nil, false, fmt.Errorf("schedule secret missing data key: %s", SecretKeySchedule)
		}
		var item Schedule
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, false, fmt.Errorf("failed to unmarshal schedule for claim: %w", err)
		}
		if teamID := secret.Annotations[AnnotationScheduleTeamID]; teamID != "" {
			if item.TeamID != "" && item.TeamID != teamID {
				return nil, false, nil
			}
			item.TeamID = teamID
		}
		if item.ID != id || !validOwner(&item) {
			return nil, false, nil
		}
		if item.Status != ScheduleStatusActive || (item.PendingExecution == nil && !item.IsDue(now)) ||
			(item.PendingExecution != nil && item.PendingExecution.ExpiresAt.After(now)) {
			return nil, false, nil
		}
		if item.PendingExecution == nil {
			item.PendingExecution = &PendingExecution{ExecutionID: m.ids.New(), SessionID: m.ids.New(), AwaitingStart: true}
		}
		// Reclaim the same execution. BeginClaim permits dispatch only if
		// the prior holder never consumed its start permission.
		item.PendingExecution.ConfigVersion = item.ConfigVersion
		item.PendingExecution.ClaimedAt = now
		item.PendingExecution.ExpiresAt = now.Add(lease)
		item.UpdatedAt = now
		encoded, err := json.Marshal(&item)
		if err != nil {
			return nil, false, fmt.Errorf("failed to marshal schedule claim: %w", err)
		}
		secret.Data[SecretKeySchedule] = encoded
		if _, err = m.client.CoreV1().Secrets(m.namespace).Update(ctx, secret, metav1.UpdateOptions{}); err == nil {
			return &item, true, nil
		} else if !errors.IsConflict(err) {
			return nil, false, fmt.Errorf("failed to persist schedule claim: %w", err)
		}
	}
	return nil, false, fmt.Errorf("failed to claim schedule %s after concurrent updates", id)
}

// BeginManualExecution reserves a manual execution. The public /start path
// consumes AwaitingStart before it creates or reuses a session.
func (m *KubernetesManager) BeginManualExecution(ctx context.Context, snapshot *Schedule, now time.Time) (*PendingExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for range 3 {
		item, err := m.loadSchedule(ctx, snapshot.ID)
		if err != nil {
			return nil, err
		}
		if !validOwner(item) || item.ConfigVersion != snapshot.ConfigVersion || item.UserID != snapshot.UserID || item.GetScope() != snapshot.GetScope() || item.TeamID != snapshot.TeamID {
			return nil, ErrExecutionUnavailable
		}
		retryingKnownFailure := item.Status == ScheduleStatusCompleted && item.IsOneTime() &&
			item.LastExecution != nil && item.LastExecution.Status == "failed" && item.LastExecution.Retryable
		if item.Status != ScheduleStatusActive && !retryingKnownFailure {
			return nil, ErrExecutionUnavailable
		}
		pending := &PendingExecution{
			ExecutionID: m.ids.New(), SessionID: m.ids.New(),
			ClaimedAt: now, ExpiresAt: now.Add(ExecutionLeaseDuration),
			ConfigVersion: item.ConfigVersion, AwaitingStart: true, Manual: true,
		}
		if item.IsOneTime() && item.PendingExecution == nil {
			item.Status = ScheduleStatusActive
			item.PendingExecution = pending
		} else {
			for id, execution := range item.ManualExecutions {
				if !execution.ExpiresAt.After(now) {
					delete(item.ManualExecutions, id)
				}
			}
			if item.ManualExecutions == nil {
				item.ManualExecutions = make(map[string]*PendingExecution)
			}
			item.ManualExecutions[pending.ExecutionID] = pending
		}
		item.UpdatedAt = m.clock.Now()
		if err := m.saveSchedule(ctx, item, true); err == nil {
			*snapshot = *item
			return pending, nil
		} else if !errors.IsConflict(err) {
			return nil, err
		}
	}
	return nil, ErrExecutionUnavailable
}

func pendingScheduleExecution(item *Schedule, executionID string) *PendingExecution {
	if pending := item.PendingExecution; pending != nil && pending.ExecutionID == executionID {
		return pending
	}
	return item.ManualExecutions[executionID]
}

// BeginClaim consumes the permission to create or reuse a session before either
// side effect. An interrupted dispatch may be reconciled, but never repeated.
func (m *KubernetesManager) BeginClaim(ctx context.Context, id, executionID, sessionID string, expiresUnix int64) error {
	return m.begin(ctx, id, executionID, sessionID, expiresUnix, nil)
}
func (m *KubernetesManager) begin(ctx context.Context, id, executionID, sessionID string, expiresUnix int64, admit func(*Schedule, *PendingExecution) bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for range 3 {
		item, err := m.loadSchedule(ctx, id)
		if err != nil {
			return err
		}
		pending := pendingScheduleExecution(item, executionID)
		// A one-shot can complete while an explicitly requested parallel
		// manual execution is still waiting to enter /start.
		canStart := item.Status == ScheduleStatusActive ||
			(item.Status == ScheduleStatusCompleted && item.ManualExecutions[executionID] != nil)
		if !validOwner(item) || !canStart || pending == nil || pending.ConfigVersion != item.ConfigVersion || !pending.AwaitingStart ||
			pending.SessionID != sessionID || pending.ExpiresAt.Unix() != expiresUnix || !pending.ExpiresAt.After(m.clock.Now()) {
			return ErrExecutionUnavailable
		}
		if admit != nil && !admit(item, pending) {
			return ErrExecutionUnavailable
		}
		pending.AwaitingStart = false
		item.UpdatedAt = m.clock.Now()
		if err := m.saveSchedule(ctx, item, true); !errors.IsConflict(err) {
			return err
		}
	}
	return ErrExecutionUnavailable
}

func (m *KubernetesManager) FinalizeClaim(ctx context.Context, id, executionID string, expiresUnix int64, record ExecutionRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if record.Retryable && (record.Status != "failed" || record.SessionID == "") {
		return ErrExecutionUnavailable
	}
	for range 3 {
		item, err := m.loadSchedule(ctx, id)
		if err != nil {
			return err
		}
		if item.LastExecution != nil && item.LastExecution.ExecutionID == executionID {
			return nil
		}
		for _, past := range item.ExecutionHistory {
			if past.ExecutionID == executionID {
				return nil
			}
		}
		pending := pendingScheduleExecution(item, executionID)
		if !validOwner(item) || pending == nil || pending.ConfigVersion != item.ConfigVersion || !pending.ExpiresAt.After(m.clock.Now()) || pending.ExpiresAt.Unix() != expiresUnix || record.ExecutionID != "" && record.ExecutionID != executionID || record.SessionID != "" && !record.SessionReused && record.SessionID != pending.SessionID {
			return ErrExecutionUnavailable
		}
		if pending.AwaitingStart && (record.Status == "success" ||
			(item.Status != ScheduleStatusActive && item.ManualExecutions[executionID] == nil)) {
			return ErrExecutionUnavailable
		}
		// Once admitted, even a failed result can represent a lost response
		// after creating a session or delivering a message.
		// A manual one-shot is terminal even when /start returned before the
		// admission response was observed. That unknown outcome must stay blocked;
		// only a failure tied to a created terminal session is marked retryable.
		terminal := pending == item.PendingExecution && item.IsOneTime() && (!pending.AwaitingStart || pending.Manual)
		nextAt := item.NextExecutionAt
		if !pending.Manual && !terminal {
			now := m.clock.Now()
			if item.IsOneTime() {
				retryAt := now.Add(time.Minute)
				nextAt = &retryAt
			} else {
				nextAt, err = CalculateNextExecution(item, now)
				if err != nil {
					fallback := now.Add(time.Hour)
					nextAt = &fallback
				}
			}
		}
		record.ExecutionID = executionID
		recordExecution(item, record)
		item.ExecutionCount++
		if pending == item.PendingExecution {
			item.PendingExecution = nil
		} else {
			delete(item.ManualExecutions, executionID)
		}
		item.NextExecutionAt = nextAt
		if terminal {
			item.Status = ScheduleStatusCompleted
		}
		if item.Status == ScheduleStatusCompleted {
			item.NextExecutionAt = nil
		}
		item.UpdatedAt = m.clock.Now()
		if err := m.saveSchedule(ctx, item, true); !errors.IsConflict(err) {
			return err
		}
	}
	return ErrExecutionUnavailable
}

// RecordExecution records an execution attempt
func (m *KubernetesManager) RecordExecution(ctx context.Context, id string, record ExecutionRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	schedule, err := m.loadSchedule(ctx, id)
	if err != nil {
		return err
	}

	recordExecution(schedule, record)
	schedule.ExecutionCount++
	schedule.UpdatedAt = m.clock.Now()

	if err := m.saveSchedule(ctx, schedule, true); err != nil {
		return fmt.Errorf("failed to save schedule: %w", err)
	}

	return nil
}

func appendExecutionHistory(history []ExecutionRecord, record ExecutionRecord) []ExecutionRecord {
	history = append(history, record)
	if len(history) > MaxExecutionHistory {
		history = history[len(history)-MaxExecutionHistory:]
	}
	return history
}

func recordExecution(schedule *Schedule, record ExecutionRecord) {
	// Seed history from the legacy last_execution field on the first write after
	// upgrading, so the last known attempt is not discarded during migration.
	if len(schedule.ExecutionHistory) == 0 && schedule.LastExecution != nil {
		schedule.ExecutionHistory = appendExecutionHistory(schedule.ExecutionHistory, *schedule.LastExecution)
	}
	schedule.ExecutionHistory = appendExecutionHistory(schedule.ExecutionHistory, record)
	schedule.LastExecution = &record
}

// UpdateNextExecution updates the next execution time for a schedule
func (m *KubernetesManager) UpdateNextExecution(ctx context.Context, id string, nextAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	schedule, err := m.loadSchedule(ctx, id)
	if err != nil {
		return err
	}

	schedule.NextExecutionAt = &nextAt
	schedule.UpdatedAt = m.clock.Now()

	if err := m.saveSchedule(ctx, schedule, true); err != nil {
		return fmt.Errorf("failed to save schedule: %w", err)
	}

	return nil
}

// loadSchedule loads a single schedule from its Kubernetes Secret
func (m *KubernetesManager) loadSchedule(ctx context.Context, id string) (*Schedule, error) {
	secretName := scheduleSecretName(id)
	secret, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, ErrScheduleNotFound{ID: id}
		}
		return nil, fmt.Errorf("failed to get schedule secret: %w", err)
	}

	data, ok := secret.Data[SecretKeySchedule]
	if !ok {
		return nil, fmt.Errorf("schedule secret missing data key: %s", SecretKeySchedule)
	}

	var schedule Schedule
	if err := json.Unmarshal(data, &schedule); err != nil {
		return nil, fmt.Errorf("failed to unmarshal schedule: %w", err)
	}

	if schedule.ID != id {
		return nil, ErrExecutionUnavailable
	}
	schedule.resourceVersion = secret.ResourceVersion
	if teamID := secret.Annotations[AnnotationScheduleTeamID]; teamID != "" {
		if schedule.TeamID != "" && schedule.TeamID != teamID {
			return nil, ErrExecutionUnavailable
		}
		schedule.TeamID = teamID
	}
	return &schedule, nil
}

// loadAllSchedules loads all schedules from Kubernetes Secrets using label selector
func (m *KubernetesManager) loadAllSchedules(ctx context.Context) ([]*Schedule, error) {
	return m.loadSchedules(ctx, fmt.Sprintf("%s=true", LabelSchedule))
}

func (m *KubernetesManager) loadSchedules(ctx context.Context, labelSelector string) ([]*Schedule, error) {
	secrets, err := m.client.CoreV1().Secrets(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labelSelector,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list schedule secrets: %w", err)
	}

	result := make([]*Schedule, 0, len(secrets.Items))
	for _, secret := range secrets.Items {
		// Skip legacy secret
		if secret.Name == LegacyScheduleSecretName {
			continue
		}

		data, ok := secret.Data[SecretKeySchedule]
		if !ok {
			continue
		}

		var schedule Schedule
		if err := json.Unmarshal(data, &schedule); err != nil {
			continue
		}

		// Prefer team_id from annotation over JSON data
		// Use the annotation value as-is (should be in slash format: org/team-slug)
		if annotationTeamID, ok := secret.Annotations[AnnotationScheduleTeamID]; ok && annotationTeamID != "" {
			if schedule.TeamID != "" && schedule.TeamID != annotationTeamID {
				continue
			}
			schedule.TeamID = annotationTeamID
		}

		result = append(result, &schedule)
	}

	return result, nil
}

// saveSchedule saves a schedule to its own Kubernetes Secret
func (m *KubernetesManager) saveSchedule(ctx context.Context, schedule *Schedule, update bool) error {
	data, err := json.Marshal(schedule)
	if err != nil {
		return fmt.Errorf("failed to marshal schedule: %w", err)
	}

	secretName := scheduleSecretName(schedule.ID)
	labels := map[string]string{
		LabelSchedule:       "true",
		LabelScheduleID:     schedule.ID,
		LabelScheduleScope:  string(schedule.GetScope()),
		LabelScheduleUserID: kubelabel.HashValue(schedule.UserID),
	}
	annotations := make(map[string]string)
	if schedule.TeamID != "" {
		// Use hash for label to avoid issues with "/" in team IDs
		labels[LabelScheduleTeamID] = kubelabel.HashValue(schedule.TeamID)
		// Store original team_id in annotation for restoration
		annotations[AnnotationScheduleTeamID] = schedule.TeamID
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			ResourceVersion: schedule.resourceVersion,
			Namespace:       m.namespace,
			Labels:          labels,
			Annotations:     annotations,
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			SecretKeySchedule: data,
		},
	}

	if update {
		_, err = m.client.CoreV1().Secrets(m.namespace).Update(ctx, secret, metav1.UpdateOptions{})
	} else {
		_, err = m.client.CoreV1().Secrets(m.namespace).Create(ctx, secret, metav1.CreateOptions{})
	}
	return err
}

// deleteScheduleSecret deletes a schedule's Kubernetes Secret
func (m *KubernetesManager) deleteScheduleSecret(ctx context.Context, id string) error {
	secretName := scheduleSecretName(id)
	opts := metav1.DeleteOptions{}
	if g, ok := ctx.Value(deleteKey{}).(grant[deleteOp]); ok {
		current, err := m.loadSchedule(ctx, id)
		if err != nil {
			return err
		}
		if g.id != id || g.owner != current.UserID || g.team != current.TeamID || g.scope != current.GetScope() || g.version != current.ConfigVersion || g.revision != current.resourceVersion {
			return ErrExecutionUnavailable
		}
		if g.revision != "" {
			opts.Preconditions = &metav1.Preconditions{ResourceVersion: &g.revision}
		}
	}
	err := m.client.CoreV1().Secrets(m.namespace).Delete(ctx, secretName, opts)
	if err != nil {
		if errors.IsNotFound(err) {
			return ErrScheduleNotFound{ID: id}
		}
		return fmt.Errorf("failed to delete schedule secret: %w", err)
	}
	return nil
}

// MigrateFromLegacy migrates schedules from the legacy single-Secret format
// to individual Secrets per schedule. This is idempotent - schedules that
// already exist as individual Secrets are skipped. The legacy Secret is
// preserved after migration for backup purposes.
func (m *KubernetesManager) MigrateFromLegacy(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check if legacy Secret exists
	legacySecret, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, LegacyScheduleSecretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			log.Printf("[SCHEDULE_MIGRATION] No legacy secret found, skipping migration")
			return nil
		}
		return fmt.Errorf("failed to get legacy secret: %w", err)
	}

	// Parse legacy schedules
	data, ok := legacySecret.Data[LegacySecretKeySchedules]
	if !ok {
		log.Printf("[SCHEDULE_MIGRATION] Legacy secret has no schedules data, skipping migration")
		return nil
	}

	var sd schedulesData
	if err := json.Unmarshal(data, &sd); err != nil {
		return fmt.Errorf("failed to unmarshal legacy schedules: %w", err)
	}

	if len(sd.Schedules) == 0 {
		log.Printf("[SCHEDULE_MIGRATION] No schedules in legacy secret, skipping migration")
		return nil
	}

	log.Printf("[SCHEDULE_MIGRATION] Found %d schedules in legacy secret, starting migration", len(sd.Schedules))

	migratedCount := 0
	skippedCount := 0
	errorCount := 0

	for _, schedule := range sd.Schedules {
		// Check if individual Secret already exists
		secretName := scheduleSecretName(schedule.ID)
		_, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err == nil {
			// Schedule already migrated
			log.Printf("[SCHEDULE_MIGRATION] Schedule %s already exists, skipping", schedule.ID)
			skippedCount++
			continue
		}
		if !errors.IsNotFound(err) {
			log.Printf("[SCHEDULE_MIGRATION] Error checking schedule %s: %v, continuing", schedule.ID, err)
			errorCount++
			continue
		}

		// Migrate schedule to individual Secret
		if err := m.saveSchedule(ctx, schedule, false); err != nil {
			log.Printf("[SCHEDULE_MIGRATION] Failed to migrate schedule %s: %v, continuing", schedule.ID, err)
			errorCount++
			continue
		}

		log.Printf("[SCHEDULE_MIGRATION] Migrated schedule %s (%s)", schedule.ID, schedule.Name)
		migratedCount++
	}

	log.Printf("[SCHEDULE_MIGRATION] Migration complete: %d migrated, %d skipped, %d errors",
		migratedCount, skippedCount, errorCount)

	return nil
}
