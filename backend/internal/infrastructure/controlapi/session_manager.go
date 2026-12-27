package controlapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"github.com/takutakahashi/agentapi-proxy/pkg/utils"
)

// SessionManager is a worker-side port that delegates every session operation
// to HTTP APIs. Trigger-backed creation uses the normal /start API; lifecycle
// operations use the control API. It has no Kubernetes dependency.
type SessionManager struct {
	baseURL, token    string
	controlPath       string
	sessionAPIURL     string
	executionTokenKey string
	client            *http.Client
	slackAssignments  sync.Map
}

type slackAssignment struct {
	BotID, Channel, ThreadTS, WorkspaceID, MemberID string
}

func assignmentFromTags(tags map[string]string) slackAssignment {
	return slackAssignment{BotID: tags["slackbot_id"], Channel: tags["slack_channel"], ThreadTS: tags["slack_thread_ts"], WorkspaceID: tags["slack_workspace_id"], MemberID: tags["slack_member_id"]}
}

// HTTPStatusError preserves the response status so callers can distinguish a
// permanent authentication/contract failure from a transient API outage.
type HTTPStatusError struct {
	Method     string
	Path       string
	StatusCode int
	Body       string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("control API %s %s returned %d: %s", e.Method, e.Path, e.StatusCode, e.Body)
}

type sessionInfo struct {
	ID            string                 `json:"id"`
	UserID        string                 `json:"user_id"`
	Scope         entities.ResourceScope `json:"scope"`
	TeamID        string                 `json:"team_id"`
	Tags          map[string]string      `json:"tags"`
	Status        string                 `json:"status"`
	StatusMessage string                 `json:"status_message,omitempty"`
	StartedAt     time.Time              `json:"started_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	LastMessageAt time.Time              `json:"last_message_at"`
	SessionReused bool                   `json:"session_reused,omitempty"`
	Description   string                 `json:"description,omitempty"`
}

type ScheduleJob struct {
	LeaseExpiresUnix int64                 `json:"lease_expires_unix"`
	ScheduleID       string                `json:"schedule_id"`
	ExecutionID      string                `json:"execution_id"`
	SessionID        string                `json:"session_id"`
	ExecutionToken   string                `json:"execution_token"`
	StartRequest     entities.StartRequest `json:"start_request"`
}

func (m *SessionManager) CleanupGitHubBrokerLeases(ctx context.Context) error {
	return m.do(ctx, http.MethodPost, "/internal/worker/github-broker/cleanup", nil, nil)
}

func (m *SessionManager) ClaimDueSchedules(ctx context.Context) ([]ScheduleJob, error) {
	var result struct {
		Jobs []ScheduleJob `json:"jobs"`
	}
	err := m.do(ctx, http.MethodPost, "/internal/worker/schedules/claim-due", nil, &result)
	return result.Jobs, err
}

func (m *SessionManager) StartScheduledSession(ctx context.Context, apiURL string, job ScheduleJob) (string, bool, error) {
	return m.startSession(ctx, apiURL, job.StartRequest, job.ExecutionToken, job.ExecutionID)
}

func (m *SessionManager) startSession(ctx context.Context, apiURL string, start entities.StartRequest, token, executionID string) (string, bool, error) {
	type startResult struct {
		id     string
		reused bool
	}
	result, err := telemetry.LoggedOperation(ctx, "controlapi.StartSession", func(operationCtx context.Context) (startResult, error) {
		id, reused, requestErr := m.startSessionRequest(operationCtx, apiURL, start, token, executionID)
		return startResult{id: id, reused: reused}, requestErr
	}, telemetry.String("session.execution_id", executionID), telemetry.Bool("session.reuse_requested", len(start.ReuseMatchTags) > 0))
	return result.id, result.reused, err
}

func (m *SessionManager) startSessionRequest(ctx context.Context, apiURL string, start entities.StartRequest, token, executionID string) (string, bool, error) {
	data, err := m.startSessionResponse(ctx, apiURL, start, token, executionID, false)
	if err != nil {
		return "", false, err
	}
	var result struct {
		SessionID     string `json:"session_id"`
		SessionReused bool   `json:"session_reused"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", false, err
	}
	if result.SessionID == "" {
		return "", false, fmt.Errorf("session creation API returned no session_id")
	}
	return result.SessionID, result.SessionReused, nil
}

