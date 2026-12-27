package repositories

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

const (
	// LabelWebhook is the label key for webhook resources
	LabelWebhook = "agentapi.proxy/webhook"
	// LabelWebhookID is the label key for webhook ID
	LabelWebhookID = "agentapi.proxy/webhook-id"
	// LabelWebhookScope is the label key for webhook scope (user or team)
	LabelWebhookScope = "agentapi.proxy/webhook-scope"
	// LabelWebhookUserID is the label key for webhook user ID
	LabelWebhookUserID = "agentapi.proxy/webhook-user-id"
	// LabelWebhookTeamIDHash is the label key for hashed webhook team ID
	LabelWebhookTeamIDHash = "agentapi.proxy/webhook-team-id-hash"
	// AnnotationWebhookTeamID is the annotation key for original webhook team ID
	AnnotationWebhookTeamID = "agentapi.proxy/webhook-team-id"
	// SecretKeyWebhook is the key in the Secret data for webhook JSON
	SecretKeyWebhook = "webhook.json"
	// WebhookSecretPrefix is the prefix for webhook Secret names
	WebhookSecretPrefix         = "agentapi-webhook-"
	WebhookDeliverySecretPrefix = "agentapi-webhook-delivery-"
	LabelWebhookDelivery        = "agentapi.proxy/webhook-delivery"
	SecretKeyWebhookDelivery    = "delivery.json"
)

// webhookJSON is the JSON representation for storage
type webhookJSON struct {
	Revision string                 `json:"config_revision,omitempty"`
	ID       string                 `json:"id"`
	Name     string                 `json:"name"`
	UserID   string                 `json:"user_id"`
	Scope    entities.ResourceScope `json:"scope,omitempty"`
	TeamID   string                 `json:"team_id,omitempty"`
	Labels   map[string]string      `json:"labels,omitempty"`
	// UserTeams holds the GitHub team slugs of the webhook creator, captured at
	// create/update time.  Persisted so the webhook handler can inject team-level
	// settings without a live auth context.
	UserTeams       []string                      `json:"user_teams,omitempty"`
	Status          entities.WebhookStatus        `json:"status"`
	Type            entities.WebhookType          `json:"type"`
	Secret          string                        `json:"secret"`
	SignatureHeader string                        `json:"signature_header,omitempty"`
	SignatureType   entities.WebhookSignatureType `json:"signature_type,omitempty"`
	SignaturePrefix string                        `json:"signature_prefix,omitempty"`
	GitHub          *webhookGitHubConfigJSON      `json:"github,omitempty"`
	Triggers        []webhookTriggerJSON          `json:"triggers"`
	SessionConfig   *webhookSessionConfigJSON     `json:"session_config,omitempty"`
	MaxSessions     int                           `json:"max_sessions,omitempty"`
	CreatedAt       time.Time                     `json:"created_at"`
	UpdatedAt       time.Time                     `json:"updated_at"`
	LastDelivery    *webhookDeliveryRecordJSON    `json:"last_delivery,omitempty"`
	DeliveryCount   int64                         `json:"delivery_count"`
}

type webhookGitHubConfigJSON struct {
	EnterpriseURL       string   `json:"enterprise_url,omitempty"`
	AllowedEvents       []string `json:"allowed_events,omitempty"`
	AllowedRepositories []string `json:"allowed_repositories,omitempty"`
}

type webhookTriggerJSON struct {
	ID            string                       `json:"id"`
	Name          string                       `json:"name"`
	Priority      int                          `json:"priority"`
	Enabled       bool                         `json:"enabled"`
	Conditions    webhookTriggerConditionsJSON `json:"conditions"`
	SessionConfig *webhookSessionConfigJSON    `json:"session_config,omitempty"`
	StopOnMatch   bool                         `json:"stop_on_match"`
}

type webhookTriggerConditionsJSON struct {
	GitHub     *webhookGitHubConditionsJSON `json:"github,omitempty"`
	GoTemplate string                       `json:"go_template,omitempty"`
}

