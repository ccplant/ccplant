package repositories

import (
	"encoding/json"
	"errors"
	"testing"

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
	attempt := &codexauth.Attempt{ID: "cda-fixture", Status: codexauth.StatusStarting}
	require.NoError(t, repo.Create(t.Context(), attempt))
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

	final, err := repo.Mutate(t.Context(), attempt.ID, func(current *codexauth.Attempt) error {
		if current.Status != codexauth.StatusStarting {
			return codexauth.ErrAttemptConflict
		}
		current.Status = codexauth.StatusWaitingForUser
		return nil
	})
	require.ErrorIs(t, err, codexauth.ErrAttemptConflict)
	require.Equal(t, codexauth.StatusCancelled, final.Status)
}
