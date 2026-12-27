package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

const (
	// LabelPersonalAPIKey is the label key for personal API key resources
	labelPersonalAPIKeyHash = "agentapi.proxy/personal-api-key-hash"
	LabelPersonalAPIKey     = "agentapi.proxy/personal-api-key"
	// LabelUserID is the label key for user ID
	LabelUserID = "agentapi.proxy/user-id"
	// SecretKeyPersonalAPIKey is the key in the Secret data for API key
	SecretKeyPersonalAPIKey = "api_key"
	personalAPIKeyRevoked   = "agentapi.proxy/personal-api-key-revoked"
	// PersonalAPIKeySecretPrefix is the prefix for personal API key Secret names
	PersonalAPIKeySecretPrefix = "agentapi-personal-api-key-"
)

// personalAPIKeyJSON is the JSON representation of personal API key metadata
type personalAPIKeyJSON struct {
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// KubernetesPersonalAPIKeyRepository implements PersonalAPIKeyRepository using Kubernetes Secrets
type KubernetesPersonalAPIKeyRepository struct {
	client    kubernetes.Interface
	namespace string
}

// NewKubernetesPersonalAPIKeyRepository creates a new KubernetesPersonalAPIKeyRepository
func NewKubernetesPersonalAPIKeyRepository(client kubernetes.Interface, namespace string) *KubernetesPersonalAPIKeyRepository {
	return &KubernetesPersonalAPIKeyRepository{
		client:    client,
		namespace: namespace,
	}
}

// Save creates a key or conditionally replaces a revoked key.
func (r *KubernetesPersonalAPIKeyRepository) Save(ctx context.Context, apiKey *entities.PersonalAPIKey) error {
	if err := apiKey.Validate(); err != nil {
		return fmt.Errorf("invalid personal API key: %w", err)
	}

	secretName := r.secretName(string(apiKey.UserID()))
	labelValue := sanitizeLabelValue(string(apiKey.UserID()))

	// Prepare metadata JSON
	metadata := personalAPIKeyJSON{
		UserID:    string(apiKey.UserID()),
		CreatedAt: apiKey.CreatedAt(),
		UpdatedAt: apiKey.UpdatedAt(),
	}

	metadataBytes, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("failed to marshal metadata: %w", err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: r.namespace,
			Labels: map[string]string{
				LabelPersonalAPIKey:     "true",
				labelPersonalAPIKeyHash: personalAPIKeyLabel(apiKey.APIKey()),
				LabelUserID:             labelValue,
			},
		},
		Type: corev1.SecretTypeOpaque,
		StringData: map[string]string{
			SecretKeyPersonalAPIKey: apiKey.APIKey(),
			"metadata.json":         string(metadataBytes),
		},
	}

	secrets := r.client.CoreV1().Secrets(r.namespace)
	_, err = secrets.Create(ctx, secret, metav1.CreateOptions{})
	if !errors.IsAlreadyExists(err) {
		return err
	}
	current, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	existing, err := r.fromSecret(current)
	if err != nil {
		return err
	}
	if existing.UserID() != apiKey.UserID() || current.Annotations[personalAPIKeyRevoked] != "true" {
		return entities.ErrPersonalAPIKeyConflict
	}
	secret.ResourceVersion = current.ResourceVersion
	_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	if errors.IsConflict(err) {
		return entities.ErrPersonalAPIKeyConflict
	}
	return err
}

// FindByUserID retrieves a personal API key by user ID
func (r *KubernetesPersonalAPIKeyRepository) FindByUserID(ctx context.Context, userID entities.UserID) (*entities.PersonalAPIKey, error) {
	secretName := r.secretName(string(userID))

	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, entities.ErrPersonalAPIKeyNotFound
		}
		return nil, fmt.Errorf("failed to get personal API key secret: %w", err)
	}

	key, err := r.ownedKey(secret, userID)
	if err == nil && secret.Annotations[personalAPIKeyRevoked] == "true" {
		return nil, entities.ErrPersonalAPIKeyNotFound
	}
	return key, err
}