type webhookGitHubConditionsJSON struct {
	Events       []string `json:"events,omitempty"`
	Actions      []string `json:"actions,omitempty"`
	Branches     []string `json:"branches,omitempty"`
	Repositories []string `json:"repositories,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	BaseBranches []string `json:"base_branches,omitempty"`
	Draft        *bool    `json:"draft,omitempty"`
	Sender       []string `json:"sender,omitempty"`
}

type webhookSessionConfigJSON struct {
	Environment            map[string]string           `json:"environment,omitempty"`
	Tags                   map[string]string           `json:"tags,omitempty"`
	InitialMessageTemplate string                      `json:"initial_message_template,omitempty"`
	ReuseMessageTemplate   string                      `json:"reuse_message_template,omitempty"`
	Params                 *entities.SessionParams     `json:"params,omitempty"`
	ReuseSession           bool                        `json:"reuse_session,omitempty"`
	MountPayload           bool                        `json:"mount_payload,omitempty"`
	SessionProfileID       string                      `json:"session_profile_id,omitempty"`
	WorkspaceSelector      *entities.WorkspaceSelector `json:"workspace_selector,omitempty"`
}

type webhookDeliveryRecordJSON struct {
	ID             string                  `json:"id"`
	ReceivedAt     time.Time               `json:"received_at"`
	Status         entities.DeliveryStatus `json:"status"`
	MatchedTrigger string                  `json:"matched_trigger,omitempty"`
	SessionID      string                  `json:"session_id,omitempty"`
	Error          string                  `json:"error,omitempty"`
	SessionReused  bool                    `json:"session_reused,omitempty"`
}

func webhookDeliverySecretName(webhookID, deliveryID string) string {
	sum := sha256.Sum256([]byte(webhookID + "\x00" + deliveryID))
	return WebhookDeliverySecretPrefix + hex.EncodeToString(sum[:16])
}

// KubernetesWebhookRepository implements WebhookRepository using Kubernetes Secrets
type KubernetesWebhookRepository struct {
	client                      kubernetes.Interface
	namespace                   string
	defaultGitHubEnterpriseHost string
	mu                          sync.RWMutex
}

// NewKubernetesWebhookRepository creates a new KubernetesWebhookRepository
func NewKubernetesWebhookRepository(client kubernetes.Interface, namespace string) *KubernetesWebhookRepository {
	return &KubernetesWebhookRepository{
		client:    client,
		namespace: namespace,
	}
}

// SetDefaultGitHubEnterpriseHost sets the default GitHub Enterprise host for webhook matching
// When set, webhooks without explicit enterprise_url will match against this host
func (r *KubernetesWebhookRepository) SetDefaultGitHubEnterpriseHost(host string) {
	r.defaultGitHubEnterpriseHost = host
}

// webhookSecretName returns the Secret name for a given webhook ID
func webhookSecretName(id string) string {
	return WebhookSecretPrefix + id
}

// Create creates a new webhook
func (r *KubernetesWebhookRepository) Create(ctx context.Context, webhook *entities.Webhook) error {
	if !auth.WebhookCommit[auth.WebhookCreate](ctx, webhook) && !auth.WebhookCommit[auth.WebhookTeamCreate](ctx, webhook) {
		return repositories.ErrResourceOwnershipConflict
	}
	if err := webhook.Validate(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	// Check if webhook already exists
	secretName := webhookSecretName(webhook.ID())
	_, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		return fmt.Errorf("webhook already exists: %s", webhook.ID())
	}
	if !errors.IsNotFound(err) {
		return fmt.Errorf("failed to check webhook existence: %w", err)
	}

	// Generate secret if not provided
	if webhook.Secret() == "" {
		secret, err := generateWebhookSecret(32)
		if err != nil {
			return fmt.Errorf("failed to generate secret: %w", err)
		}
		webhook.SetSecret(secret)
	}

	// Save webhook to its own Secret
	webhook.SetRevision(uuid.NewString())
	if err := r.saveWebhook(ctx, webhook, nil); err != nil {
		return fmt.Errorf("failed to save webhook: %w", err)
	}

	return nil
}

// Get retrieves a webhook by ID
func (r *KubernetesWebhookRepository) Get(ctx context.Context, id string) (*entities.Webhook, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.loadWebhook(ctx, id)
}

// List retrieves webhooks matching the filter
func (r *KubernetesWebhookRepository) List(ctx context.Context, filter repositories.WebhookFilter) ([]*entities.Webhook, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	webhooks, err := r.loadAllWebhooks(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("failed to load webhooks: %w", err)
	}

	var result []*entities.Webhook
	for _, w := range webhooks {
		if filter.UserID != "" && w.UserID() != filter.UserID {
			continue
		}
		if filter.Status != "" && w.Status() != filter.Status {
			continue
		}
		if filter.Type != "" && w.WebhookType() != filter.Type {
			continue
		}
		if filter.Scope != "" && w.Scope() != filter.Scope {
			continue
		}
		if filter.TeamID != "" && w.TeamID() != filter.TeamID {
			continue
		}
		if len(filter.TeamIDs) > 0 && w.Scope() == entities.ScopeTeam {
			teamMatch := false
			for _, teamID := range filter.TeamIDs {
				if w.TeamID() == teamID {
					teamMatch = true
					break
				}
			}
			if !teamMatch {
				continue
			}
		}
		result = append(result, w)
	}

	return result, nil
}

// Update updates an existing webhook
func (r *KubernetesWebhookRepository) Update(ctx context.Context, webhook *entities.Webhook) error {
	if err := webhook.Validate(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	old, previous, err := r.readVersion(ctx, webhook.ID())
	if err != nil {
		return err
	}
	if old.Revision() != webhook.Revision() || old.UserID() != webhook.UserID() || old.Scope() != webhook.Scope() || old.TeamID() != webhook.TeamID() || old.WebhookType() != webhook.WebhookType() || !auth.WebhookCommit[auth.WebhookUpdate](ctx, old) && !auth.WebhookCommit[auth.WebhookRotate](ctx, old) {
		return repositories.ErrResourceOwnershipConflict
	}
	if auth.WebhookCommit[auth.WebhookRotate](ctx, old) {
		// A rotate grant can replace only the signing secret.
		old.SetSecret(webhook.Secret())
		webhook = old
	} else if old.Secret() != webhook.Secret() || old.SignatureType() != webhook.SignatureType() || old.SignatureHeader() != webhook.SignatureHeader() || old.SignaturePrefix() != webhook.SignaturePrefix() {
		if _, ok := auth.IssueWebhook[auth.WebhookRotate](ctx, old.ID(), old); !ok {
			return repositories.ErrResourceOwnershipConflict
		}
	}
	webhook.SetLastDelivery(old.LastDelivery())
	webhook.SetDeliveryCount(old.DeliveryCount())
	webhook.SetRevision(uuid.NewString())
	webhook.SetUpdatedAt(time.Now())

	if err := r.saveWebhook(ctx, webhook, previous); err != nil {
		return fmt.Errorf("failed to save webhook: %w", err)
	}

	return nil
}

// TransferOwnership is the ownership transfer linearization point. It updates
// the Secret with the resourceVersion read alongside the expected owner and
// invalidates delivery metadata and credentials for the former scope.
func (r *KubernetesWebhookRepository) TransferOwnership(ctx context.Context, id string, expected, target repositories.ResourceOwnership) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, webhookSecretName(id), metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return entities.ErrWebhookNotFound{ID: id}
		}
		return fmt.Errorf("failed to get webhook for ownership transfer: %w", err)
	}
	var stored webhookJSON
	if err := json.Unmarshal(secret.Data[SecretKeyWebhook], &stored); err != nil {
		return fmt.Errorf("failed to decode webhook for ownership transfer: %w", err)
	}
	if stored.Scope == "" {
		stored.Scope = entities.ScopeUser
	}
	if stored.ID != id || !auth.WebhookTransferCommit(ctx, r.jsonToEntity(&stored), target.Scope, target.OwnerID, target.TeamID) || stored.Scope != expected.Scope || stored.UserID != expected.OwnerID || stored.TeamID != expected.TeamID {
		return repositories.ErrResourceOwnershipConflict
	}
	stored.Revision = uuid.NewString()
	stored.LastDelivery, stored.DeliveryCount, stored.UserTeams = nil, 0, nil
	stored.Secret, err = generateWebhookSecret(32)
	if err != nil {
		return err
	}
	stored.Scope, stored.UserID, stored.TeamID, stored.UpdatedAt = target.Scope, target.OwnerID, target.TeamID, time.Now()
	if target.Scope != entities.ScopeTeam {
		stored.TeamID = ""
	}
	data, err := json.Marshal(&stored)
	if err != nil {
		return err
	}
	secret.Data[SecretKeyWebhook] = data
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	secret.Labels[LabelWebhookScope], secret.Labels[LabelWebhookUserID] = string(stored.Scope), stored.UserID
	delete(secret.Labels, LabelWebhookTeamIDHash)
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	delete(secret.Annotations, AnnotationWebhookTeamID)
	if stored.TeamID != "" {
		secret.Labels[LabelWebhookTeamIDHash] = services.HashTeamID(stored.TeamID)
		secret.Annotations[AnnotationWebhookTeamID] = stored.TeamID
	}
	if _, err := r.client.CoreV1().Secrets(r.namespace).Update(authzscope.WithOwnershipTransfer(ctx), secret, metav1.UpdateOptions{}); err != nil {
		if errors.IsConflict(err) {
			return repositories.ErrResourceOwnershipConflict
		}
		return fmt.Errorf("failed to transfer webhook ownership: %w", err)
	}
	return nil
}

// Delete removes a webhook by ID
func (r *KubernetesWebhookRepository) Delete(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	secretName := webhookSecretName(id)
	old, previous, err := r.readVersion(ctx, id)
	if err != nil {
		return err
	}
	if !auth.WebhookCommit[auth.WebhookDelete](ctx, old) {
		return repositories.ErrResourceOwnershipConflict
	}
	err = r.client.CoreV1().Secrets(r.namespace).Delete(ctx, secretName, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &previous.ResourceVersion}})
	if err != nil {
		if errors.IsNotFound(err) {
			return entities.ErrWebhookNotFound{ID: id}
		}
		return fmt.Errorf("failed to delete webhook secret: %w", err)
	}
	selector := fmt.Sprintf("%s=true,%s=%s", LabelWebhookDelivery, LabelWebhookID, id)
	if err := r.client.CoreV1().Secrets(r.namespace).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: selector}); err != nil {
		return fmt.Errorf("failed to delete webhook delivery claims: %w", err)
	}

	return nil
}

// ClaimDelivery atomically creates a durable processing claim. Kubernetes
// Secret creation is the cross-replica compare-and-set operation.
func (r *KubernetesWebhookRepository) ClaimDelivery(ctx context.Context, webhookID, deliveryID string) (*entities.WebhookDeliveryRecord, bool, error) {
	if strings.TrimSpace(deliveryID) == "" {
		return nil, false, fmt.Errorf("delivery ID is required")
	}
	w, err := r.Get(ctx, webhookID)
	binding, ok := repositories.WebhookDispatchFor(ctx, w, deliveryID)
	if err != nil || !ok {
		return nil, false, repositories.ErrResourceOwnershipConflict
	}
	encoded, err := json.Marshal(binding)
	if err != nil {
		return nil, false, err
	}
	record := entities.NewWebhookDeliveryRecord(deliveryID, entities.DeliveryStatusProcessing)
	data, err := json.Marshal(deliveryRecordToJSON(record))
	if err != nil {
		return nil, false, fmt.Errorf("failed to marshal delivery claim: %w", err)
	}
	secretName := webhookDeliverySecretName(webhookID, deliveryID)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: r.namespace, Annotations: map[string]string{"agentapi.proxy/dispatch": string(encoded)}, Labels: map[string]string{
			LabelWebhookDelivery: "true", LabelWebhookID: webhookID,
		}},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{SecretKeyWebhookDelivery: data},
	}
	if _, err := r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{}); err == nil {
		return record, true, nil
	} else if !errors.IsAlreadyExists(err) {
		return nil, false, fmt.Errorf("failed to claim delivery: %w", err)
	}
	existing, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return nil, false, fmt.Errorf("failed to read existing delivery claim: %w", err)
	}
	if existing.Annotations["agentapi.proxy/dispatch"] != string(encoded) {
		return nil, false, repositories.ErrResourceOwnershipConflict
	}
	existingRecord, err := deliveryRecordFromData(existing.Data[SecretKeyWebhookDelivery])
	if err != nil {
		return nil, false, err
	}
	return existingRecord, false, nil
}

// CompleteDelivery transitions a claim from processing to exactly one terminal
// state. Repeating the same terminal value is idempotent; a conflicting terminal
// value is rejected.
func (r *KubernetesWebhookRepository) CompleteDelivery(ctx context.Context, webhookID string, record *entities.WebhookDeliveryRecord) error {
	if record == nil || !record.Status().Terminal() {
		return fmt.Errorf("delivery completion requires a terminal status")
	}
	secretName := webhookDeliverySecretName(webhookID, record.ID())
	for attempts := 0; attempts < 3; attempts++ {
		secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("failed to get delivery claim: %w", err)
		}
		w, err := r.Get(ctx, webhookID)
		binding, ok := repositories.WebhookDispatchFor(ctx, w, record.ID())
		if err != nil || !ok || binding.Purpose == "start" {
			return repositories.ErrResourceOwnershipConflict
		}
		encoded, err := json.Marshal(binding)
		if err != nil || secret.Annotations["agentapi.proxy/dispatch"] != string(encoded) {
			return repositories.ErrResourceOwnershipConflict
		}
		current, err := deliveryRecordFromData(secret.Data[SecretKeyWebhookDelivery])
		if err != nil {
			return err
		}
		if current.Status().Terminal() {
			if current.Status() == record.Status() {
				return nil
			}
			return fmt.Errorf("delivery %s already completed as %s", record.ID(), current.Status())
		}
		if current.Status() != entities.DeliveryStatusProcessing {
			return fmt.Errorf("delivery %s has invalid current status %s", record.ID(), current.Status())
		}
		data, err := json.Marshal(deliveryRecordToJSON(record))
		if err != nil {
			return fmt.Errorf("failed to marshal delivery completion: %w", err)
		}
		secret.Data[SecretKeyWebhookDelivery] = data
		if _, err = r.client.CoreV1().Secrets(r.namespace).Update(ctx, secret, metav1.UpdateOptions{}); err == nil {
			return r.RecordDelivery(ctx, webhookID, record)
		} else if !errors.IsConflict(err) {
			return fmt.Errorf("failed to complete delivery: %w", err)
		}
	}
	return fmt.Errorf("failed to complete delivery after conflicts")
}

func deliveryRecordToJSON(record *entities.WebhookDeliveryRecord) webhookDeliveryRecordJSON {
	return webhookDeliveryRecordJSON{ID: record.ID(), ReceivedAt: record.ReceivedAt(), Status: record.Status(), MatchedTrigger: record.MatchedTrigger(), SessionID: record.SessionID(), Error: record.Error(), SessionReused: record.SessionReused()}
}

func deliveryRecordFromData(data []byte) (*entities.WebhookDeliveryRecord, error) {
	var stored webhookDeliveryRecordJSON
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("failed to decode delivery claim: %w", err)
	}
	record := entities.NewWebhookDeliveryRecord(stored.ID, stored.Status)
	record.SetReceivedAt(stored.ReceivedAt)
	record.SetMatchedTrigger(stored.MatchedTrigger)
	record.SetSessionID(stored.SessionID)
	record.SetError(stored.Error)
	record.SetSessionReused(stored.SessionReused)
	return record, nil
}

// FindByGitHubRepository finds webhooks that may match a GitHub webhook
func (r *KubernetesWebhookRepository) FindByGitHubRepository(ctx context.Context, matcher repositories.GitHubMatcher) ([]*entities.Webhook, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	webhooks, err := r.loadAllWebhooks(ctx, repositories.WebhookFilter{})
	if err != nil {
		return nil, fmt.Errorf("failed to load webhooks: %w", err)
	}

	var result []*entities.Webhook
	for _, w := range webhooks {
		// Only GitHub webhooks
		if w.WebhookType() != entities.WebhookTypeGitHub {
			continue
		}

		// Only active webhooks
		if w.Status() != entities.WebhookStatusActive {
			continue
		}

		github := w.GitHub()
		if github != nil {
			// Check enterprise URL match
			// Use webhook's explicit enterprise_url if set, otherwise use the default from config
			webhookEnterpriseURL := github.EnterpriseURL()
			if webhookEnterpriseURL == "" && r.defaultGitHubEnterpriseHost != "" {
				webhookEnterpriseURL = r.defaultGitHubEnterpriseHost
			}
			normalizedWebhookURL := normalizeEnterpriseURL(webhookEnterpriseURL)
			normalizedMatcherURL := normalizeEnterpriseURL(matcher.EnterpriseURL)
			if normalizedWebhookURL != normalizedMatcherURL {
				continue
			}

			// Check allowed events
			if len(github.AllowedEvents()) > 0 {
				eventAllowed := false
				for _, allowedEvent := range github.AllowedEvents() {
					if allowedEvent == matcher.Event {
						eventAllowed = true
						break
					}
				}
				if !eventAllowed {
					continue
				}
			}

			// Check allowed repositories
			if len(github.AllowedRepositories()) > 0 {
				repoAllowed := false
				for _, allowedRepo := range github.AllowedRepositories() {
					if matchWebhookRepository(allowedRepo, matcher.Repository) {
						repoAllowed = true
						break
					}
				}
				if !repoAllowed {
					continue
				}
			}
		}

		result = append(result, w)
	}

	return result, nil
}

// RecordDelivery records a webhook delivery
func (r *KubernetesWebhookRepository) RecordDelivery(ctx context.Context, id string, record *entities.WebhookDeliveryRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	webhook, previous, err := r.readVersion(ctx, id)
	if err != nil {
		return err
	}

	if _, ok := repositories.WebhookDispatchFor(ctx, webhook, record.ID()); !ok {
		return repositories.ErrResourceOwnershipConflict
	}
	webhook.SetLastDelivery(record)
	webhook.IncrementDeliveryCount()

	if err := r.saveWebhook(ctx, webhook, previous); err != nil {
		return fmt.Errorf("failed to save webhook: %w", err)
	}

	return nil
}

// loadWebhook loads a single webhook from its Kubernetes Secret
func (r *KubernetesWebhookRepository) loadWebhook(ctx context.Context, id string) (*entities.Webhook, error) {
	w, _, err := r.readVersion(ctx, id)
	return w, err
}
func (r *KubernetesWebhookRepository) readVersion(ctx context.Context, id string) (*entities.Webhook, *corev1.Secret, error) {
	secretName := webhookSecretName(id)
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, nil, entities.ErrWebhookNotFound{ID: id}
		}
		return nil, nil, fmt.Errorf("failed to get webhook secret: %w", err)
	}

	data, ok := secret.Data[SecretKeyWebhook]
	if !ok {
		return nil, nil, fmt.Errorf("webhook secret missing data key: %s", SecretKeyWebhook)
	}

	var wj webhookJSON
	if err := json.Unmarshal(data, &wj); err != nil {
		return nil, nil, fmt.Errorf("failed to unmarshal webhook: %w", err)
	}

	if wj.ID != id || !consistentWebhook(secret, &wj) {
		return nil, nil, repositories.ErrResourceOwnershipConflict
	}
	return r.jsonToEntity(&wj), secret, nil
}

// loadAllWebhooks loads all webhooks from Kubernetes Secrets
func (r *KubernetesWebhookRepository) loadAllWebhooks(ctx context.Context, filter repositories.WebhookFilter) ([]*entities.Webhook, error) {
	selectorLabels := map[string]string{LabelWebhook: "true"}
	if filter.UserID != "" {
		selectorLabels[LabelWebhookUserID] = filter.UserID
	}
	if filter.Scope != "" {
		selectorLabels[LabelWebhookScope] = string(filter.Scope)
	}
	if filter.TeamID != "" {
		selectorLabels[LabelWebhookTeamIDHash] = services.HashTeamID(filter.TeamID)
	}
	labelSelector := labels.SelectorFromSet(selectorLabels).String()
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labelSelector,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list webhook secrets: %w", err)
	}

	result := make([]*entities.Webhook, 0, len(secrets.Items))
	for _, secret := range secrets.Items {
		data, ok := secret.Data[SecretKeyWebhook]
		if !ok {
			continue
		}

		var wj webhookJSON
		if err := json.Unmarshal(data, &wj); err != nil {
			continue
		}

		if !consistentWebhook(&secret, &wj) {
			continue
		}
		webhook := r.jsonToEntity(&wj)
		result = append(result, webhook)
	}

	return result, nil
}

// saveWebhook saves a webhook to its own Kubernetes Secret
func (r *KubernetesWebhookRepository) saveWebhook(ctx context.Context, webhook *entities.Webhook, previous *corev1.Secret) error {
	wj := r.entityToJSON(webhook)
	data, err := json.Marshal(wj)
	if err != nil {
		return fmt.Errorf("failed to marshal webhook: %w", err)
	}

	secretName := webhookSecretName(webhook.ID())
	labels := map[string]string{
		LabelWebhook:       "true",
		LabelWebhookID:     webhook.ID(),
		LabelWebhookScope:  string(webhook.Scope()),
		LabelWebhookUserID: webhook.UserID(),
	}
	annotations := make(map[string]string)
	if webhook.TeamID() != "" {
		// Use sha256 hash for team-id label to avoid issues with "/" in team IDs
		// The original team_id is stored in annotations for restoration
		labels[LabelWebhookTeamIDHash] = services.HashTeamID(webhook.TeamID())
		annotations[AnnotationWebhookTeamID] = webhook.TeamID()
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        secretName,
			Namespace:   r.namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			SecretKeyWebhook: data,
		},
	}

	if previous == nil {
		_, err = r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
	} else {
		previous.Data[SecretKeyWebhook] = data
		previous.Labels, previous.Annotations = labels, annotations
		_, err = r.client.CoreV1().Secrets(r.namespace).Update(ctx, previous, metav1.UpdateOptions{})
	}
	return err
}

// jsonToEntity converts JSON representation to entity
func (r *KubernetesWebhookRepository) jsonToEntity(wj *webhookJSON) *entities.Webhook {
	webhook := entities.NewWebhook(wj.ID, wj.Name, wj.UserID, wj.Type)
	webhook.SetRevision(wj.Revision)
	if wj.Revision == "" {
		webhook.SetRevision(fmt.Sprintf("legacy-%d-%d", wj.CreatedAt.UnixNano(), wj.UpdatedAt.UnixNano()))
	}
	webhook.SetScope(wj.Scope)
	webhook.SetTeamID(wj.TeamID)
	webhook.SetLabels(wj.Labels)
	if len(wj.UserTeams) > 0 {
		webhook.SetUserTeams(wj.UserTeams)
	}
	webhook.SetStatus(wj.Status)
	webhook.SetSecret(wj.Secret)
	if wj.SignatureHeader != "" {
		webhook.SetSignatureHeader(wj.SignatureHeader)
	}
	if wj.SignatureType != "" {
		webhook.SetSignatureType(wj.SignatureType)
	}
	if wj.SignaturePrefix != "" {
		webhook.SetSignaturePrefix(wj.SignaturePrefix)
	}
	if wj.MaxSessions > 0 {
		webhook.SetMaxSessions(wj.MaxSessions)
	}

	// GitHub config
	if wj.GitHub != nil {
		github := entities.NewWebhookGitHubConfig()
		github.SetEnterpriseURL(wj.GitHub.EnterpriseURL)
		github.SetAllowedEvents(wj.GitHub.AllowedEvents)
		github.SetAllowedRepositories(wj.GitHub.AllowedRepositories)
		webhook.SetGitHub(github)
	}

	// Triggers
	triggers := make([]entities.WebhookTrigger, 0, len(wj.Triggers))
	for _, tj := range wj.Triggers {
		trigger := entities.NewWebhookTrigger(tj.ID, tj.Name)
		trigger.SetPriority(tj.Priority)
		trigger.SetEnabled(tj.Enabled)
		trigger.SetStopOnMatch(tj.StopOnMatch)

		// Conditions
		var conditions entities.WebhookTriggerConditions
		if tj.Conditions.GitHub != nil {
			ghCond := entities.NewWebhookGitHubConditions()
			ghCond.SetEvents(tj.Conditions.GitHub.Events)
			ghCond.SetActions(tj.Conditions.GitHub.Actions)
			ghCond.SetBranches(tj.Conditions.GitHub.Branches)
			ghCond.SetRepositories(tj.Conditions.GitHub.Repositories)
			ghCond.SetLabels(tj.Conditions.GitHub.Labels)
			ghCond.SetPaths(tj.Conditions.GitHub.Paths)
			ghCond.SetBaseBranches(tj.Conditions.GitHub.BaseBranches)
			ghCond.SetDraft(tj.Conditions.GitHub.Draft)
			ghCond.SetSender(tj.Conditions.GitHub.Sender)
			conditions.SetGitHub(ghCond)
		}
		if tj.Conditions.GoTemplate != "" {
			conditions.SetGoTemplate(tj.Conditions.GoTemplate)
		}
		trigger.SetConditions(conditions)

		// Session config
		if tj.SessionConfig != nil {
			trigger.SetSessionConfig(r.sessionConfigJSONToEntity(tj.SessionConfig))
		}

		triggers = append(triggers, trigger)
	}
	webhook.SetTriggers(triggers)

	// Session config
	if wj.SessionConfig != nil {
		webhook.SetSessionConfig(r.sessionConfigJSONToEntity(wj.SessionConfig))
	}

	// Last delivery
	if wj.LastDelivery != nil {
		record := entities.NewWebhookDeliveryRecord(wj.LastDelivery.ID, wj.LastDelivery.Status)
		if !wj.LastDelivery.ReceivedAt.IsZero() {
			record.SetReceivedAt(wj.LastDelivery.ReceivedAt)
		}
		record.SetMatchedTrigger(wj.LastDelivery.MatchedTrigger)
		record.SetSessionID(wj.LastDelivery.SessionID)
		record.SetError(wj.LastDelivery.Error)
		record.SetSessionReused(wj.LastDelivery.SessionReused)
		webhook.SetLastDelivery(record)
	}

	// Restore persisted metadata last because the setters above update timestamps.
	if !wj.CreatedAt.IsZero() {
		webhook.SetCreatedAt(wj.CreatedAt)
	}
	webhook.SetDeliveryCount(wj.DeliveryCount)
	if !wj.UpdatedAt.IsZero() {
		webhook.SetUpdatedAt(wj.UpdatedAt)
	}

	return webhook
}

// entityToJSON converts entity to JSON representation
func (r *KubernetesWebhookRepository) entityToJSON(w *entities.Webhook) *webhookJSON {
	wj := &webhookJSON{
		Revision:        w.Revision(),
		ID:              w.ID(),
		Name:            w.Name(),
		UserID:          w.UserID(),
		Scope:           w.Scope(),
		TeamID:          w.TeamID(),
		Labels:          w.Labels(),
		UserTeams:       w.UserTeams(),
		Status:          w.Status(),
		Type:            w.WebhookType(),
		Secret:          w.Secret(),
		SignatureHeader: w.SignatureHeader(),
		SignatureType:   w.SignatureType(),
		SignaturePrefix: w.SignaturePrefix(),
		MaxSessions:     w.MaxSessions(),
		CreatedAt:       w.CreatedAt(),
		UpdatedAt:       w.UpdatedAt(),
		DeliveryCount:   w.DeliveryCount(),
	}

	// GitHub config
	if gh := w.GitHub(); gh != nil {
		wj.GitHub = &webhookGitHubConfigJSON{
			EnterpriseURL:       gh.EnterpriseURL(),
			AllowedEvents:       gh.AllowedEvents(),
			AllowedRepositories: gh.AllowedRepositories(),
		}
	}

	// Triggers
	triggers := w.Triggers()
	wj.Triggers = make([]webhookTriggerJSON, 0, len(triggers))
	for _, t := range triggers {
		tj := webhookTriggerJSON{
			ID:          t.ID(),
			Name:        t.Name(),
			Priority:    t.Priority(),
			Enabled:     t.Enabled(),
			StopOnMatch: t.StopOnMatch(),
		}

		// Conditions
		cond := t.Conditions()
		if ghCond := cond.GitHub(); ghCond != nil {
			tj.Conditions.GitHub = &webhookGitHubConditionsJSON{
				Events:       ghCond.Events(),
				Actions:      ghCond.Actions(),
				Branches:     ghCond.Branches(),
				Repositories: ghCond.Repositories(),
				Labels:       ghCond.Labels(),
				Paths:        ghCond.Paths(),
				BaseBranches: ghCond.BaseBranches(),
				Draft:        ghCond.Draft(),
				Sender:       ghCond.Sender(),
			}
		}
		if goTemplate := cond.GoTemplate(); goTemplate != "" {
			tj.Conditions.GoTemplate = goTemplate
		}

		// Session config
		if sc := t.SessionConfig(); sc != nil {
			tj.SessionConfig = r.sessionConfigEntityToJSON(sc)
		}

		wj.Triggers = append(wj.Triggers, tj)
	}

	// Session config
	if sc := w.SessionConfig(); sc != nil {
		wj.SessionConfig = r.sessionConfigEntityToJSON(sc)
	}

	// Last delivery
	if ld := w.LastDelivery(); ld != nil {
		wj.LastDelivery = &webhookDeliveryRecordJSON{
			ID:             ld.ID(),
			ReceivedAt:     ld.ReceivedAt(),
			Status:         ld.Status(),
			MatchedTrigger: ld.MatchedTrigger(),
			SessionID:      ld.SessionID(),
			Error:          ld.Error(),
			SessionReused:  ld.SessionReused(),
		}
	}

	return wj
}

func (r *KubernetesWebhookRepository) sessionConfigJSONToEntity(scj *webhookSessionConfigJSON) *entities.WebhookSessionConfig {
	sc := entities.NewWebhookSessionConfig()
	sc.SetEnvironment(scj.Environment)
	sc.SetTags(scj.Tags)
	sc.SetInitialMessageTemplate(scj.InitialMessageTemplate)
	sc.SetReuseMessageTemplate(scj.ReuseMessageTemplate)
	sc.SetReuseSession(scj.ReuseSession)
	sc.SetMountPayload(scj.MountPayload)
	if scj.Params != nil {
		// Use entities.SessionParams directly from JSON - no need to copy fields
		sc.SetParams(scj.Params)
	}
	if scj.SessionProfileID != "" {
		sc.SetSessionProfileID(scj.SessionProfileID)
	}
	return sc
}

func (r *KubernetesWebhookRepository) sessionConfigEntityToJSON(sc *entities.WebhookSessionConfig) *webhookSessionConfigJSON {
	scj := &webhookSessionConfigJSON{
		Environment:            sc.Environment(),
		Tags:                   sc.Tags(),
		InitialMessageTemplate: sc.InitialMessageTemplate(),
		ReuseMessageTemplate:   sc.ReuseMessageTemplate(),
		ReuseSession:           sc.ReuseSession(),
		MountPayload:           sc.MountPayload(),
		SessionProfileID:       sc.SessionProfileID(),
	}
	if params := sc.Params(); params != nil {
		// Use entities.SessionParams directly for JSON - no need to copy fields
		scj.Params = params
	}
	return scj
}

// Helper functions

func generateWebhookSecret(length int) (string, error) {
	bytes := make([]byte, length)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

func normalizeEnterpriseURL(url string) string {
	url = strings.TrimSpace(url)
	url = strings.TrimSuffix(url, "/")
	url = strings.ToLower(url)
	// Remove URL scheme (https:// or http://) to match GitHub Enterprise Host header
	// GitHub sends only the hostname in X-GitHub-Enterprise-Host header
	url = strings.TrimPrefix(url, "https://")
	url = strings.TrimPrefix(url, "http://")
	return url
}

func matchWebhookRepository(pattern, repository string) bool {
	if pattern == repository {
		return true
	}

	if strings.HasSuffix(pattern, "/*") {
		prefix := strings.TrimSuffix(pattern, "/*")
		parts := strings.SplitN(repository, "/", 2)
		if len(parts) == 2 && parts[0] == prefix {
			return true
		}
	}

	return false
}

// Legacy rows may lack labels. Conflicting metadata cannot change the owner.
func consistentWebhook(s *corev1.Secret, w *webhookJSON) bool {
	if w.ID == "" || s.Name != webhookSecretName(w.ID) {
		return false
	}
	scope := w.Scope
	if scope == "" {
		scope = entities.ScopeUser
	}
	for key, expected := range map[string]string{LabelWebhookID: w.ID, LabelWebhookUserID: w.UserID, LabelWebhookScope: string(scope), LabelWebhookTeamIDHash: services.HashTeamID(w.TeamID)} {
		if v := s.Labels[key]; v != "" && v != expected {
			return false
		}
	}
	return s.Annotations[AnnotationWebhookTeamID] == "" || s.Annotations[AnnotationWebhookTeamID] == w.TeamID
}