func (m *SessionManager) startSessionResponse(ctx context.Context, apiURL string, start entities.StartRequest, token, executionID string, dryRun bool) ([]byte, error) {
	body, err := json.Marshal(start)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(apiURL, "/") + "/start"
	if dryRun {
		endpoint += "?dry_run=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", executionID)
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("session creation API returned %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, nil
}

func (m *SessionManager) FinalizeSchedule(ctx context.Context, job ScheduleJob, status, sessionID, message string, sessionReused, retryable bool) error {
	return m.do(ctx, http.MethodPost, "/internal/worker/schedules/"+url.PathEscape(job.ScheduleID)+"/finalize", map[string]any{"lease_expires_unix": job.LeaseExpiresUnix, "execution_id": job.ExecutionID, "session_id": sessionID, "status": status, "error": message, "session_reused": sessionReused, "retryable": retryable}, nil)
}

func (m *SessionManager) TriggerSessionTTLCleanup(ctx context.Context) error {
	return m.do(ctx, http.MethodPost, "/internal/worker/session-ttl-deletions/execute", nil, nil)
}

func NewSessionManager(baseURL, token string) *SessionManager {
	// Stock creation waits for a Kubernetes workload to become ready. Keep the
	// transport timeout above the session manager's 120-second pod start timeout
	// so the caller does not cancel an otherwise healthy startup prematurely.
	return &SessionManager{baseURL: strings.TrimRight(baseURL, "/"), token: token, controlPath: "/internal/worker", client: utils.NewHTTPClient(utils.HTTPClientConfig{Timeout: 150 * time.Second})}
}

// WithControlPath selects a restricted control-plane API surface.
func (m *SessionManager) WithControlPath(path string) *SessionManager {
	if cleaned := strings.TrimRight(path, "/"); strings.HasPrefix(cleaned, "/internal/") {
		m.controlPath = cleaned
	}
	return m
}

func (m *SessionManager) WithExecutionTokenSigningKey(key string) *SessionManager {
	m.executionTokenKey = key
	return m
}

func (m *SessionManager) CompleteSlackIdentity(ctx context.Context, workspaceID, memberID, eventID, code string) error {
	return m.do(ctx, http.MethodPost, "/internal/slack-worker/slack-identities/complete", map[string]string{
		"workspace_id": workspaceID, "member_id": memberID, "channel_type": "im", "event_id": eventID, "code": code,
	}, nil)
}

func (m *SessionManager) RegisterManagedSlackWorkspace(ctx context.Context, workspaceID string) error {
	return m.do(ctx, http.MethodPost, "/internal/slack-worker/managed-workspace", map[string]string{
		"workspace_id": workspaceID,
	}, nil)
}

func (m *SessionManager) ResolveSlackHome(ctx context.Context, workspaceID, memberID string) (slackbot.SlackHomePrincipal, error) {
	query := url.Values{"workspace_id": {workspaceID}, "member_id": {memberID}}
	var result struct {
		Owner string `json:"owner"`
	}
	err := m.do(ctx, http.MethodGet, "/internal/slack-worker/slack-home/resolve?"+query.Encode(), nil, &result)
	return slackbot.SlackHomePrincipal{Owner: result.Owner}, err
}

func (m *SessionManager) ListAttachableSlackSessions(ctx context.Context, assignment slackbot.SlackSessionAssignment) ([]slackbot.SlackSessionSummary, error) {
	query := url.Values{
		"slackbot_id": {assignment.BotID}, "workspace_id": {assignment.WorkspaceID}, "member_id": {assignment.MemberID},
	}
	var infos []sessionInfo
	if err := m.do(ctx, http.MethodGet, "/internal/slack-worker/attachable-sessions?"+query.Encode(), nil, &infos); err != nil {
		return nil, err
	}
	result := make([]slackbot.SlackSessionSummary, 0, len(infos))
	for _, info := range infos {
		result = append(result, slackbot.SlackSessionSummary{ID: info.ID, Status: info.Status, Description: info.Description})
	}
	return result, nil
}

func (m *SessionManager) AttachSlackSession(ctx context.Context, sessionID string, assignment slackbot.SlackSessionAssignment) (slackbot.SlackSessionSummary, error) {
	body := map[string]string{
		"slackbot_id": assignment.BotID, "channel": assignment.Channel, "thread_ts": assignment.ThreadTS,
		"workspace_id": assignment.WorkspaceID, "member_id": assignment.MemberID,
	}
	var info sessionInfo
	if err := m.do(ctx, http.MethodPost, "/internal/slack-worker/sessions/"+url.PathEscape(sessionID)+"/attach", body, &info); err != nil {
		return slackbot.SlackSessionSummary{}, err
	}
	m.slackAssignments.Store(sessionID, slackAssignment{
		BotID: assignment.BotID, Channel: assignment.Channel, ThreadTS: assignment.ThreadTS,
		WorkspaceID: assignment.WorkspaceID, MemberID: assignment.MemberID,
	})
	return slackbot.SlackSessionSummary{ID: info.ID, Status: info.Status, Description: info.Description}, nil
}

func (m *SessionManager) CreateSession(ctx context.Context, id string, request *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	isTrigger := request.Tags["slackbot_id"] != "" || request.Tags["schedule_id"] != "" || request.Tags["webhook_id"] != ""
	if isTrigger && (m.controlPath == "/internal/worker" || m.controlPath == "/internal/slack-worker") {
		session, err := m.startTriggerSession(ctx, id, request, webhookPayload)
		if err == nil && m.controlPath == "/internal/slack-worker" {
			m.slackAssignments.Store(session.ID(), assignmentFromTags(request.Tags))
		}
		return session, err
	}
	var info sessionInfo
	if err := m.do(ctx, http.MethodPost, m.controlPath+"/sessions/"+url.PathEscape(id), request, &info); err != nil {
		return nil, err
	}
	if m.controlPath == "/internal/slack-worker" {
		m.slackAssignments.Store(info.ID, assignmentFromTags(info.Tags))
	}
	return info.entity(), nil
}
func (m *SessionManager) GetSession(id string) entities.Session {
	session, _ := m.GetSessionContext(context.Background(), id)
	return session
}

// GetSessionContext returns one session while preserving control API errors.
// Runtime-readiness waiters use it so a temporary list failure cannot be
// mistaken for a missing or failed session.
func (m *SessionManager) GetSessionContext(ctx context.Context, id string) (entities.Session, error) {
	sessions, err := m.ListSessionsContext(ctx, entities.SessionFilter{})
	if err != nil {
		return nil, err
	}
	for _, session := range sessions {
		if session.ID() == id {
			return session, nil
		}
	}
	return nil, nil
}
func (m *SessionManager) ListSessions(filter entities.SessionFilter) []entities.Session {
	result, _ := m.ListSessionsContext(context.Background(), filter)
	return result
}
func (m *SessionManager) ListSessionsContext(ctx context.Context, filter entities.SessionFilter) ([]entities.Session, error) {
	return telemetry.LoggedOperation(ctx, "controlapi.ListSessions", func(operationCtx context.Context) ([]entities.Session, error) {
		return m.listSessionsContext(operationCtx, filter)
	}, telemetry.Int64("session.filter_tag_count", int64(len(filter.Tags))))
}

func (m *SessionManager) listSessionsContext(ctx context.Context, filter entities.SessionFilter) ([]entities.Session, error) {
	query := make(url.Values)
	if filter.UserID != "" {
		query.Set("user_id", filter.UserID)
	}
	if filter.Status != "" {
		query.Set("status", filter.Status)
	}
	if filter.Scope != "" {
		query.Set("scope", string(filter.Scope))
	}
	if filter.TeamID != "" {
		query.Set("team_id", filter.TeamID)
	}
	if len(filter.TeamIDs) > 0 {
		query.Set("team_ids", strings.Join(filter.TeamIDs, ","))
	}
	keys := make([]string, 0, len(filter.Tags))
	for key := range filter.Tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		query.Set("tag."+key, filter.Tags[key])
	}
	if filter.SlackReplyMemberID != "" {
		query.Set("reply_member_id", filter.SlackReplyMemberID)
	}
	path := m.controlPath + "/sessions"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var infos []sessionInfo
	if err := m.do(ctx, http.MethodGet, path, nil, &infos); err != nil {
		return nil, err
	}
	result := make([]entities.Session, 0, len(infos))
	for _, info := range infos {
		if m.controlPath == "/internal/slack-worker" {
			m.slackAssignments.Store(info.ID, assignmentFromTags(info.Tags))
		}
		session := info.entity()
		if matches(session, filter) {
			result = append(result, session)
		}
	}
	return result, nil
}
func (m *SessionManager) DeleteSession(id string) error {
	return m.do(context.Background(), http.MethodDelete, m.controlPath+"/sessions/"+url.PathEscape(id), nil, nil)
}
func (m *SessionManager) SendMessage(ctx context.Context, id, message string) error {
	body := map[string]string{"message": message}
	if value, ok := m.slackAssignments.Load(id); ok {
		a := value.(slackAssignment)
		body["slackbot_id"], body["channel"], body["thread_ts"], body["workspace_id"], body["member_id"] = a.BotID, a.Channel, a.ThreadTS, a.WorkspaceID, a.MemberID
	}
	return m.do(ctx, http.MethodPost, m.controlPath+"/sessions/"+url.PathEscape(id)+"/messages", body, nil)
}
func (m *SessionManager) StopAgent(ctx context.Context, id string) error {
	body := map[string]string{}
	if value, ok := m.slackAssignments.Load(id); ok {
		a := value.(slackAssignment)
		body["slackbot_id"], body["channel"], body["thread_ts"], body["workspace_id"], body["member_id"] = a.BotID, a.Channel, a.ThreadTS, a.WorkspaceID, a.MemberID
	}
	return m.do(ctx, http.MethodPost, m.controlPath+"/sessions/"+url.PathEscape(id)+"/stop", body, nil)
}

