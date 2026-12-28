package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	sessionallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	sessionAllocationSecretPrefix = "agentapi-session-allocation-"
	sessionAllocationDataKey      = "request.json"
)

// CreateSession creates a session by submitting a SessionAllocationRequest when
// the leader-elected allocator is enabled. Tests and non-server usage fall back
// to direct allocation when the allocator has not been started.
func (m *KubernetesSessionManager) CreateSession(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	return telemetry.Operation(ctx, "services.KubernetesSessionManager.CreateSession", func(ctx context.Context) (entities.Session, error) {
		return m.createSession(ctx, id, req, webhookPayload)
	}, telemetry.Bool("session.allocator_enabled", m.isSessionAllocatorEnabled()))
}

func (m *KubernetesSessionManager) createSession(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	cleanupRoute, err := m.prepareBuiltInDirectRuntime(ctx, id, req)
	if err != nil {
		return nil, err
	}
	created := false
	defer func() {
		if !created && cleanupRoute != nil {
			cleanupRoute()
		}
	}()
	var session entities.Session
	if !m.isSessionAllocatorEnabled() {
		session, err = m.allocateSessionDirect(ctx, id, req, webhookPayload)
	} else {
		session, err = m.submitSessionAllocation(ctx, id, req, webhookPayload)
	}
	created = err == nil
	return session, err
}

func (m *KubernetesSessionManager) prepareBuiltInDirectRuntime(ctx context.Context, id string, req *entities.RunServerRequest) (func(), error) {
	m.mutex.RLock()
	repo := m.sessionRouteRepo
	m.mutex.RUnlock()
	if repo == nil || req == nil || req.ParentRuntime != nil || (req.ProvisionSettings != nil && req.ProvisionSettings.ParentRuntime != nil) {
		return nil, nil
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("create built-in runtime credential: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)
	digest := sha256.Sum256([]byte(token))
	endpoint := strings.TrimRight(m.k8sConfig.ProvisionerProxyURL, "/")
	if endpoint == "" {
		endpoint = fmt.Sprintf("http://control.%s.svc.cluster.local:8080", m.namespace)
	}
	runtime := &sessionsettings.ParentRuntimeConfig{
		Enabled: true, Endpoint: endpoint, SessionID: id, Token: token, Generation: 1,
	}
	now := time.Now().UTC()
	route := &portrepos.SessionRoute{
		SessionID: id, RemoteSessionID: id, Transport: portrepos.SessionRouteTransportDirectRuntime,
		RuntimeTokenHash: hex.EncodeToString(digest[:]), Generation: 1, UserID: req.UserID,
		Scope: string(req.Scope), TeamID: req.TeamID, Tags: req.Tags, StartedAt: now,
		AgentType: req.AgentType, InitialMessage: req.InitialMessage, Status: "creating", StatusUpdatedAt: now,
		ContextTemplateID: req.ContextTemplateID,
		SettingsName:      settingsNameForRequest(req), AuthorizedSecretIDs: append([]string(nil), req.ProfileSecretIDs...), AuthorizedSecretReferences: append([]entities.ProfileSecretReference(nil), req.ProfileSecretReferences...),
	}
	if err := repo.Save(ctx, route); err != nil {
		return nil, fmt.Errorf("save built-in direct runtime route: %w", err)
	}
	req.ParentRuntime = runtime
	if req.ProvisionSettings != nil {
		settingsCopy := *req.ProvisionSettings
		settingsCopy.ParentRuntime = runtime
		req.ProvisionSettings = &settingsCopy
	}
	return func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := repo.Delete(cleanupCtx, id); err != nil {
			log.Printf("[SESSION_ROUTE] Warning: failed to clean up built-in route %s: %v", id, err)
		}
	}, nil
}

func settingsNameForRequest(req *entities.RunServerRequest) string {
	if req == nil {
		return ""
	}
	if req.SettingsTeamID != "" {
		return req.SettingsTeamID
	}
	if req.Scope == entities.ScopeTeam && req.TeamID != "" {
		return req.TeamID
	}
	return req.UserID
}

// CreateSessionDirect allocates a session on this manager without submitting it
// to the cluster-wide allocator. External session manager workers use this to
// ensure the remote session ID they report matches the concrete local session.
func (m *KubernetesSessionManager) CreateSessionDirect(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	return telemetry.Operation(ctx, "services.KubernetesSessionManager.CreateSessionDirect", func(ctx context.Context) (entities.Session, error) {
		return m.allocateSessionDirect(ctx, id, req, webhookPayload)
	})
}

func (m *KubernetesSessionManager) submitSessionAllocation(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	return telemetry.Operation(ctx, "services.KubernetesSessionManager.submitSessionAllocation", func(ctx context.Context) (entities.Session, error) {
		return m.submitSessionAllocationRequest(ctx, id, req, webhookPayload)
	})
}

func (m *KubernetesSessionManager) submitSessionAllocationRequest(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	allocation := &sessionallocation.AllocationRequest{
		SessionID:      id,
		Request:        req,
		WebhookPayload: webhookPayload,
		Status:         sessionallocation.StatusPending,
		Requirements:   sessionRequirements(req),
		UpdatedAt:      time.Now().UTC(),
	}
	if err := m.saveSessionAllocation(ctx, allocation); err != nil {
		return nil, fmt.Errorf("failed to submit session allocation: %w", err)
	}
	if err := m.notifySessionAllocation(ctx); err != nil {
		log.Printf("[SESSION_ALLOCATOR] Warning: failed to notify allocation request %s: %v", id, err)
	}

	return entities.NewProxySessionWithStatus(id, req.UserID, req.Scope, req.TeamID, req.Tags, allocation.UpdatedAt, "creating"), nil
}

func (m *KubernetesSessionManager) isSessionAllocatorEnabled() bool {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	return m.sessionAllocatorEnabled
}

func (m *KubernetesSessionManager) setSessionAllocatorEnabled(enabled bool) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.sessionAllocatorEnabled = enabled
}

