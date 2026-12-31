package services

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"

	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

const (
	provisionRequestType       = "provision"
	provisionerTokenSecretName = "agentapi-provisioner-token"
	provisionerTokenSecretKey  = "token"
)

// ProvisionerConnectRequest is sent by a session Pod when agent-provisioner starts.
type ProvisionerConnectRequest struct {
	SessionID          string   `json:"session_id"`
	PodName            string   `json:"pod_name"`
	Namespace          string   `json:"namespace"`
	ProvisionerVersion string   `json:"provisioner_version,omitempty"`
	Capabilities       []string `json:"capabilities,omitempty"`
}

// ProvisionRequestStatusUpdate is sent by a session Pod as provisioning progresses.
type ProvisionRequestStatusUpdate struct {
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
	PodName   string `json:"pod_name,omitempty"`
}

// ProvisionRequest is the shared provisioning request document persisted in a Kubernetes Secret.
type ProvisionRequest struct {
	AllocationID string                           `json:"allocation_id,omitempty"`
	RequestID    string                           `json:"request_id"`
	SessionID    string                           `json:"session_id"`
	Type         string                           `json:"type"`
	Settings     *sessionsettings.SessionSettings `json:"settings,omitempty"`
	Status       string                           `json:"status"`
	Message      string                           `json:"message,omitempty"`
	ErrorCode    string                           `json:"error_code,omitempty"`
	ClaimedBy    string                           `json:"claimed_by,omitempty"`
	UpdatedAt    time.Time                        `json:"updated_at"`
}

func (m *KubernetesSessionManager) ValidateProvisionerToken(token string) bool {
	return m.k8sConfig != nil && m.k8sConfig.ProvisionerToken != "" && hmac.Equal([]byte(token), []byte(m.k8sConfig.ProvisionerToken))
}

const sessionControlTokenContext = "session-control-auth:v1\x00"
const sessionTeamCapabilityContext = "session-team-capability:v1\x00"

func deriveSessionControlToken(masterKey, sessionID string) string {
	mac := hmac.New(sha256.New, []byte(masterKey))
	_, _ = mac.Write([]byte(sessionControlTokenContext))
	_, _ = mac.Write([]byte(sessionID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func deriveSessionTeamCapability(masterKey, sessionID string, teamIDs []string) string {
	mac := hmac.New(sha256.New, []byte(masterKey))
	_, _ = mac.Write([]byte(sessionTeamCapabilityContext))
	_, _ = mac.Write([]byte(sessionID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(strings.Join(teamIDs, ",")))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func validateSessionControlToken(masterKey, sessionID, token string) bool {
	if masterKey == "" || sessionID == "" || token == "" {
		return false
	}
	expected := deriveSessionControlToken(masterKey, sessionID)
	return hmac.Equal([]byte(expected), []byte(token))
}

func (m *KubernetesSessionManager) ValidateSessionControlToken(sessionID, token string) bool {
	if m.k8sConfig == nil || sessionID == "" || token == "" {
		return false
	}
	if validateSessionControlToken(m.k8sConfig.ProvisionerToken, sessionID, token) {
		return true
	}
	// Pre-warmed Pods can survive a provisioner master-key rotation. Their
	// original token is still private to that Pod, so validate it directly
	// against the workload addressed by this session ID. This preserves stock
	// without turning the old credential back into a shared/global credential.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pods, err := m.client.CoreV1().Pods(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "agentapi.proxy/session-id=" + sessionID,
	})
	if err != nil || len(pods.Items) != 1 || pods.Items[0].DeletionTimestamp != nil {
		return false
	}
	for _, container := range pods.Items[0].Spec.Containers {
		for _, env := range container.Env {
			if env.Name == "PROVISIONER_TOKEN" && env.Value != "" && hmac.Equal([]byte(env.Value), []byte(token)) {
				return true
			}
		}
	}
	return false
}

func (m *KubernetesSessionManager) ensureProvisionerToken(ctx context.Context) error {
	if m.k8sConfig.ProvisionerToken != "" {
		return nil
	}
	sec, err := loadOrCreateProvisionerSecret(ctx, m.client.CoreV1().Secrets(m.namespace), provisionerTokenSecretName, "")
	if err == nil {
		m.k8sConfig.ProvisionerToken = string(sec.Data[provisionerTokenSecretKey])
	}
	return err
}

// LoadOrCreateAPISigningKey imports a configured key once. Validate the
// persisted value even after losing a concurrent create to another replica.
func LoadOrCreateAPISigningKey(ctx context.Context, secrets typedcorev1.SecretInterface, name, configured string) (string, error) {
	sec, err := loadOrCreateProvisionerSecret(ctx, secrets, name, configured)
	if err != nil {
		return "", err
	}
	token := sec.Data[provisionerTokenSecretKey]
	switch string(sec.Data["token-format"]) {
	case "":
		// Legacy and automatically generated keys use 32 hex-encoded bytes.
		raw, err := hex.DecodeString(string(token))
		if err != nil || len(raw) != 32 {
			return "", errors.New("invalid stored API signing key")
		}
	case "opaque-v1":
	// Explicit credentials are preserved byte for byte.
	default:
		return "", errors.New("unknown API signing key format")
	}
	if configured != "" && !hmac.Equal([]byte(configured), token) {
		return "", errors.New("AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN differs from the stored API signing key")
	}
	return string(token), nil
}

// loadOrCreateProvisionerSecret uses initial only on first creation. A concurrent
// creator's record wins, so callers must check it against any configured key.
func loadOrCreateProvisionerSecret(ctx context.Context, secrets typedcorev1.SecretInterface, name, initial string) (*corev1.Secret, error) {
	load := func() (*corev1.Secret, error) {
		sec, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		if len(sec.Data[provisionerTokenSecretKey]) == 0 {
			return nil, fmt.Errorf("provisioner token Secret %s has no %q key", name, provisionerTokenSecretKey)
		}
		return sec, nil
	}
	sec, err := load()
	if !apierrors.IsNotFound(err) {
		return sec, err
	}
	data := make(map[string][]byte)
	if initial != "" {
		// Configured keys are opaque and may not be hex. Keep the format
		// marker inside the encrypted document, alongside the original bytes.
		data[provisionerTokenSecretKey] = []byte(initial)
		data["token-format"] = []byte("opaque-v1")
	} else {
		token, err := generateProvisionerToken()
		if err != nil {
			return nil, err
		}
		data[provisionerTokenSecretKey] = []byte(token)
	}
	sec = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{
			"app.kubernetes.io/managed-by":     "agentapi-proxy",
			"agentapi.proxy/provisioner-token": "true",
		}},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	created, err := secrets.Create(ctx, sec, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return load()
	}
	return created, err
}

func generateProvisionerToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate provisioner token: %w", err)
	}
	return fmt.Sprintf("%x", b[:]), nil
}