func deliveryAssignmentBody(assignment slackbot.RelayAssignment) map[string]any {
	return map[string]any{
		"slackbot_id": assignment.BotID, "channel": assignment.Channel, "thread_ts": assignment.ThreadTS,
		"workspace_id": assignment.WorkspaceID, "member_id": assignment.MemberID,
	}
}

func (m *SessionManager) EnqueueAgentDelivery(ctx context.Context, assignment slackbot.RelayAssignment, message, idempotencyKey string) (string, error) {
	body := deliveryAssignmentBody(assignment)
	if assignment.ReplyMemberID != "" {
		body["reply_member_id"] = assignment.ReplyMemberID
	}
	body["message"], body["idempotency_key"], body["trace_id"], body["stop_first"] = message, idempotencyKey, idempotencyKey, true
	var delivery entities.Delivery
	err := m.do(ctx, http.MethodPost, "/internal/slack-worker/sessions/"+url.PathEscape(assignment.SessionID)+"/deliveries/agent", body, &delivery)
	return delivery.ID, err
}

func (m *SessionManager) EnqueueSlackDelivery(ctx context.Context, assignment slackbot.RelayAssignment, cursor, message, idempotencyKey string) (string, error) {
	body := deliveryAssignmentBody(assignment)
	body["message"], body["cursor"], body["idempotency_key"], body["trace_id"] = message, cursor, idempotencyKey, idempotencyKey
	var delivery entities.Delivery
	err := m.do(ctx, http.MethodPost, "/internal/slack-worker/sessions/"+url.PathEscape(assignment.SessionID)+"/deliveries/slack", body, &delivery)
	return delivery.ID, err
}