func (m *KubernetesSessionManager) SetSessionAllocatorEnabled(enabled bool) {
	m.setSessionAllocatorEnabled(enabled)
}

func (m *KubernetesSessionManager) SetSessionAllocationNotifier(notifier sessionallocation.Notifier) {
	if notifier == nil {
		return
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.sessionAllocationNotifier = notifier
}

func sessionRequirements(req *entities.RunServerRequest) sessionallocation.Requirements {
	return sessionallocation.RequirementsFromRunServerRequest(req)
}

func sessionAllocationSecretName(sessionID string) string {
	return sessionAllocationSecretPrefix + sessionID
}

func (m *KubernetesSessionManager) readAllocation(ctx context.Context, id string) (*sessionallocation.AllocationRequest, *corev1.Secret, error) {
	if id == "" || ctx.Err() != nil {
		return nil, nil, errAllocationConflict
	}
	sec, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, sessionAllocationSecretName(id), metav1.GetOptions{})
	if err != nil {
		return nil, nil, err
	}
	var req sessionallocation.AllocationRequest
	if json.Unmarshal(sec.Data[sessionAllocationDataKey], &req) != nil || req.SessionID != id || sec.Labels["agentapi.proxy/session-id"] != id || sec.Labels["agentapi.proxy/session-allocation"] != "true" || sec.Labels["agentapi.proxy/session-allocation-status"] != string(req.Status) || (sec.Labels["agentapi.proxy/external-session-manager-id"] != "") != (req.ManagerID != "") {
		return nil, nil, errAllocationConflict
	}
	return &req, sec, nil
}
func (m *KubernetesSessionManager) getSessionAllocation(ctx context.Context, id string) (*sessionallocation.AllocationRequest, error) {
	req, _, err := m.readAllocation(ctx, id)
	return req, err
}

// GetSessionAllocation returns the durable allocation request. Allocator
// clients use it to persist dependent state before completion deletes the
// allocation Secret.
func (m *KubernetesSessionManager) GetSessionAllocation(ctx context.Context, sessionID string) (*sessionallocation.AllocationRequest, error) {
	return m.getSessionAllocation(ctx, sessionID)
}

