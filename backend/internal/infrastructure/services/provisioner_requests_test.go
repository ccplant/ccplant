package services

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestSessionControlTokenIsBoundToSession(t *testing.T) {
	const master = "backend-master-token"
	token := deriveSessionControlToken(master, "session-a")
	if token == "" {
		t.Fatal("derived token is empty")
	}
	if !validateSessionControlToken(master, "session-a", token) {
		t.Fatal("token should validate for its session")
	}
	if validateSessionControlToken(master, "session-b", token) {
		t.Fatal("token must not validate for a different session")
	}
	if validateSessionControlToken("different-master", "session-a", token) {
		t.Fatal("token must not validate with a different master key")
	}
}

func TestConnectProvisionerRequeuesReadyRequestWithBrokerCredential(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	settings := &sessionsettings.SessionSettings{Env: map[string]string{"AGENTAPI_KEY": "broker-key"}}
	if err := manager.CreateProvisionRequestFromSettings(ctx, "session-1", settings); err != nil {
		t.Fatal(err)
	}
	request, ok, err := manager.ClaimProvisionRequest(ctx, "session-1", "original-pod")
	if err != nil || !ok {
		t.Fatalf("initial claim: ok=%v err=%v", ok, err)
	}
	if err := manager.UpdateProvisionRequestStatus(ctx, "session-1", request.RequestID, ProvisionRequestStatusUpdate{Status: "ready", PodName: "original-pod"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.ConnectProvisioner(ctx, ProvisionerConnectRequest{SessionID: "session-1", PodName: "original-pod"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := manager.ClaimProvisionRequest(ctx, "session-1", "original-pod"); ok || err != nil {
		t.Fatalf("original pod must not requeue ready: ok=%v err=%v", ok, err)
	}

	if err := manager.ConnectProvisioner(ctx, ProvisionerConnectRequest{SessionID: "session-1", PodName: "replacement-pod"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := manager.ClaimProvisionRequest(ctx, "session-1", "original-pod"); ok || err != nil {
		t.Fatalf("replacement reservation bypassed: ok=%v err=%v", ok, err)
	}
	claimed, ok, err := manager.ClaimProvisionRequest(ctx, "session-1", "replacement-pod")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || claimed.RequestID == request.RequestID || claimed.Settings.Env["AGENTAPI_KEY"] != "broker-key" {
		t.Fatalf("requeued request = %#v, claimed = %t", claimed, ok)
	}
	if err := manager.UpdateProvisionRequestStatus(ctx, "session-1", request.RequestID, ProvisionRequestStatusUpdate{Status: "error", PodName: "replacement-pod"}); err == nil {
		t.Fatal("accepted prior generation's request ID")
	}
}

func TestSessionControlTokenAcceptsOnlyMatchingLegacyStockPodToken(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.ProvisionerToken = "new-master"
	session := NewKubernetesSession("stock-a", &entities.RunServerRequest{UserID: "test-user"}, "stock-a", "stock-a-svc", "", "test-ns", 9000, nil, nil)
	manager.mutex.Lock()
	manager.sessions[session.ID()] = session
	manager.mutex.Unlock()
	_, err := manager.client.CoreV1().Pods("test-ns").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-stock-a", Namespace: "test-ns", Labels: map[string]string{"agentapi.proxy/session-id": "stock-a"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "agent", Env: []corev1.EnvVar{{Name: "PROVISIONER_TOKEN", Value: "legacy-stock-a"}},
		}}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !manager.ValidateSessionControlToken("stock-a", "legacy-stock-a") {
		t.Fatal("matching legacy stock Pod token should validate")
	}
	if manager.ValidateSessionControlToken("stock-a", "legacy-stock-b") {
		t.Fatal("another stock Pod token must not validate")
	}
	if manager.ValidateSessionControlToken("stock-b", "legacy-stock-a") {
		t.Fatal("legacy token must remain bound to its runtime ID")
	}
}

func TestEnsureProvisionerTokenCreatesSecret(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	lgr := logger.NewLogger()

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, lgr, fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	if manager.k8sConfig.ProvisionerToken == "" {
		t.Fatal("ProvisionerToken should be generated")
	}

	sec, err := manager.client.CoreV1().Secrets("test-ns").Get(context.Background(), provisionerTokenSecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected token Secret to be created: %v", err)
	}
	if got := string(sec.Data[provisionerTokenSecretKey]); got != manager.k8sConfig.ProvisionerToken {
		t.Fatalf("Secret token = %q, manager token = %q", got, manager.k8sConfig.ProvisionerToken)
	}
}

func TestEnsureProvisionerTokenReusesExistingSecret(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	lgr := logger.NewLogger()
	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      provisionerTokenSecretName,
			Namespace: "test-ns",
		},
		Data: map[string][]byte{
			provisionerTokenSecretKey: []byte("existing-token"),
		},
	}

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, lgr, fake.NewSimpleClientset(existing))
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	if manager.k8sConfig.ProvisionerToken != "existing-token" {
		t.Fatalf("ProvisionerToken = %q, want existing-token", manager.k8sConfig.ProvisionerToken)
	}
}

func TestProvisionRequestCASAndTerminalEffects(t *testing.T) {
	for _, terminal := range []string{"ready", "error"} {
		t.Run(terminal, func(t *testing.T) {
			ctx := context.Background()
			manager := newWorkloadTestManager(t, false)
			const id = "provision-race"
			session := NewKubernetesSession(id, &entities.RunServerRequest{}, id, id+"-svc", "", "test-ns", 9000, nil, nil)
			manager.sessions[id] = session
			session.SetStatus("starting")

			// Emulate Kubernetes conflicts, including a concurrent version change
			// between the first read and write. A retry must read the new version.
			client := manager.client.(*fake.Clientset)
			resource := corev1.SchemeGroupVersion.WithResource("secrets")
			var injectedConflict bool
			client.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				attempted := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
				if attempted.Name != provisionRequestSecretName(id) {
					return false, nil, nil
				}
				current, err := client.Tracker().Get(resource, attempted.Namespace, attempted.Name)
				if err != nil {
					return true, nil, err
				}
				secret := current.(*corev1.Secret)
				if !injectedConflict {
					injectedConflict = true
					secret.ResourceVersion += "1"
					if err := client.Tracker().Update(resource, secret, attempted.Namespace); err != nil {
						return true, nil, err
					}
				}
				if attempted.ResourceVersion != secret.ResourceVersion {
					return true, nil, apierrors.NewConflict(resource.GroupResource(), attempted.Name, fmt.Errorf("stale version"))
				}
				attempted.ResourceVersion += "1"
				return true, attempted, client.Tracker().Update(resource, attempted, attempted.Namespace)
			})
			if err := manager.CreateProvisionRequestFromSettings(ctx, id, &sessionsettings.SessionSettings{}); err != nil {
				t.Fatal(err)
			}
			type result struct {
				claim *ProvisionRequest
				err   error
			}
			results := make(chan result, 2)
			for _, pod := range []string{"a", "b"} {
				go func() {
					req, _, err := manager.ClaimProvisionRequest(ctx, id, pod)
					results <- result{req, err}
				}()
			}
			var claimed *ProvisionRequest
			for range 2 {
				got := <-results
				if got.err != nil {
					t.Fatal(got.err)
				}
				if got.claim != nil {
					if claimed != nil {
						t.Fatal("both callers claimed the same request")
					}
					claimed = got.claim
				}
			}
			if claimed == nil {
				t.Fatal("no claim succeeded")
			}
			if err := manager.ConnectProvisioner(ctx, ProvisionerConnectRequest{SessionID: id, PodName: "other"}); err != nil {
				t.Fatal(err)
			}
			if err := manager.CreateProvisionRequestFromSettings(ctx, id, &sessionsettings.SessionSettings{}); !apierrors.IsAlreadyExists(err) {
				t.Fatalf("create replaced an existing claim or returned unexpected error: %v", err)
			}
			other := ProvisionRequestStatusUpdate{Status: terminal, PodName: "other"}
			if err := manager.UpdateProvisionRequestStatus(ctx, id, claimed.RequestID, other); err == nil {
				t.Fatal("non-owner report accepted")
			}
			report := ProvisionRequestStatusUpdate{Status: terminal, PodName: claimed.ClaimedBy, Message: "first", ErrorCode: "test"}
			if err := manager.UpdateProvisionRequestStatus(ctx, id, claimed.RequestID, report); err != nil {
				t.Fatal(err)
			}
			want := "active"
			if terminal == "error" {
				want = "error"
				if session.StatusMessage() != "first" || session.ErrorCode() != "test" {
					t.Fatal("error details were not projected")
				}
			}
			if session.Status() != want {
				t.Fatalf("session status = %s, want %s", session.Status(), want)
			}
			// Move the session independently. A replay must not reapply the first
			// effect even when it would now change the session.
			session.SetStatus("suspended")
			session.SetStatusMessage("independent")
			report.Message = "duplicate"
			if err := manager.UpdateProvisionRequestStatus(ctx, id, claimed.RequestID, report); err != nil {
				t.Fatal(err)
			}
			if session.Status() != "suspended" || session.StatusMessage() != "independent" {
				t.Fatal("terminal retry altered session")
			}
			stored, err := manager.getProvisionRequest(ctx, id)
			if err != nil || stored.Message != "first" {
				t.Fatalf("terminal retry altered request or read failed: %v", err)
			}
			session.applyProvisionRequestStatus(stored)
			session.setStartingBeforeProvision()
			session.applyProvisionRequestStatus(&ProvisionRequest{
				Status: "provisioning", UpdatedAt: stored.UpdatedAt.Add(-time.Nanosecond),
			})
			if session.Status() != "suspended" || session.StatusMessage() != "independent" {
				t.Fatal("observer replay or earlier projection altered session")
			}
		})
	}
}