// Delete revokes the key observed in this operation.
func (r *KubernetesPersonalAPIKeyRepository) Delete(ctx context.Context, userID entities.UserID) error {
	secretName := r.secretName(string(userID))

	secrets := r.client.CoreV1().Secrets(r.namespace)
	secret, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := r.ownedKey(secret, userID); err != nil {
		return err
	}
	if secret.Annotations[personalAPIKeyRevoked] == "true" {
		return nil
	}
	if secret.Annotations == nil {
		secret.Annotations = make(map[string]string)
	}
	secret.Annotations[personalAPIKeyRevoked] = "true"
	delete(secret.Data, SecretKeyPersonalAPIKey)
	delete(secret.StringData, SecretKeyPersonalAPIKey)
	delete(secret.Labels, labelPersonalAPIKeyHash)
	_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	if errors.IsConflict(err) {
		return entities.ErrPersonalAPIKeyConflict
	}
	return err
}

func (r *KubernetesPersonalAPIKeyRepository) ownedKey(secret *corev1.Secret, userID entities.UserID) (*entities.PersonalAPIKey, error) {
	key, err := r.fromSecret(secret)
	if err != nil {
		return nil, err
	}
	if key.UserID() != userID {
		return nil, entities.ErrPersonalAPIKeyNotFound
	}
	return key, nil
}

func personalAPIKeyLabel(secret string) string {
	digest := sha256.Sum256([]byte(secret))
	return fmt.Sprintf("%x", digest[:16])
}

// FindBySecret looks up newly issued personal keys without relying on an in-memory cache.
func (r *KubernetesPersonalAPIKeyRepository) FindBySecret(ctx context.Context, key string) (*entities.PersonalAPIKey, error) {
	list, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: LabelPersonalAPIKey + "=true," + labelPersonalAPIKeyHash + "=" + personalAPIKeyLabel(key),
	})
	if err != nil {
		return nil, err
	}
	for _, secret := range list.Items {
		value, err := r.fromSecret(&secret)
		if err == nil && value.APIKey() == key {
			return value, nil
		}
	}
	return nil, entities.ErrPersonalAPIKeyNotFound
}

// List retrieves all personal API keys
func (r *KubernetesPersonalAPIKeyRepository) List(ctx context.Context) ([]*entities.PersonalAPIKey, error) {
	// List all secrets with the personal API key label
	listOptions := metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=true", LabelPersonalAPIKey),
	}

	secretList, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, listOptions)
	if err != nil {
		return nil, fmt.Errorf("failed to list personal API key secrets: %w", err)
	}

	apiKeys := make([]*entities.PersonalAPIKey, 0, len(secretList.Items))

	for _, secret := range secretList.Items {
		if secret.Annotations[personalAPIKeyRevoked] == "true" {
			continue
		}
		apiKey, err := r.fromSecret(&secret)
		if err != nil {
			// Log error but continue with other secrets
			fmt.Printf("Warning: failed to parse personal API key from secret %s: %v\n", secret.Name, err)
			continue
		}
		apiKeys = append(apiKeys, apiKey)
	}

	return apiKeys, nil
}

// secretName generates Secret name from user ID
func (r *KubernetesPersonalAPIKeyRepository) secretName(userID string) string {
	sanitized := sanitizeSecretName(userID)
	maxLen := 253 - len(PersonalAPIKeySecretPrefix)
	if len(sanitized) > maxLen {
		sanitized = sanitized[:maxLen]
	}
	return PersonalAPIKeySecretPrefix + sanitized
}

// fromSecret converts a Kubernetes Secret to PersonalAPIKey entity
func (r *KubernetesPersonalAPIKeyRepository) fromSecret(secret *corev1.Secret) (*entities.PersonalAPIKey, error) {
	// Extract API key from Secret
	apiKeyBytes, ok := secret.Data[SecretKeyPersonalAPIKey]
	if !ok && secret.Annotations[personalAPIKeyRevoked] != "true" {
		return nil, fmt.Errorf("api_key not found in secret")
	}

	// Extract metadata
	metadataBytes, ok := secret.Data["metadata.json"]
	if !ok {
		return nil, fmt.Errorf("metadata.json not found in secret")
	}

	var metadata personalAPIKeyJSON
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		return nil, fmt.Errorf("failed to unmarshal metadata: %w", err)
	}

	apiKey := entities.NewPersonalAPIKey(entities.UserID(metadata.UserID), string(apiKeyBytes))
	apiKey.SetCreatedAt(metadata.CreatedAt)
	apiKey.SetUpdatedAt(metadata.UpdatedAt)

	return apiKey, nil
}