func (m *KubernetesSessionManager) saveSessionAllocation(ctx context.Context, req *sessionallocation.AllocationRequest) error {
	if req == nil || req.SessionID == "" || ctx.Err() != nil {
		return errAllocationConflict
	}
	if req.AllocationID == "" {
		req.AllocationID = rand.Text()
	}
	req.Generation = 1
	if req.Runtime != nil && req.Runtime.Generation > 0 {
		req.Generation = req.Runtime.Generation
	}
	req.UpdatedAt = time.Now().UTC()
	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode session allocation: %w", err)
	}
	name := sessionAllocationSecretName(req.SessionID)
	labels := map[string]string{
		"app.kubernetes.io/managed-by":             "agentapi-proxy",
		"agentapi.proxy/session-id":                req.SessionID,
		"agentapi.proxy/session-allocation":        "true",
		"agentapi.proxy/requirement-sandbox":       fmt.Sprintf("%t", req.Requirements.Sandbox),
		"agentapi.proxy/requirement-dind":          fmt.Sprintf("%t", req.Requirements.DinD),
		"agentapi.proxy/session-allocation-status": string(req.Status),
	}
	if req.Request != nil {
		labels["agentapi.proxy/user-id"] = sanitizeLabelValue(req.Request.UserID)
		scope := req.Request.Scope
		if scope == "" {
			scope = entities.ScopeUser
		}
		labels["agentapi.proxy/scope"] = string(scope)
		if req.Request.TeamID != "" {
			labels["agentapi.proxy/team-id-hash"] = hashTeamID(req.Request.TeamID)
		}
		for key, value := range req.Request.Tags {
			labels["agentapi.proxy/tag-"+sanitizeLabelKey(key)] = sanitizeLabelValue(value)
		}
	}
	if req.ManagerID != "" {
		labels["agentapi.proxy/external-session-manager-id"] = "true"
	}
	if req.Requirements.AgentType != "" {
		labels["agentapi.proxy/agent-type"] = req.Requirements.AgentType
	}

	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: m.namespace,
			Labels:    labels,
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{sessionAllocationDataKey: data},
	}
	created, createErr := m.client.CoreV1().Secrets(m.namespace).Create(ctx, sec, metav1.CreateOptions{})
	err = createErr
	if err == nil {
		m.updateAllocationInformer(created, req.Status)
		m.invalidateSessionAllocationListCache()
		m.invalidateSessionListCache("session allocation save")
	}
	return err
}

// Delete exactly the version seen by cancellation or returned by completion.
func (m *KubernetesSessionManager) deleteSessionAllocation(ctx context.Context, sec *corev1.Secret) error {
	sessionID := sec.Labels["agentapi.proxy/session-id"]
	if ctx.Err() != nil || sessionID == "" || sec.Name != sessionAllocationSecretName(sessionID) {
		return errAllocationConflict
	}
	err := m.client.CoreV1().Secrets(m.namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err == nil {
		m.deleteAllocationFromInformer(sessionID)
		m.invalidateSessionAllocationListCache()
		m.invalidateSessionListCache("session allocation delete")
	}
	return err
}

func (m *KubernetesSessionManager) updateAllocationInformer(secret *corev1.Secret, status sessionallocation.Status) {
	if m.allocationInformer == nil || secret == nil {
		return
	}
	switch status {
	case sessionallocation.StatusPending, sessionallocation.StatusAllocating, sessionallocation.StatusError:
		_ = m.allocationInformer.GetStore().Update(secret.DeepCopy())
	default:
		_ = m.allocationInformer.GetStore().Delete(secret)
	}
}

func (m *KubernetesSessionManager) deleteAllocationFromInformer(sessionID string) {
	if m.allocationInformer == nil {
		return
	}
	_ = m.allocationInformer.GetStore().Delete(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:      sessionAllocationSecretName(sessionID),
		Namespace: m.namespace,
	}})
}

// DeletePendingSessionAllocation removes an allocation that has not produced a
// session yet. Allocating requests can otherwise become permanently orphaned
// when their selected manager disappears after claiming them.
func (m *KubernetesSessionManager) DeletePendingSessionAllocation(ctx context.Context, sessionID string) (bool, error) {
	allocation, sec, err := m.readAllocation(ctx, sessionID)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if allocation.Status != sessionallocation.StatusPending && allocation.Status != sessionallocation.StatusAllocating && allocation.Status != sessionallocation.StatusError {
		return false, nil
	}
	if allocation.ManagerID != "" {
		// First fence completion. A failed CAS must not revoke the winning
		// worker's provision request. A failed cleanup can retry from error.
		if allocation.Status != sessionallocation.StatusError {
			allocation.Status = sessionallocation.StatusError
			allocation.Message = "allocation cancelled"
			allocation.UpdatedAt = time.Now().UTC()
			raw, err := json.Marshal(allocation)
			if err != nil {
				return false, err
			}
			sec.Data[sessionAllocationDataKey] = raw
			sec.Labels["agentapi.proxy/session-allocation-status"] = string(allocation.Status)
			sec, err = m.client.CoreV1().Secrets(m.namespace).Update(ctx, sec, metav1.UpdateOptions{})
			if err != nil {
				return false, err
			}
			m.updateAllocationInformer(sec, allocation.Status)
			m.invalidateSessionAllocationListCache()
		}
		if err := m.revokeAllocationProvision(ctx, sessionID, allocation.AllocationID); err != nil {
			return false, err
		}
	}
	if err := m.deleteSessionAllocation(ctx, sec); err != nil {
		return false, err
	}
	if err := m.notifySessionAllocation(ctx); err != nil {
		log.Printf("[SESSION_ALLOCATOR] Warning: failed to notify after deleting allocation request %s: %v", sessionID, err)
	}
	return true, nil
}