func (m *SessionManager) WaitDelivery(ctx context.Context, id string) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		var delivery entities.Delivery
		if err := m.do(ctx, http.MethodGet, "/internal/slack-worker/deliveries/"+url.PathEscape(id), nil, &delivery); err != nil {
			return err
		}
		switch delivery.Status {
		case entities.OutboxDeliveryDelivered:
			return nil
		case entities.OutboxDeliveryFailed:
			return fmt.Errorf("delivery failed: %s", delivery.LastError)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *SessionManager) ClaimDelivery(ctx context.Context, owner string) (*entities.Delivery, error) {
	var delivery entities.Delivery
	err := m.do(ctx, http.MethodPost, "/internal/slack-worker/deliveries/claim", map[string]any{
		"owner": owner, "destinations": []entities.DeliveryDestination{entities.DeliveryDestinationAgent, entities.DeliveryDestinationSlack},
	}, &delivery)
	if err != nil {
		return nil, err
	}
	if delivery.ID == "" {
		return nil, nil
	}
	return &delivery, nil
}

func (m *SessionManager) CompleteDelivery(ctx context.Context, delivery *entities.Delivery, owner string) error {
	return m.do(ctx, http.MethodPost, "/internal/slack-worker/deliveries/"+url.PathEscape(delivery.ID)+"/complete",
		map[string]any{"owner": owner, "lease_proof": delivery.LeaseProof, "generation": delivery.LeaseGeneration}, nil)
}

func (m *SessionManager) RetryDelivery(ctx context.Context, delivery *entities.Delivery, owner, message string, delay time.Duration) error {
	return m.do(ctx, http.MethodPost, "/internal/slack-worker/deliveries/"+url.PathEscape(delivery.ID)+"/retry",
		map[string]any{"owner": owner, "lease_proof": delivery.LeaseProof, "generation": delivery.LeaseGeneration, "error": message, "delay_ms": delay.Milliseconds()}, nil)
}

func (m *SessionManager) FailDelivery(ctx context.Context, delivery *entities.Delivery, owner, message string) error {
	return m.do(ctx, http.MethodPost, "/internal/slack-worker/deliveries/"+url.PathEscape(delivery.ID)+"/fail",
		map[string]any{"owner": owner, "lease_proof": delivery.LeaseProof, "generation": delivery.LeaseGeneration, "error": message}, nil)
}

