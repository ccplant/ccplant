package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"sort"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
)

const codexAuthAttemptLabel = "agentapi.proxy/codex-device-auth-attempt"

type KubernetesCodexAuthAttemptRepository struct {
	client    kubernetes.Interface
	namespace string
	label     string
	prefix    string
}

func NewKubernetesCodexAuthAttemptRepository(client kubernetes.Interface, namespace string) *KubernetesCodexAuthAttemptRepository {
	return &KubernetesCodexAuthAttemptRepository{client: client, namespace: namespace, label: codexAuthAttemptLabel, prefix: "codex"}
}

func NewKubernetesAntigravityAuthAttemptRepository(client kubernetes.Interface, namespace string) *KubernetesCodexAuthAttemptRepository {
	return &KubernetesCodexAuthAttemptRepository{client: client, namespace: namespace, label: "agentapi.proxy/antigravity-auth-attempt", prefix: "antigravity"}
}

func (r *KubernetesCodexAuthAttemptRepository) Create(ctx context.Context, attempt *codexauth.Attempt) error {
	if !auth.AttemptProviderAllowed(ctx, r.prefix) || !auth.CodexCreateAllowed(ctx, attempt) {
		return codexauth.ErrAttemptConflict
	}
	secrets := r.client.CoreV1().Secrets(r.namespace)
	lock := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.lockName(attempt.CredentialName), Labels: map[string]string{r.label: "lock"}}, Data: map[string][]byte{"attempt_id": []byte(attempt.ID)}}
	created, err := secrets.Create(ctx, lock, metav1.CreateOptions{})
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			return codexauth.ErrAttemptActive
		}
		return fmt.Errorf("claim device auth target: %w", err)
	}
	if err := r.createAttempt(ctx, attempt); err != nil {
		_ = secrets.Delete(ctx, lock.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &created.UID, ResourceVersion: &created.ResourceVersion}})
		return err
	}
	return nil
}

func (r *KubernetesCodexAuthAttemptRepository) createAttempt(ctx context.Context, attempt *codexauth.Attempt) error {
	if !auth.AttemptProviderAllowed(ctx, r.prefix) || !auth.CodexCreateAllowed(ctx, attempt) {
		return codexauth.ErrAttemptConflict
	}
	raw, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.attemptName(attempt.ID), Labels: map[string]string{r.label: "true"}}, Data: map[string][]byte{"attempt.json": raw}}
	_, err = r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create device auth attempt: %w", err)
	}
	return nil
}

func (r *KubernetesCodexAuthAttemptRepository) Get(ctx context.Context, id string) (*codexauth.Attempt, error) {
	a, err := r.get(ctx, id)
	if err == nil && (!auth.AttemptProviderAllowed(ctx, r.prefix) || !auth.CodexReadAllowed(ctx, a)) {
		return nil, codexauth.ErrAttemptNotFound
	}
	return a, err
}
func (r *KubernetesCodexAuthAttemptRepository) get(ctx context.Context, id string) (*codexauth.Attempt, error) {
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, r.attemptName(id), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, codexauth.ErrAttemptNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get device auth attempt: %w", err)
	}
	var attempt codexauth.Attempt
	if err := json.Unmarshal(secret.Data["attempt.json"], &attempt); err != nil {
		return nil, fmt.Errorf("decode device auth attempt: %w", err)
	}
	if attempt.ID != id {
		return nil, codexauth.ErrAttemptNotFound
	}
	return &attempt, nil
}