func (m *KubernetesSessionManager) NextSessionAllocation(ctx context.Context, wait time.Duration) (*sessionallocation.AllocationRequest, bool, error) {
	deadline := time.Now().Add(wait)
	for {
		req, ok, err := m.claimNextSessionAllocation(ctx)
		if err != nil || ok || wait <= 0 || time.Now().After(deadline) {
			return req, ok, err
		}
		updates, cancel, err := m.subscribeSessionAllocation(ctx)
		if err != nil {
			return nil, false, err
		}
		req, ok, err = m.claimNextSessionAllocation(ctx)
		if err != nil || ok {
			cancel()
			return req, ok, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			cancel()
			return nil, false, nil
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Done():
			timer.Stop()
			cancel()
			return nil, false, ctx.Err()
		case <-timer.C:
			cancel()
			return nil, false, nil
		case <-updates:
			timer.Stop()
			cancel()
		}
	}
}

func (m *KubernetesSessionManager) claimNextSessionAllocation(ctx context.Context) (*sessionallocation.AllocationRequest, bool, error) {
	secrets, err := m.client.CoreV1().Secrets(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "agentapi.proxy/session-allocation=true,!agentapi.proxy/external-session-manager-id,agentapi.proxy/session-allocation-status=pending",
	})
	if err != nil {
		return nil, false, fmt.Errorf("list session allocations: %w", err)
	}
	return m.claimAllocationSettings(ctx, secrets, "")
}

func (m *KubernetesSessionManager) SubmitExternalSessionAllocation(ctx context.Context, managerID, sessionID string, settings *sessionsettings.SessionSettings, req *entities.RunServerRequest, runtime *sessionallocation.RuntimeBootstrap) error {
	if managerID == "" || sessionID == "" || req == nil || settings == nil || settings.Session.ID != "" && settings.Session.ID != sessionID {
		return errAllocationConflict
	}
	id := rand.Text()
	if err := m.createProvisionRequest(ctx, &ProvisionRequest{AllocationID: id, RequestID: sessionID + "-provision-" + rand.Text(), SessionID: sessionID, Type: provisionRequestType, Settings: settings, Status: "pending", UpdatedAt: time.Now().UTC()}); err != nil {
		return fmt.Errorf("failed to create external provision request: %w", err)
	}
	allocation := &sessionallocation.AllocationRequest{
		SessionID: sessionID,
		ManagerID: managerID, AllocationID: id,
		Request:           req,
		ProvisionSettings: settings,
		Status:            sessionallocation.StatusPending,
		Requirements:      sessionRequirements(req),
		UpdatedAt:         time.Now().UTC(),
		Runtime:           runtime,
		RuntimeProfile:    m.ExternalRuntimeProfile(),
	}
	if err := m.saveSessionAllocation(ctx, allocation); err != nil {
		if cleanupErr := m.revokeAllocationProvision(context.WithoutCancel(ctx), sessionID, id); cleanupErr != nil {
			return errors.Join(err, cleanupErr)
		}
		return fmt.Errorf("failed to submit external session allocation: %w", err)
	}
	if err := m.notifySessionAllocation(ctx); err != nil {
		log.Printf("[EXTERNAL_SESSION_ALLOCATOR] Warning: failed to notify allocation request %s: %v", sessionID, err)
	}
	return nil
}

func (m *KubernetesSessionManager) NextExternalSessionAllocation(ctx context.Context, managerID string, wait time.Duration) (*sessionallocation.AllocationRequest, bool, error) {
	deadline := time.Now().Add(wait)
	for {
		req, ok, err := m.claimNextExternalSessionAllocation(ctx, managerID)
		if err != nil || ok || wait <= 0 || time.Now().After(deadline) {
			return req, ok, err
		}
		updates, cancel, err := m.subscribeSessionAllocation(ctx)
		if err != nil {
			return nil, false, err
		}
		req, ok, err = m.claimNextExternalSessionAllocation(ctx, managerID)
		if err != nil || ok {
			cancel()
			return req, ok, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			cancel()
			return nil, false, nil
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Done():
			timer.Stop()
			cancel()
			return nil, false, ctx.Err()
		case <-timer.C:
			cancel()
			return nil, false, nil
		case <-updates:
			timer.Stop()
			cancel()
		}
	}
}