func (m *SessionManager) ExecuteAgentDelivery(ctx context.Context, payload entities.AgentDeliveryPayload) error {
	assignment := map[string]string{}
	for key, value := range payload.Assignment {
		assignment[key] = value
	}
	if payload.StopFirst {
		if err := m.do(ctx, http.MethodPost, "/internal/slack-worker/sessions/"+url.PathEscape(payload.SessionID)+"/stop", assignment, nil); err != nil {
			return err
		}
	}
	assignment["message"] = payload.Message
	return m.do(ctx, http.MethodPost, "/internal/slack-worker/sessions/"+url.PathEscape(payload.SessionID)+"/messages", assignment, nil)
}
func (m *SessionManager) GetMessages(context.Context, string) ([]portrepos.Message, error) {
	return nil, fmt.Errorf("messages are not supported by worker control API")
}
func (m *SessionManager) Shutdown(time.Duration) error { return nil }
func (m *SessionManager) CreateStockSession(ctx context.Context, dind bool) error {
	return m.do(ctx, http.MethodPost, "/internal/worker/stock?dind="+strconv.FormatBool(dind), nil, nil)
}
func (m *SessionManager) CountStockSessions(ctx context.Context, dind bool) (int, error) {
	var result struct {
		Count int `json:"count"`
	}
	err := m.do(ctx, http.MethodGet, "/internal/worker/stock?dind="+strconv.FormatBool(dind), nil, &result)
	return result.Count, err
}
func (m *SessionManager) PurgeStaleStockSessions(ctx context.Context) error {
	return m.do(ctx, http.MethodDelete, "/internal/worker/stock", nil, nil)
}

type leaseRequest struct {
	Action     string `json:"action"`
	Identity   string `json:"identity"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

func (m *SessionManager) lease(ctx context.Context, key, identity, action string, duration time.Duration) (bool, error) {
	var result struct {
		Acquired bool `json:"acquired"`
	}
	err := m.do(ctx, http.MethodPost, m.controlPath+"/leases/"+url.PathEscape(key), leaseRequest{Action: action, Identity: identity, DurationMS: duration.Milliseconds()}, &result)
	return result.Acquired, err
}

func (m *SessionManager) Acquire(ctx context.Context, key, identity string, duration time.Duration) (bool, error) {
	return m.lease(ctx, key, identity, "acquire", duration)
}
func (m *SessionManager) Renew(ctx context.Context, key, identity string, duration time.Duration) (bool, error) {
	return m.lease(ctx, key, identity, "renew", duration)
}
func (m *SessionManager) Release(ctx context.Context, key, identity string) (bool, error) {
	return m.lease(ctx, key, identity, "release", 0)
}

func (m *SessionManager) do(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+m.token)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(resp.Body)
		return &HTTPStatusError{Method: method, Path: path, StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if output != nil && resp.StatusCode != http.StatusNoContent {
		return json.NewDecoder(resp.Body).Decode(output)
	}
	return nil
}

func (i sessionInfo) entity() entities.Session {
	tags := make(map[string]string, len(i.Tags)+1)
	for key, value := range i.Tags {
		tags[key] = value
	}
	if i.Description != "" {
		tags["description"] = i.Description
	}
	session := entities.NewProxySessionWithStatus(i.ID, i.UserID, i.Scope, i.TeamID, tags, i.StartedAt, i.Status)
	session.SetUpdatedAt(i.UpdatedAt)
	session.SetLastMessageAt(i.LastMessageAt)
	session.SetStatusMessage(i.StatusMessage)
	session.SetSessionReused(i.SessionReused)
	return session
}
func matches(session entities.Session, filter entities.SessionFilter) bool {
	if filter.UserID != "" && session.UserID() != filter.UserID {
		return false
	}
	if filter.Status != "" && session.Status() != filter.Status {
		return false
	}
	if filter.Scope != "" && session.Scope() != filter.Scope {
		return false
	}
	if filter.TeamID != "" && session.TeamID() != filter.TeamID {
		return false
	}
	for key, value := range filter.Tags {
		if session.Tags()[key] != value {
			return false
		}
	}
	return true
}

func (m *SessionManager) DispatchDelivery(ctx context.Context, d *entities.Delivery, owner string) (*entities.Delivery, error) {
	var out entities.Delivery
	err := m.do(ctx, http.MethodPost, "/internal/slack-worker/deliveries/"+url.PathEscape(d.ID)+"/dispatch", map[string]any{"owner": owner, "generation": d.LeaseGeneration, "lease_proof": d.LeaseProof}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}