func (r *KubernetesCodexAuthAttemptRepository) Mutate(ctx context.Context, id string, transition func(*codexauth.Attempt) error) (*codexauth.Attempt, error) {
	secrets := r.client.CoreV1().Secrets(r.namespace)
	for i := 0; i < 5; i++ {
		secret, err := secrets.Get(ctx, r.attemptName(id), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, codexauth.ErrAttemptNotFound
		}
		if err != nil {
			return nil, err
		}
		var attempt codexauth.Attempt
		if err := json.Unmarshal(secret.Data["attempt.json"], &attempt); err != nil {
			return nil, err
		}
		if attempt.ID != id || !auth.AttemptProviderAllowed(ctx, r.prefix) || !auth.CodexMutationAllowed(ctx, &attempt) {
			return nil, codexauth.ErrAttemptConflict
		}
		before := attempt
		before.TokenHash = append([]byte(nil), attempt.TokenHash...)
		if err := transition(&attempt); err != nil {
			return &attempt, err
		}
		if !auth.AttemptProviderAllowed(ctx, r.prefix) || !auth.CodexTransitionAllowed(ctx, &before, &attempt) {
			return nil, codexauth.ErrAttemptConflict
		}
		raw, err := json.Marshal(&attempt)
		if err != nil {
			return nil, err
		}
		secret.Data["attempt.json"] = raw
		if _, err = secrets.Update(ctx, secret, metav1.UpdateOptions{}); err == nil {
			return &attempt, nil
		}
		if !apierrors.IsConflict(err) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("update device auth attempt: too many conflicts")
}

func (r *KubernetesCodexAuthAttemptRepository) ActiveByCredential(ctx context.Context, name string) (*codexauth.Attempt, error) {
	if !auth.AttemptProviderAllowed(ctx, r.prefix) || !auth.CodexActiveAllowed(ctx, name) {
		return nil, codexauth.ErrAttemptNotFound
	}
	lock, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, r.lockName(name), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, codexauth.ErrAttemptNotFound
	}
	if err != nil {
		return nil, err
	}
	a, err := r.get(ctx, string(lock.Data["attempt_id"]))
	if err == nil && a.CredentialName != name {
		return nil, codexauth.ErrAttemptConflict
	}
	if err == nil {
		if _, ok := auth.BindCodexAttempt(ctx, a); !ok {
			return nil, codexauth.ErrAttemptActive
		}
	}
	return a, err
}

func (r *KubernetesCodexAuthAttemptRepository) LatestByUser(ctx context.Context, userID string) (*codexauth.Attempt, error) {
	if !auth.AttemptProviderAllowed(ctx, r.prefix) || !auth.CodexLatestAllowed(ctx, userID) {
		return nil, codexauth.ErrAttemptNotFound
	}
	list, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: r.label + "=true"})
	if err != nil {
		return nil, err
	}
	var matches []*codexauth.Attempt
	for _, secret := range list.Items {
		var attempt codexauth.Attempt
		if json.Unmarshal(secret.Data["attempt.json"], &attempt) == nil && attempt.UserID == userID {
			matches = append(matches, &attempt)
		}
	}
	if len(matches) == 0 {
		return nil, codexauth.ErrAttemptNotFound
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].ExpiresAt.After(matches[j].ExpiresAt) })
	{
		if _, ok := auth.BindCodexAttempt(ctx, matches[0]); !ok {
			return nil, codexauth.ErrAttemptNotFound
		}
	}
	return matches[0], nil
}

func (r *KubernetesCodexAuthAttemptRepository) Release(ctx context.Context, attempt *codexauth.Attempt) error {
	if attempt == nil || !auth.AttemptProviderAllowed(ctx, r.prefix) {
		return codexauth.ErrAttemptConflict
	}
	secrets := r.client.CoreV1().Secrets(r.namespace)
	{
		current, err := r.get(ctx, attempt.ID)
		if err != nil {
			return err
		}
		if !auth.CodexReleaseAllowed(ctx, current) || current.CredentialName != attempt.CredentialName {
			return codexauth.ErrAttemptConflict
		}
	}
	lock, err := secrets.Get(ctx, r.lockName(attempt.CredentialName), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if string(lock.Data["attempt_id"]) != attempt.ID {
		return nil
	}
	err = secrets.Delete(ctx, lock.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &lock.UID, ResourceVersion: &lock.ResourceVersion},
	})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

func (r *KubernetesCodexAuthAttemptRepository) attemptName(id string) string {
	return "agentapi-" + r.prefix + "-auth-" + id
}
func (r *KubernetesCodexAuthAttemptRepository) lockName(name string) string {
	sum := sha256.Sum256([]byte(name))
	return "agentapi-" + r.prefix + "-auth-lock-" + hex.EncodeToString(sum[:12])
}

// Kept for package-local compatibility tests and migrations that refer to the
// original Codex resource naming helpers.
func codexAuthAttemptName(id string) string { return "agentapi-codex-auth-" + id }
func codexAuthLockName(name string) string {
	sum := sha256.Sum256([]byte(name))
	return "agentapi-codex-auth-lock-" + hex.EncodeToString(sum[:12])
}
