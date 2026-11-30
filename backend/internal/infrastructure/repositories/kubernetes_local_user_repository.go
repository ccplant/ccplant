package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

const localUserDataKey = "user.json"

type KubernetesLocalUserRepository struct {
	client    kubernetes.Interface
	namespace string
}

func NewKubernetesLocalUserRepository(client kubernetes.Interface, namespace string) *KubernetesLocalUserRepository {
	return &KubernetesLocalUserRepository{client: client, namespace: namespace}
}

func localUserSecretName(username string) string {
	sum := sha256.Sum256([]byte(username))
	return "agentapi-local-user-" + hex.EncodeToString(sum[:16])
}

func (r *KubernetesLocalUserRepository) Create(ctx context.Context, user *entities.LocalUser) error {
	if err := user.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(user)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: localUserSecretName(user.Username), Namespace: r.namespace,
		Labels: map[string]string{"agentapi.proxy/local-user": "true"}}, Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{localUserDataKey: b}}
	_, err = r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return entities.ErrLocalUserAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("create local user: %w", err)
	}
	return nil
}

func (r *KubernetesLocalUserRepository) GetByUsername(ctx context.Context, username string) (*entities.LocalUser, error) {
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, localUserSecretName(username), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, entities.ErrLocalUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get local user by username: %w", err)
	}
	var user entities.LocalUser
	if err := json.Unmarshal(secret.Data[localUserDataKey], &user); err != nil {
		return nil, fmt.Errorf("decode local user: %w", err)
	}
	if err := user.Validate(); err != nil {
		return nil, fmt.Errorf("invalid persisted local user: %w", err)
	}
	if user.Username != username {
		return nil, errors.New("persisted local user username mismatch")
	}
	return &user, nil
}

func (r *KubernetesLocalUserRepository) GetByID(ctx context.Context, id entities.UserID) (*entities.LocalUser, error) {
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: "agentapi.proxy/local-user=true"})
	if err != nil {
		return nil, fmt.Errorf("list local users: %w", err)
	}
	for i := range secrets.Items {
		var user entities.LocalUser
		if json.Unmarshal(secrets.Items[i].Data[localUserDataKey], &user) == nil && user.ID == id {
			if err := user.Validate(); err != nil {
				return nil, fmt.Errorf("invalid persisted local user: %w", err)
			}
			return &user, nil
		}
	}
	return nil, entities.ErrLocalUserNotFound
}

// TransitionStatus atomically applies an expected-state transition. The
// Secret resourceVersion is the linearization fence against stale restores.
func (r *KubernetesLocalUserRepository) TransitionStatus(ctx context.Context, id entities.UserID, from, to entities.UserStatus) (*entities.LocalUser, error) {
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: "agentapi.proxy/local-user=true"})
	if err != nil {
		return nil, fmt.Errorf("list local users: %w", err)
	}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		var user entities.LocalUser
		if json.Unmarshal(secret.Data[localUserDataKey], &user) != nil || user.ID != id {
			continue
		}
		if user.Status != from {
			return nil, fmt.Errorf("%w: expected %s, found %s", entities.ErrInvalidUserStatusTransition, from, user.Status)
		}
		user.Status = to
		if err := user.Validate(); err != nil {
			return nil, err
		}
		b, err := json.Marshal(&user)
		if err != nil {
			return nil, err
		}
		updated := secret.DeepCopy()
		updated.Data[localUserDataKey] = b
		if _, err := r.client.CoreV1().Secrets(r.namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
			return nil, fmt.Errorf("update local user status: %w", err)
		}
		return &user, nil
	}
	return nil, entities.ErrLocalUserNotFound
}

func (r *KubernetesLocalUserRepository) Delete(ctx context.Context, id entities.UserID) error {
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: "agentapi.proxy/local-user=true"})
	if err != nil {
		return fmt.Errorf("list local users: %w", err)
	}
	for i := range secrets.Items {
		var user entities.LocalUser
		if json.Unmarshal(secrets.Items[i].Data[localUserDataKey], &user) == nil && user.ID == id {
			if err := r.client.CoreV1().Secrets(r.namespace).Delete(ctx, secrets.Items[i].Name, metav1.DeleteOptions{}); err != nil {
				return fmt.Errorf("delete local user: %w", err)
			}
			return nil
		}
	}
	return entities.ErrLocalUserNotFound
}