func TestGetSessionProjectsProvisionResultCommittedByAnotherReplica(t *testing.T) {
	for _, terminal := range []string{"ready", "error"} {
		t.Run(terminal, func(t *testing.T) {
			ctx := context.Background()
			writer := newWorkloadTestManager(t, false)
			reader := newWorkloadTestManager(t, false)
			reader.client = writer.client
			const id = "cross-replica-provision"
			newSession := func() *KubernetesSession {
				session := NewKubernetesSession(id, &entities.RunServerRequest{
					UserID: "test-user", AgentType: "codex-acp",
				}, id, id+"-svc", "", "test-ns", 9000, nil, nil)
				session.SetStatus("starting")
				return session
			}
			writer.sessions[id] = newSession()
			reader.sessions[id] = newSession()

			if err := writer.CreateProvisionRequestFromSettings(ctx, id, &sessionsettings.SessionSettings{}); err != nil {
				t.Fatal(err)
			}
			request, ok, err := writer.ClaimProvisionRequest(ctx, id, "writer-pod")
			if err != nil || !ok {
				t.Fatalf("claim request: ok=%v err=%v", ok, err)
			}
			if err := writer.UpdateProvisionRequestStatus(ctx, id, request.RequestID, ProvisionRequestStatusUpdate{
				Status: terminal, PodName: "writer-pod",
			}); err != nil {
				t.Fatal(err)
			}

			got := reader.GetSession(id)
			want := "active"
			if terminal == "error" {
				want = "error"
			}
			if got == nil || got.Status() != want {
				t.Fatalf("reader replica status = %v, want %s", got, want)
			}
		})
	}
}

func TestSigningKeyConcurrentImport(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "signing", Namespace: "test"},
		Data:       map[string][]byte{"token": []byte("winner"), "token-format": []byte("opaque-v1")},
	})
	// The first read sees no record, but another replica wins before Create.
	first := true
	client.PrependReactor("get", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if !first {
			return false, nil, nil
		}
		first = false
		return true, nil, apierrors.NewNotFound(corev1.Resource("secrets"), "signing")
	})
	secrets := client.CoreV1().Secrets("test")
	if _, err := LoadOrCreateAPISigningKey(t.Context(), secrets, "signing", "loser"); err == nil {
		t.Fatal("conflicting import accepted")
	}
	if token, err := LoadOrCreateAPISigningKey(t.Context(), secrets, "signing", ""); err != nil || token != "winner" {
		t.Fatal("concurrent import replaced the winning key")
	}
}