func (m *KubernetesSessionManager) claimNextExternalSessionAllocation(ctx context.Context, managerID string) (*sessionallocation.AllocationRequest, bool, error) {
	if managerID == "" {
		return nil, false, fmt.Errorf("managerID is required")
	}
	secrets, err := m.client.CoreV1().Secrets(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "agentapi.proxy/session-allocation=true,agentapi.proxy/external-session-manager-id,agentapi.proxy/session-allocation-status=pending",
	})
	if err != nil {
		return nil, false, fmt.Errorf("list external session allocations: %w", err)
	}
	return m.claimAllocationSettings(ctx, secrets, managerID)
}

var errAllocationConflict = errors.New("allocation no longer matches claim")

type completionGrant struct {
	ctx      context.Context
	session  string
	external bool
	result   sessionallocation.AllocationResult
}

func (m *KubernetesSessionManager) CompleteExternalSessionAllocation(ctx context.Context, id string, r sessionallocation.AllocationResult) (*sessionallocation.AllocationRequest, error) {
	return m.commitAllocationResult(completionGrant{ctx, id, true, r})
}
func (m *KubernetesSessionManager) CompleteSessionAllocation(ctx context.Context, id string, r sessionallocation.AllocationResult) (*sessionallocation.AllocationRequest, error) {
	return m.commitAllocationResult(completionGrant{ctx, id, false, r})
}
func (m *KubernetesSessionManager) commitAllocationResult(g completionGrant) (*sessionallocation.AllocationRequest, error) {
	if g.ctx == nil || g.external != (g.result.ManagerID != "") {
		return nil, errAllocationConflict
	}
	req, sec, err := m.readAllocation(g.ctx, g.session)
	if err != nil {
		return nil, err
	}
	if err := validateSessionAllocationCompletion(req, g.result); err != nil {
		return nil, err
	}
	if !g.result.MatchesClaim(req) {
		return nil, errAllocationConflict
	}
	req.Status, req.Message, req.AllocatedSessionID = g.result.Status, g.result.Message, g.result.AllocatedSessionID
	req.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	sec.Data[sessionAllocationDataKey] = raw
	sec.Labels["agentapi.proxy/session-allocation-status"] = string(req.Status)
	saved, err := m.client.CoreV1().Secrets(m.namespace).Update(g.ctx, sec, metav1.UpdateOptions{})
	if err != nil {
		return nil, err
	}
	m.updateAllocationInformer(saved, req.Status)
	m.invalidateSessionAllocationListCache()
	m.invalidateSessionListCache("session allocation completion")
	if g.external && g.result.Status == sessionallocation.StatusError {
		if err := m.revokeAllocationProvision(g.ctx, g.session, req.AllocationID); err != nil {
			return nil, err
		}
	}

	if err := m.notifySessionAllocation(g.ctx); err != nil {
		return nil, err
	}
	if req.Status == sessionallocation.StatusAssigned {
		if err := m.deleteSessionAllocation(context.WithoutCancel(g.ctx), saved); err != nil {
			log.Printf("[SESSION_ALLOCATOR] completed allocation cleanup failed for %s", g.session)
		}
	}
	req.ProvisionSettings = nil
	req.Runtime = nil
	req.WebhookPayload = nil
	req.RuntimeProfile = nil
	return req, nil
}

func validateSessionAllocationCompletion(req *sessionallocation.AllocationRequest, result sessionallocation.AllocationResult) error {
	if req.Status != sessionallocation.StatusAllocating {
		return fmt.Errorf("session allocation %s is %s, want allocating", req.SessionID, req.Status)
	}
	if result.Status != sessionallocation.StatusAssigned && result.Status != sessionallocation.StatusError {
		return fmt.Errorf("invalid session allocation completion status %q", result.Status)
	}
	if result.Status == sessionallocation.StatusAssigned && result.AllocatedSessionID == "" {
		return errors.New("assigned session allocation requires allocated session ID")
	}
	return nil
}

