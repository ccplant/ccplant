package services

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/pkg/notification"
)

// KubernetesSubscriptionSecretSyncer syncs subscription data to Kubernetes Secrets
type KubernetesSubscriptionSecretSyncer struct {
	clientset    kubernetes.Interface
	namespace    string
	storage      notification.Storage
	secretPrefix string
}

// NewKubernetesSubscriptionSecretSyncer creates a new KubernetesSubscriptionSecretSyncer
func NewKubernetesSubscriptionSecretSyncer(
	clientset kubernetes.Interface,
	namespace string,
	storage notification.Storage,
	secretPrefix string,
) *KubernetesSubscriptionSecretSyncer {
	if secretPrefix == "" {
		secretPrefix = "notification-subscriptions"
	}
	return &KubernetesSubscriptionSecretSyncer{
		clientset:    clientset,
		namespace:    namespace,
		storage:      storage,
		secretPrefix: secretPrefix,
	}
}

func (s *KubernetesSubscriptionSecretSyncer) GetSecretName(id string) string {
	return fmt.Sprintf("%s-%s", s.secretPrefix, sanitizeLabelValue(id))
}

func (s *KubernetesSubscriptionSecretSyncer) Sync(id string) error {
	rows, err := s.storage.GetSubscriptions(id)
	if err != nil {
		return err
	}
	_, _, err = s.Subscriptions(context.Background(), id, func([]notification.Subscription) ([]notification.Subscription, error) { return rows, nil })
	return err
}

func (s *KubernetesSubscriptionSecretSyncer) Subscriptions(ctx context.Context, id string, edit func([]notification.Subscription) ([]notification.Subscription, error)) ([]notification.Subscription, string, error) {
	return notificationRows(ctx, s, id, s.GetSecretName(id), "subscriptions.json", "notification-subscription", func(r notification.Subscription) string { return r.UserID }, edit)
}
func (s *KubernetesSubscriptionSecretSyncer) History(ctx context.Context, id string, edit func([]notification.NotificationHistory) ([]notification.NotificationHistory, error)) ([]notification.NotificationHistory, error) {
	name := fmt.Sprintf("notification-history-%x", sha256.Sum256([]byte(id)))
	rows, _, err := notificationRows(ctx, s, id, name, "history.json", "notification-history", func(r notification.NotificationHistory) string { return r.UserID }, edit)
	return rows, err
}

// Keep the resourceVersion from the original read. A racing update, delete or
// recreation must fail this operation rather than silently overwrite it.
func notificationRows[T any](ctx context.Context, s *KubernetesSubscriptionSecretSyncer, id, name, key, component string, owner func(T) string, edit func([]T) ([]T, error)) ([]T, string, error) {
	const ownerKey = "agentapi.proxy/notification-owner"
	if id == "" {
		return nil, "", notification.ErrStale
	}
	secrets := s.clientset.CoreV1().Secrets(s.namespace)
	secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
	missing := errors.IsNotFound(err)
	rows := []T{}
	if missing {
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.namespace, Labels: map[string]string{
			"app.kubernetes.io/name": "agentapi-proxy", "app.kubernetes.io/managed-by": "agentapi-proxy", "app.kubernetes.io/component": component, "agentapi.proxy/user-id": sanitizeLabelValue(id),
		}}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{}}
	} else if err != nil {
		return nil, "", err
	} else {
		stored := secret.Annotations[ownerKey]
		if secret.Labels["app.kubernetes.io/component"] != component || secret.Labels["agentapi.proxy/user-id"] != sanitizeLabelValue(id) || stored != "" && stored != id || json.Unmarshal(secret.Data[key], &rows) != nil {
			return nil, "", notification.ErrStale
		}
		if stored == "" && len(rows) == 0 && sanitizeLabelValue(id) != id {
			return nil, "", notification.ErrStale
		}
		for _, r := range rows {
			if owner(r) != id {
				return nil, "", notification.ErrStale
			}
		}
	}
	if edit != nil {
		rows, err = edit(rows)
		if err != nil {
			return nil, "", err
		}
		for _, r := range rows {
			if owner(r) != id {
				return nil, "", notification.ErrStale
			}
		}
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[ownerKey] = id
		secret.Annotations["agentapi.proxy/notification-revision"] = uuid.NewString()
		secret.Data[key], err = json.Marshal(rows)
		if err != nil {
			return nil, "", err
		}
		if missing {
			secret, err = secrets.Create(ctx, secret, metav1.CreateOptions{})
		} else {
			secret, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
		}
		if err != nil {
			return nil, "", err
		}
	}
	version := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%s:%s", secret.UID, secret.ResourceVersion, secret.Annotations["agentapi.proxy/notification-revision"], secret.Data[key]))))
	return rows, version, nil
}
