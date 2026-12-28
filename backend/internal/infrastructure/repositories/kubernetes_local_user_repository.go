package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"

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

// Keep only the retired UUID, so a deleted token cannot fall through to
// non-local authentication. Reusing a username preserves these UUIDs and CAS.
func retiredKey(id entities.UserID) string { return "retired." + string(id) }

func (r *KubernetesLocalUserRepository) Create(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserCreate]) error {
	id, op, ok := g.Command(ctx)
	if !ok {
		return entities.ErrLocalUserDenied
	}
	user := op.User
	b, err := json.Marshal(user)
	if err != nil {
		return err
	}
	client := r.client.CoreV1().Secrets(r.namespace)
	name := localUserSecretName(user.Username)
	secret, err := client.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: map[string]string{"agentapi.proxy/local-user": "true"}}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{localUserDataKey: b}}
		_, err = client.Create(ctx, secret, metav1.CreateOptions{})
	case err != nil:
		return err
	default:
		if secret.Labels["agentapi.proxy/local-user"] != "true" || secret.Data[localUserDataKey] != nil || len(secret.Data) == 0 || secret.Data[retiredKey(id)] != nil {
			return entities.ErrLocalUserAlreadyExists
		}
		secret.Data[localUserDataKey] = b
		_, err = client.Update(ctx, secret, metav1.UpdateOptions{})
	}
	if apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) {
		return entities.ErrLocalUserAlreadyExists
	}
	return err
}

func (r *KubernetesLocalUserRepository) records(ctx context.Context) ([]corev1.Secret, error) {
	result, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: "agentapi.proxy/local-user=true"})
	if err != nil {
		return nil, err
	}
	return result.Items, nil
}
func decodeLocalUser(secret *corev1.Secret) (*entities.LocalUser, error) {
	var user entities.LocalUser
	if err := json.Unmarshal(secret.Data[localUserDataKey], &user); err != nil {
		return nil, err
	}
	if err := user.Validate(); err != nil {
		return nil, err
	}
	if secret.Name != localUserSecretName(user.Username) {
		return nil, fmt.Errorf("persisted local user username mismatch")
	}
	if user.Version == "" {
		user.Version = string(user.ID)
	}
	return &user, nil
}
func (r *KubernetesLocalUserRepository) find(ctx context.Context, id entities.UserID) (*corev1.Secret, *entities.LocalUser, error) {
	rows, err := r.records(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range rows {
		s := &rows[i]
		if s.Data[retiredKey(id)] != nil {
			return nil, nil, entities.ErrLocalUserDeleted
		}
		if s.Data[localUserDataKey] == nil {
			continue
		}
		// Only validate the selected identity. An invalid profile must not
		// prevent another owner from authenticating or being suspended.
		var identity struct {
			ID entities.UserID `json:"id"`
		}
		if err := json.Unmarshal(s.Data[localUserDataKey], &identity); err != nil {
			return nil, nil, err
		}
		if identity.ID == id {
			u, err := decodeLocalUser(s)
			return s, u, err
		}
	}
	return nil, nil, entities.ErrLocalUserNotFound
}
func (r *KubernetesLocalUserRepository) LookupForAuthentication(ctx context.Context, id entities.UserID) (*entities.LocalUser, error) {
	_, u, err := r.find(ctx, id)
	return u, err
}
func (r *KubernetesLocalUserRepository) List(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserList]) ([]entities.LocalUser, error) {
	if _, _, ok := g.Command(ctx); !ok {
		return nil, entities.ErrLocalUserDenied
	}
	rows, err := r.records(ctx)
	if err != nil {
		return nil, err
	}
	users := make([]entities.LocalUser, 0, len(rows))
	for i := range rows {
		if rows[i].Data[localUserDataKey] == nil {
			continue
		}
		u, err := decodeLocalUser(&rows[i])
		if err != nil {
			// Never expose a malformed record or trust its asserted role.
			continue
		}
		users = append(users, *u)
	}
	return users, nil
}

func (r *KubernetesLocalUserRepository) Get(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserRead]) (*entities.LocalUser, error) {
	id, _, ok := g.Command(ctx)
	if !ok {
		return nil, entities.ErrLocalUserDenied
	}
	_, u, err := r.find(ctx, id)
	return u, err
}

func (r *KubernetesLocalUserRepository) ForTokenCreate(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserTokenCreate]) (*entities.LocalUser, error) {
	id, _, ok := g.Command(ctx)
	if !ok {
		return nil, entities.ErrLocalUserDenied
	}
	_, u, err := r.find(ctx, id)
	return u, err
}

func (r *KubernetesLocalUserRepository) ForTokenList(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserTokenList]) (*entities.LocalUser, error) {
	id, _, ok := g.Command(ctx)
	if !ok {
		return nil, entities.ErrLocalUserDenied
	}
	_, u, err := r.find(ctx, id)
	return u, err
}

func (r *KubernetesLocalUserRepository) ForTokenDelete(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserTokenDelete]) (*entities.LocalUser, error) {
	id, _, ok := g.Command(ctx)
	if !ok {
		return nil, entities.ErrLocalUserDenied
	}
	_, u, err := r.find(ctx, id)
	return u, err
}

func (r *KubernetesLocalUserRepository) commit(ctx context.Context, s *corev1.Secret, u *entities.LocalUser) error {
	if u != nil {
		if err := u.Validate(); err != nil {
			return err
		}
		u.Version = uuid.NewString()
		b, err := json.Marshal(u)
		if err != nil {
			return err
		}
		s.Data[localUserDataKey] = b
	}
	_, err := r.client.CoreV1().Secrets(r.namespace).Update(ctx, s, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return entities.ErrLocalUserConflict
	}
	return err
}

func (r *KubernetesLocalUserRepository) Update(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserUpdate]) (*entities.LocalUser, error) {
	id, op, ok := g.Command(ctx)
	if !ok {
		return nil, entities.ErrLocalUserDenied
	}
	s, u, err := r.find(ctx, id)
	if err != nil {
		return nil, err
	}
	if op.Expected == "" || op.Expected != u.Version {
		return nil, entities.ErrLocalUserConflict
	}
	if op.SetDisplayName {
		u.DisplayName = op.DisplayName
	}
	if op.SetEmail {
		u.Email = op.Email
	}
	if err := u.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %s", entities.ErrInvalidLocalUserUpdate, err)
	}
	return u, r.commit(ctx, s, u)
}

func (r *KubernetesLocalUserRepository) TransitionStatus(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserTransition]) (*entities.LocalUser, error) {
	id, op, ok := g.Command(ctx)
	if !ok {
		return nil, entities.ErrLocalUserDenied
	}
	s, u, err := r.find(ctx, id)
	if err != nil {
		return nil, err
	}
	if u.Status != op.From {
		return nil, entities.ErrInvalidUserStatusTransition
	}
	if op.Expected != "" && op.Expected != u.Version {
		return nil, entities.ErrLocalUserConflict
	}
	u.Status = op.To
	return u, r.commit(ctx, s, u)
}

func (r *KubernetesLocalUserRepository) Delete(ctx context.Context, g auth.LocalUserGrant[auth.LocalUserDelete]) error {
	id, _, ok := g.Command(ctx)
	if !ok {
		return entities.ErrLocalUserDenied
	}
	s, _, err := r.find(ctx, id)
	if err != nil {
		return err
	}
	delete(s.Data, localUserDataKey)
	s.Data[retiredKey(id)] = []byte("1")
	return r.commit(ctx, s, nil)
}