func provisionRequestSecretName(sessionID string) string {
	return fmt.Sprintf("agentapi-provision-request-%s", sessionID)
}

func (m *KubernetesSessionManager) CreateProvisionRequest(ctx context.Context, session *KubernetesSession) error {
	settings := session.ProvisionSettings()
	if settings == nil {
		return fmt.Errorf("session %s has no provision settings", session.id)
	}
	req := &ProvisionRequest{
		RequestID: session.id + "-provision-" + rand.Text(),
		SessionID: session.id,
		Type:      provisionRequestType,
		Settings:  settings,
		Status:    "pending",
		UpdatedAt: time.Now().UTC(),
	}
	return m.createProvisionRequest(ctx, req)
}

func (m *KubernetesSessionManager) CreateProvisionRequestFromSettings(ctx context.Context, sessionID string, settings *sessionsettings.SessionSettings) error {
	if settings == nil {
		return fmt.Errorf("session %s has no provision settings", sessionID)
	}
	return m.createProvisionRequest(ctx, &ProvisionRequest{
		RequestID: sessionID + "-provision-" + rand.Text(),
		SessionID: sessionID,
		Type:      provisionRequestType,
		Settings:  settings,
		Status:    "pending",
		UpdatedAt: time.Now().UTC(),
	})
}

func (p *ProvisionRequest) claimableBy(pod string) bool {
	return pod != "" && p.Status == "pending" && (p.ClaimedBy == "" || p.ClaimedBy == pod)
}

func (p *ProvisionRequest) claim(pod string) {
	p.Status = "claimed"
	p.ClaimedBy = pod
	p.UpdatedAt = time.Now().UTC()
}

// advance returns false for an acknowledged retry. Session effects belong to
// the caller that commits the transition.
func (p *ProvisionRequest) advance(id string, update ProvisionRequestStatusUpdate) (bool, error) {
	if id == "" || p.RequestID != id {
		return false, fmt.Errorf("provision request id mismatch")
	}
	if update.PodName == "" || p.ClaimedBy != update.PodName {
		return false, fmt.Errorf("provision status update must come from the claim owner")
	}
	switch update.Status {
	case "provisioning", "ready", "error":
	default:
		return false, fmt.Errorf("invalid provision status %q", update.Status)
	}
	if p.Status == update.Status {
		return false, nil
	}
	if p.Status != "claimed" && p.Status != "provisioning" {
		return false, fmt.Errorf("cannot update provision request from %q to %q", p.Status, update.Status)
	}
	p.Status = update.Status
	p.Message = update.Message
	p.ErrorCode = update.ErrorCode
	p.UpdatedAt = time.Now().UTC()
	return true, nil
}