func (m *KubernetesSessionManager) notifySessionAllocation(ctx context.Context) error {
	m.mutex.RLock()
	notifier := m.sessionAllocationNotifier
	m.mutex.RUnlock()
	if notifier == nil {
		return nil
	}
	return notifier.Notify(ctx)
}

func (m *KubernetesSessionManager) subscribeSessionAllocation(ctx context.Context) (<-chan struct{}, func(), error) {
	m.mutex.RLock()
	notifier := m.sessionAllocationNotifier
	m.mutex.RUnlock()
	if notifier == nil {
		ch := make(chan struct{})
		return ch, func() { close(ch) }, nil
	}
	return notifier.Subscribe(ctx)
}

func (m *KubernetesSessionManager) allocationProxyURL() string {
	proxyURL := strings.TrimRight(m.k8sConfig.ProvisionerProxyURL, "/")
	if proxyURL != "" {
		return proxyURL
	}
	return fmt.Sprintf("http://control.%s.svc.cluster.local:8080", m.namespace)
}

func (m *KubernetesSessionManager) AllocationProxyURL() string {
	return m.allocationProxyURL()
}

// The selected Secret and its resourceVersion are the snapshot that grants
// access. Never refetch a newer version to overwrite a concurrent claim.
type allocationSettingsGrant struct {
	ctx              context.Context
	manager, session string
	version          string
	generation       int64
}

func (m *KubernetesSessionManager) claimAllocationSettings(ctx context.Context, secrets *corev1.SecretList, manager string) (*sessionallocation.AllocationRequest, bool, error) {
	for i := range secrets.Items {
		sec := &secrets.Items[i]
		id := sec.Labels["agentapi.proxy/session-id"]
		if id == "" || sec.Name != sessionAllocationSecretName(id) {
			continue
		}
		var req sessionallocation.AllocationRequest
		if json.Unmarshal(sec.Data[sessionAllocationDataKey], &req) != nil || req.Status != sessionallocation.StatusPending || req.ManagerID != manager || req.SessionID != id {
			continue
		}
		g := allocationSettingsGrant{ctx: ctx, session: id, manager: manager, version: sec.ResourceVersion}
		if req.Runtime != nil {
			g.generation = req.Runtime.Generation
		}
		if err := m.commitAllocationSettings(g, sec, &req); err != nil {
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				continue
			}
			return nil, false, err
		}
		current, err := m.getSessionAllocation(ctx, id)
		if err != nil {
			return nil, false, err
		}
		if current.Status != sessionallocation.StatusAllocating || current.ManagerID != manager || current.AllocationID != req.AllocationID || current.Generation != req.Generation {
			return nil, false, errAllocationConflict
		}
		return current, true, nil
	}
	return nil, false, nil
}

func (m *KubernetesSessionManager) commitAllocationSettings(g allocationSettingsGrant, sec *corev1.Secret, req *sessionallocation.AllocationRequest) error {
	if g.ctx == nil || g.ctx.Err() != nil || g.session == "" || req.SessionID != g.session || req.ManagerID != g.manager || sec.ResourceVersion != g.version || sec.Name != sessionAllocationSecretName(g.session) || req.Status != sessionallocation.StatusPending {
		return fmt.Errorf("invalid allocation grant")
	}
	if settings := req.ProvisionSettings; settings != nil {
		if settings.Session.ID != "" && settings.Session.ID != g.session {
			return fmt.Errorf("allocation settings session mismatch")
		}
		if parent := settings.ParentRuntime; parent != nil && parent.Enabled && (parent.SessionID != g.session || req.Runtime != nil && parent.Generation != g.generation) {
			return fmt.Errorf("allocation runtime mismatch")
		}
	}
	// Legacy pending rows acquire a fresh identity at their first claim.
	if req.AllocationID == "" {
		req.AllocationID = rand.Text()
	}
	if req.Generation <= 0 {
		req.Generation = max(int64(1), g.generation)
	}
	req.Status = sessionallocation.StatusAllocating
	req.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	sec.Data[sessionAllocationDataKey] = raw
	sec.Labels["agentapi.proxy/session-allocation-status"] = string(req.Status)
	updated, err := m.client.CoreV1().Secrets(m.namespace).Update(g.ctx, sec, metav1.UpdateOptions{})
	if err != nil {
		return err
	}
	m.updateAllocationInformer(updated, req.Status)
	m.invalidateSessionAllocationListCache()
	m.invalidateSessionListCache("session allocation claim")
	return nil
}
