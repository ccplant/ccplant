package repositories

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
)

func TestCodexAuthAttemptNameIsDNS1123Subdomain(t *testing.T) {
	name := codexAuthAttemptName("cda-0123456789abcdef")

	require.Equal(t, "agentapi-codex-auth-cda-0123456789abcdef", name)
	require.Empty(t, validation.IsDNS1123Subdomain(name))
}

func TestCodexAuthAttemptMutationRechecksStateAfterConflict(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesCodexAuthAttemptRepository(client, "preview")
	hash := sha256.Sum256([]byte("fixture"))
	attempt := &codexauth.Attempt{ID: "cda-fixture", UserID: "alice", CredentialName: "alice", Scope: "user", TokenHash: hash[:], ExpiresAt: time.Now().Add(time.Minute), Status: codexauth.StatusStarting}
	require.Error(t, repo.Create(t.Context(), attempt))
	require.NoError(t, repo.createFixture(t, attempt))
	ctx, ok := auth.BindCodexAttempt(auth.CodexWorkerLookup(t.Context(), attempt.ID, "fixture", false), attempt)
	require.True(t, ok)
	client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		key := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
		name := repo.attemptName(attempt.ID)
		secret, err := client.Tracker().Get(key, "preview", name)
		require.NoError(t, err)
		latest := secret.(*corev1.Secret).DeepCopy()
		cancelled := *attempt
		cancelled.Status = codexauth.StatusCancelled
		latest.Data["attempt.json"], err = json.Marshal(&cancelled)
		require.NoError(t, err)
		require.NoError(t, client.Tracker().Update(key, latest, "preview"))
		return true, nil, apierrors.NewConflict(key.GroupResource(), name, errors.New("test conflict"))
	})

	final, err := repo.Mutate(ctx, attempt.ID, func(current *codexauth.Attempt) error {
		if current.Status != codexauth.StatusStarting {
			return codexauth.ErrAttemptConflict
		}
		current.Status = codexauth.StatusWaitingForUser
		return nil
	})
	require.ErrorIs(t, err, codexauth.ErrAttemptConflict)
	require.Equal(t, codexauth.StatusCancelled, final.Status)
}

func (r *KubernetesCodexAuthAttemptRepository) createFixture(t *testing.T, a *codexauth.Attempt) error {
	raw, err := json.Marshal(a)
	require.NoError(t, err)
	_, err = r.client.CoreV1().Secrets(r.namespace).Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.attemptName(a.ID)}, Data: map[string][]byte{"attempt.json": raw}}, metav1.CreateOptions{})
	return err
}

func TestAntigravityAuthAttemptManagerConflict(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAntigravityAuthAttemptRepository(client, "preview")
	hash := sha256.Sum256([]byte("fixture"))
	a := &codexauth.Attempt{ID: "aga-fixture", UserID: "alice", CredentialName: "alice", Scope: "user", ManagerID: "first", TokenHash: hash[:], ExpiresAt: time.Now().Add(time.Minute), Status: codexauth.StatusStarting}
	require.Error(t, repo.Create(t.Context(), a))
	require.NoError(t, repo.createFixture(t, a))
	_, err := repo.Get(auth.CodexWorkerLookup(t.Context(), a.ID, "fixture", true), a.ID)
	require.Error(t, err)
	lookup := auth.AntigravityWorkerLookup(t.Context(), a.ID, "fixture", auth.AntigravityResult)
	row, err := repo.Get(lookup, a.ID)
	require.NoError(t, err)
	ctx, ok := auth.BindCodexAttempt(lookup, row)
	require.True(t, ok)
	client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		key := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
		name := repo.attemptName(a.ID)
		obj, err := client.Tracker().Get(key, "preview", name)
		require.NoError(t, err)
		latest := obj.(*corev1.Secret).DeepCopy()
		moved := *a
		moved.ManagerID = "second"
		latest.Data["attempt.json"], err = json.Marshal(&moved)
		require.NoError(t, err)
		require.NoError(t, client.Tracker().Update(key, latest, "preview"))
		return true, nil, apierrors.NewConflict(key.GroupResource(), name, errors.New("fixture conflict"))
	})
	calls := 0
	_, err = repo.Mutate(ctx, a.ID, func(current *codexauth.Attempt) error { calls++; current.Finalizing = true; return nil })
	require.ErrorIs(t, err, codexauth.ErrAttemptConflict)
	require.Equal(t, 1, calls)
}