func (m *KubernetesSessionManager) ConnectProvisioner(ctx context.Context, req ProvisionerConnectRequest) error {
	_, err := m.mutateProvisionRequest(ctx, req.SessionID, func(p *ProvisionRequest) (bool, error) {
		// Replacement Pods need the original settings and bootstrap credentials.
		if req.PodName == "" || p.Status != "ready" || p.ClaimedBy == req.PodName {
			return false, nil
		}
		var generation [16]byte
		if _, err := rand.Read(generation[:]); err != nil {
			return false, err
		}
		p.RequestID = fmt.Sprintf("%s-provision-%x", p.SessionID, generation)
		p.Status = "pending"
		p.ClaimedBy = req.PodName
		p.Message = ""
		p.ErrorCode = ""
		p.UpdatedAt = time.Now().UTC()
		return true, nil
	})
	return err
}

func (m *KubernetesSessionManager) ClaimProvisionRequest(ctx context.Context, sessionID, podName string) (*ProvisionRequest, bool, error) {
	claimed, err := m.mutateProvisionRequest(ctx, sessionID, func(p *ProvisionRequest) (bool, error) {
		if !p.claimableBy(podName) || !m.provisionAllocationCurrent(ctx, p) {
			return false, nil
		}
		p.claim(podName)
		return true, nil
	})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	return claimed, claimed != nil, err
}

func (m *KubernetesSessionManager) UpdateProvisionRequestStatus(ctx context.Context, sessionID, requestID string, req ProvisionRequestStatusUpdate) error {
	applied, err := m.mutateProvisionRequest(ctx, sessionID, func(p *ProvisionRequest) (bool, error) {
		if !m.provisionAllocationCurrent(ctx, p) {
			return false, errAllocationConflict
		}
		return p.advance(requestID, req)
	})
	if err != nil || applied == nil {
		return err
	}
	m.invalidateSessionListCache("provision request status update")

	if sess, ok := m.GetSession(sessionID).(*KubernetesSession); ok {
		sess.applyProvisionRequestStatus(applied)
		if applied.Status == "error" && applied.ErrorCode == "codex_auth_required" {
			go m.notifyCodexAuthRequired(sess)
		}
	}
	return nil
}

// A report and an asynchronous observer can both see the same committed
// result. Apply it only once to this session and ignore older projections.
func (s *KubernetesSession) applyProvisionRequestStatus(p *ProvisionRequest) {
	s.provisionStatusMu.Lock()
	defer s.provisionStatusMu.Unlock()
	if !p.UpdatedAt.After(s.provisionStatusAt) {
		return
	}
	s.provisionStatusAt = p.UpdatedAt
	switch p.Status {
	case "provisioning":
		s.SetStatus("starting")
	case "ready":
		s.SetStatusMessage("")
		s.SetErrorCode("")
		if s.Status() != "running" {
			s.SetStatus("active")
		}
	case "error":
		s.SetStatusMessage(p.Message)
		s.SetErrorCode(p.ErrorCode)
		s.SetStatus("error")
	}
}

func (s *KubernetesSession) setStartingBeforeProvision() {
	s.provisionStatusMu.Lock()
	defer s.provisionStatusMu.Unlock()
	if s.provisionStatusAt.IsZero() {
		s.SetStatus("starting")
	}
}

func (m *KubernetesSessionManager) waitForPullProvisioner(ctx context.Context, session *KubernetesSession) bool {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
			p, err := m.getProvisionRequest(ctx, session.id)
			if err != nil {
				log.Printf("[K8S_SESSION] Failed to read provision request for session %s: %v", session.id, err)
				continue
			}
			switch p.Status {
			case "ready", "error":
				session.applyProvisionRequestStatus(p)
				return p.Status == "ready"
			default:
				log.Printf("[K8S_SESSION] Pull provisioner status for session %s: %s", session.id, p.Status)
			}
		}
	}
}

func (m *KubernetesSessionManager) getProvisionRequest(ctx context.Context, sessionID string) (*ProvisionRequest, error) {
	p, _, err := m.readProvisionRequest(ctx, sessionID)
	return p, err
}

func (m *KubernetesSessionManager) readProvisionRequest(ctx context.Context, sessionID string) (*ProvisionRequest, *corev1.Secret, error) {
	sec, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, provisionRequestSecretName(sessionID), metav1.GetOptions{})
	if err != nil {
		return nil, nil, err
	}
	var req ProvisionRequest
	if err := json.Unmarshal(sec.Data["request.json"], &req); err != nil {
		return nil, nil, fmt.Errorf("decode provision request: %w", err)
	}
	if sessionID == "" || req.SessionID != sessionID || req.RequestID == "" || sec.Labels["agentapi.proxy/session-id"] != sessionID || sec.Labels["agentapi.proxy/provision-request"] != "true" {
		return nil, nil, fmt.Errorf("provision target mismatch")
	}
	return &req, sec, nil
}

func (m *KubernetesSessionManager) mutateProvisionRequest(ctx context.Context, sessionID string, change func(*ProvisionRequest) (bool, error)) (*ProvisionRequest, error) {
	var committed *ProvisionRequest
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		p, sec, err := m.readProvisionRequest(ctx, sessionID)
		if err != nil {
			return err
		}
		previous := p.UpdatedAt
		changed, err := change(p)
		if err != nil || !changed {
			return err
		}
		if !p.UpdatedAt.After(previous) {
			p.UpdatedAt = previous.Add(time.Nanosecond)
		}
		data, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("encode provision request: %w", err)
		}
		// The Secret retains the resourceVersion read with the request. A
		// concurrent update forces us to reread and re-evaluate the transition.
		sec.Data["request.json"] = data
		if _, err := m.client.CoreV1().Secrets(m.namespace).Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
			return err
		}
		committed = p
		return nil
	})
	return committed, err
}

func (m *KubernetesSessionManager) createProvisionRequest(ctx context.Context, req *ProvisionRequest) error {
	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode provision request: %w", err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      provisionRequestSecretName(req.SessionID),
			Namespace: m.namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":     "agentapi-proxy",
				"agentapi.proxy/session-id":        req.SessionID,
				"agentapi.proxy/provision-request": "true",
			},
			OwnerReferences: m.sessionServiceOwnerReferences(ctx, req.SessionID),
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"request.json": data},
	}
	_, err = m.client.CoreV1().Secrets(m.namespace).Create(ctx, secret, metav1.CreateOptions{})
	return err
}

func (m *KubernetesSessionManager) deleteProvisionRequest(ctx context.Context, sessionID string) error {
	// Session cleanup must also remove incomplete requests. Only the linked
	// allocation rollback needs to decode the request and compare its ID.
	name := provisionRequestSecretName(sessionID)
	sec, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		if sessionID == "" || sec.Name != name || sec.Labels["agentapi.proxy/session-id"] != sessionID || sec.Labels["agentapi.proxy/provision-request"] != "true" {
			return errAllocationConflict
		}
		err = m.client.CoreV1().Secrets(m.namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion}})
	}
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (m *KubernetesSessionManager) DeleteProvisionRequest(ctx context.Context, sessionID string) error {
	err := m.deleteProvisionRequest(ctx, sessionID)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// CurrentProvisionClaim reopens the exact persisted claim just before
// disclosure. A replacement, cancellation or terminal report invalidates it.
func (m *KubernetesSessionManager) CurrentProvisionClaim(ctx context.Context, session, id, pod string) (*ProvisionRequest, bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	p, err := m.getProvisionRequest(ctx, session)
	if err != nil || !p.matchesClaim(session, id, pod) || !m.provisionAllocationCurrent(ctx, p) {
		return nil, false
	}
	return p, true
}
func (p *ProvisionRequest) matchesClaim(session, id, pod string) bool {
	return p != nil && session != "" && id != "" && pod != "" && p.SessionID == session && p.RequestID == id && p.ClaimedBy == pod && p.Status == "claimed" && (p.Settings == nil || p.Settings.Session.ID == "" || p.Settings.Session.ID == session)
}

// A cancellation can race a provision claim or reuse of the same session name.
// Never remove a replacement request, even on submission rollback.
func (m *KubernetesSessionManager) revokeAllocationProvision(ctx context.Context, session, id string) error {
	p, sec, err := m.readProvisionRequest(ctx, session)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.AllocationID != id {
		return nil
	}
	err = m.client.CoreV1().Secrets(m.namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// Assigned allocations are removed after completion. Cancellation leaves
// an error fence until the linked provision request has been removed.
func (m *KubernetesSessionManager) provisionAllocationCurrent(ctx context.Context, p *ProvisionRequest) bool {
	if p.AllocationID == "" {
		return true
	}
	a, err := m.getSessionAllocation(ctx, p.SessionID)
	return apierrors.IsNotFound(err) || err == nil && a.AllocationID == p.AllocationID && a.Status != sessionallocation.StatusError
}
