package services

import (
	"context"
	"testing"
	"time"

	sessionallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestFetchSessionAllocationsUsesInformerAndObservesWritesWithoutRelist(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())
	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	client := fake.NewSimpleClientset()
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatal(err)
	}

	manager.fetchSessionAllocationsFromK8s(context.Background(), entities.SessionFilter{})
	manager.fetchSessionAllocationsFromK8s(context.Background(), entities.SessionFilter{})
	if got := countSecretListActions(client.Actions()); got != 1 {
		t.Fatalf("Secret LIST calls = %d, want 1", got)
	}

	req := &sessionallocation.AllocationRequest{SessionID: "session-a", Request: &entities.RunServerRequest{UserID: "alice"}, Status: sessionallocation.StatusPending}
	if err := manager.saveSessionAllocation(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	sessions := manager.fetchSessionAllocationsFromK8s(context.Background(), entities.SessionFilter{})
	if len(sessions) != 1 || sessions[0].ID() != "session-a" {
		t.Fatalf("allocations after save = %#v", sessions)
	}
	if got := countSecretListActions(client.Actions()); got != 1 {
		t.Fatalf("Secret LIST calls after save = %d, want 1", got)
	}
}

func countSecretListActions(actions []ktesting.Action) int {
	count := 0
	for _, action := range actions {
		if action.GetVerb() == "list" && action.GetResource().Resource == "secrets" {
			count++
		}
	}
	return count
}

func TestAllocationProxyURLUsesStableControlPlaneServiceByDefault(t *testing.T) {
	manager := &KubernetesSessionManager{
		namespace: "test-ns",
		k8sConfig: &config.KubernetesSessionConfig{},
	}

	if got, want := manager.AllocationProxyURL(), "http://control.test-ns.svc.cluster.local:8080"; got != want {
		t.Fatalf("AllocationProxyURL() = %q, want %q", got, want)
	}
}

func TestAllocationProxyURLPrefersExplicitConfiguration(t *testing.T) {
	manager := &KubernetesSessionManager{
		namespace: "test-ns",
		k8sConfig: &config.KubernetesSessionConfig{
			ProvisionerProxyURL: "https://proxy.example.com/",
		},
	}

	if got, want := manager.AllocationProxyURL(), "https://proxy.example.com"; got != want {
		t.Fatalf("AllocationProxyURL() = %q, want %q", got, want)
	}
}

func TestCreateSessionWithAllocatorReturnsAfterSubmittingAllocation(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	cfg.KubernetesSession.PodStartTimeout = 30

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.SetSessionAllocatorEnabled(true)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	session, err := manager.CreateSession(ctx, "test-session", &entities.RunServerRequest{
		UserID: "test-user",
		Scope:  entities.ScopeUser,
		Tags:   map[string]string{"purpose": "test"},
	}, nil)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if session.ID() != "test-session" {
		t.Fatalf("session.ID() = %q, want test-session", session.ID())
	}
	if session.Status() != "creating" {
		t.Fatalf("session.Status() = %q, want creating", session.Status())
	}

	sec, err := manager.client.CoreV1().Secrets("test-ns").Get(context.Background(), sessionAllocationSecretName("test-session"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected allocation Secret to be created: %v", err)
	}
	if got := sec.Labels["agentapi.proxy/session-allocation-status"]; got != "pending" {
		t.Fatalf("allocation status label = %q, want pending", got)
	}
	if got := sec.Labels["agentapi.proxy/user-id"]; got != "test-user" {
		t.Fatalf("allocation user-id label = %q, want test-user", got)
	}
	if got := sec.Labels["agentapi.proxy/scope"]; got != "user" {
		t.Fatalf("allocation scope label = %q, want user", got)
	}
	if got := sec.Labels["agentapi.proxy/tag-purpose"]; got != "test" {
		t.Fatalf("allocation purpose tag label = %q, want test", got)
	}
}

func TestFetchSessionAllocationsUsesUserIndex(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())
	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatal(err)
	}

	for _, userID := range []string{"alice", "bob"} {
		req := &sessionallocation.AllocationRequest{
			SessionID: "session-" + userID,
			Request:   &entities.RunServerRequest{UserID: userID, Scope: entities.ScopeUser},
			Status:    sessionallocation.StatusPending,
		}
		if err := manager.saveSessionAllocation(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}

	sessions := manager.fetchSessionAllocationsFromK8s(context.Background(), entities.SessionFilter{UserID: "alice", Scope: entities.ScopeUser})
	if len(sessions) != 1 || sessions[0].ID() != "session-alice" {
		t.Fatalf("filtered allocations = %#v, want session-alice", sessions)
	}
}

func TestExternalSessionAllocationIsClaimedOnlyByManager(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	cfg.KubernetesSession.NetworkFilterImage = "nfa:parent"
	cfg.Scia.Enabled = true
	cfg.Scia.SessionSidecarEnabled = true
	cfg.Scia.SessionSidecarImage = "scia:parent"

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}

	req := &entities.RunServerRequest{UserID: "test-user", Scope: entities.ScopeUser}
	settings := &sessionsettings.SessionSettings{
		Session: sessionsettings.SessionMeta{UserID: "test-user", Scope: string(entities.ScopeUser)},
	}
	if err := manager.SubmitExternalSessionAllocation(context.Background(), "manager-a", "test-session", settings, req, nil); err != nil {
		t.Fatalf("SubmitExternalSessionAllocation() error = %v", err)
	}

	if _, ok, err := manager.NextSessionAllocation(context.Background(), 0); err != nil || ok {
		t.Fatalf("NextSessionAllocation() = ok=%t err=%v, want ok=false err=nil", ok, err)
	}

	if _, ok, err := manager.NextExternalSessionAllocation(context.Background(), "manager-b", 0); err != nil || ok {
		t.Fatalf("NextExternalSessionAllocation(manager-b) = ok=%t err=%v, want ok=false err=nil", ok, err)
	}

	allocation, ok, err := manager.NextExternalSessionAllocation(context.Background(), "manager-a", 0)
	if err != nil {
		t.Fatalf("NextExternalSessionAllocation(manager-a) error = %v", err)
	}
	if !ok {
		t.Fatalf("NextExternalSessionAllocation(manager-a) ok=false, want true")
	}
	if allocation.SessionID != "test-session" {
		t.Fatalf("allocation.SessionID = %q, want test-session", allocation.SessionID)
	}
	if allocation.ProvisionSettings == nil {
		t.Fatalf("allocation.ProvisionSettings is nil")
	}
	if allocation.RuntimeProfile == nil || allocation.RuntimeProfile.Version != 1 {
		t.Fatalf("allocation.RuntimeProfile = %#v", allocation.RuntimeProfile)
	}
	if allocation.RuntimeProfile.Kubernetes.NetworkFilterImage != "nfa:parent" || allocation.RuntimeProfile.Scia.SessionSidecarImage != "scia:parent" {
		t.Fatalf("allocation runtime profile did not inherit parent config: %#v", allocation.RuntimeProfile)
	}
	if _, ok, err := manager.NextExternalSessionAllocation(context.Background(), "manager-a", 0); err != nil || ok {
		t.Fatalf("second NextExternalSessionAllocation(manager-a) = ok=%t err=%v, want ok=false err=nil", ok, err)
	}
	provision, err := manager.getProvisionRequest(context.Background(), "test-session")
	if err != nil {
		t.Fatalf("parent provision request was not created: %v", err)
	}
	if provision.Settings == nil || provision.Settings.Session.UserID != "test-user" || provision.Status != "pending" {
		t.Fatalf("unexpected parent provision request: %#v", provision)
	}
}

func TestNextSessionAllocationClaimsRequestCreatedWhileSubscribing(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.SetSessionAllocationNotifier(&subscribeHookNotifier{
		onSubscribe: func() {
			if err := manager.saveSessionAllocation(context.Background(), &sessionallocation.AllocationRequest{
				SessionID: "test-session",
				Request:   &entities.RunServerRequest{UserID: "test-user", Scope: entities.ScopeUser},
				Status:    sessionallocation.StatusPending,
			}); err != nil {
				t.Fatalf("saveSessionAllocation() error = %v", err)
			}
		},
	})

	allocation, ok, err := manager.NextSessionAllocation(context.Background(), 30*time.Second)
	if err != nil {
		t.Fatalf("NextSessionAllocation() error = %v", err)
	}
	if !ok {
		t.Fatalf("NextSessionAllocation() ok=false, want true")
	}
	if allocation.SessionID != "test-session" {
		t.Fatalf("allocation.SessionID = %q, want test-session", allocation.SessionID)
	}
	if allocation.Status != sessionallocation.StatusAllocating {
		t.Fatalf("allocation.Status = %q, want allocating", allocation.Status)
	}
}

func TestNextExternalSessionAllocationClaimsRequestCreatedWhileSubscribing(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.SetSessionAllocationNotifier(&subscribeHookNotifier{
		onSubscribe: func() {
			if err := manager.saveSessionAllocation(context.Background(), &sessionallocation.AllocationRequest{
				SessionID: "test-session",
				ManagerID: "manager-a",
				Request:   &entities.RunServerRequest{UserID: "test-user", Scope: entities.ScopeUser},
				Status:    sessionallocation.StatusPending,
			}); err != nil {
				t.Fatalf("saveSessionAllocation() error = %v", err)
			}
		},
	})

	allocation, ok, err := manager.NextExternalSessionAllocation(context.Background(), "manager-a", 30*time.Second)
	if err != nil {
		t.Fatalf("NextExternalSessionAllocation() error = %v", err)
	}
	if !ok {
		t.Fatalf("NextExternalSessionAllocation() ok=false, want true")
	}
	if allocation.SessionID != "test-session" {
		t.Fatalf("allocation.SessionID = %q, want test-session", allocation.SessionID)
	}
	if allocation.Status != sessionallocation.StatusAllocating {
		t.Fatalf("allocation.Status = %q, want allocating", allocation.Status)
	}
}

func TestCompleteSessionAllocationDeletesAllocationSecret(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}

	if err := manager.saveSessionAllocation(context.Background(), &sessionallocation.AllocationRequest{
		SessionID: "test-session",
		Request:   &entities.RunServerRequest{UserID: "test-user"},
		Status:    sessionallocation.StatusAllocating,
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}

	claim, err := manager.getSessionAllocation(context.Background(), "test-session")
	if err != nil {
		t.Fatal(err)
	}
	allocation, err := manager.CompleteSessionAllocation(context.Background(), "test-session", sessionallocation.AllocationResult{AllocationID: claim.AllocationID, Generation: claim.Generation,
		Status:             sessionallocation.StatusAssigned,
		AllocatedSessionID: "allocated-session",
	})
	if err != nil {
		t.Fatalf("CompleteSessionAllocation() error = %v", err)
	}
	if allocation.SessionID != "test-session" || allocation.AllocatedSessionID != "allocated-session" {
		t.Fatalf("completion did not preserve public-to-allocated ID mapping: %#v", allocation)
	}

	_, err = manager.client.CoreV1().Secrets("test-ns").Get(context.Background(), sessionAllocationSecretName("test-session"), metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("allocation Secret should be deleted, got err=%v", err)
	}
}

func TestSessionAllocationCannotBeClaimedTwice(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())
	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.saveSessionAllocation(context.Background(), &sessionallocation.AllocationRequest{
		SessionID: "test-session",
		Request:   &entities.RunServerRequest{UserID: "test-user"},
		Status:    sessionallocation.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := manager.NextSessionAllocation(context.Background(), 0); err != nil || !ok {
		t.Fatalf("first claim = ok=%t err=%v, want ok=true", ok, err)
	}
	if _, ok, err := manager.NextSessionAllocation(context.Background(), 0); err != nil || ok {
		t.Fatalf("second claim = ok=%t err=%v, want ok=false", ok, err)
	}
}

func TestCompleteSessionAllocationRejectsInvalidTransition(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())
	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.saveSessionAllocation(ctx, &sessionallocation.AllocationRequest{
		SessionID: "test-session",
		Request:   &entities.RunServerRequest{UserID: "test-user"},
		Status:    sessionallocation.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.CompleteSessionAllocation(ctx, "test-session", sessionallocation.AllocationResult{
		Status: sessionallocation.StatusAssigned,
	}); err == nil {
		t.Fatal("completion from pending without allocated session ID succeeded")
	}
	allocation, err := manager.getSessionAllocation(ctx, "test-session")
	if err != nil {
		t.Fatal(err)
	}
	if allocation.Status != sessionallocation.StatusPending {
		t.Fatalf("status = %q, want pending", allocation.Status)
	}
}

func TestCompleteSessionAllocationRetainsFailedAllocation(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	ctx := context.Background()
	if err := manager.saveSessionAllocation(ctx, &sessionallocation.AllocationRequest{
		SessionID: "failed-session",
		Request:   &entities.RunServerRequest{UserID: "test-user", Scope: entities.ScopeUser},
		Status:    sessionallocation.StatusAllocating,
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}

	claim, err := manager.getSessionAllocation(ctx, "failed-session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CompleteSessionAllocation(ctx, "failed-session", sessionallocation.AllocationResult{AllocationID: claim.AllocationID, Generation: claim.Generation,
		Status:  sessionallocation.StatusError,
		Message: "pod admission denied",
	}); err != nil {
		t.Fatalf("CompleteSessionAllocation() error = %v", err)
	}

	allocation, err := manager.getSessionAllocation(ctx, "failed-session")
	if err != nil {
		t.Fatalf("failed allocation was not retained: %v", err)
	}
	if allocation.Status != sessionallocation.StatusError || allocation.Message != "pod admission denied" {
		t.Fatalf("retained allocation = %#v", allocation)
	}
	sessions := manager.ListSessions(entities.SessionFilter{UserID: "test-user", Scope: entities.ScopeUser})
	if len(sessions) != 1 || sessions[0].Status() != "error" {
		t.Fatalf("ListSessions() = %#v, want one error session", sessions)
	}
	provider, ok := sessions[0].(interface{ StatusMessage() string })
	if !ok {
		t.Fatal("listed error session does not expose StatusMessage")
	}
	if provider.StatusMessage() != "pod admission denied" {
		t.Fatalf("StatusMessage() = %q", provider.StatusMessage())
	}
}

func TestDeletePendingSessionAllocation(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	client := fake.NewSimpleClientset()
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	ctx := context.Background()
	if err := manager.saveSessionAllocation(ctx, &sessionallocation.AllocationRequest{
		SessionID: "pending-session",
		Request:   &entities.RunServerRequest{UserID: "test-user"},
		Status:    sessionallocation.StatusPending,
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}

	deleted, err := manager.DeletePendingSessionAllocation(ctx, "pending-session")
	if err != nil {
		t.Fatalf("DeletePendingSessionAllocation() error = %v", err)
	}
	if !deleted {
		t.Fatal("DeletePendingSessionAllocation() deleted=false, want true")
	}
	_, err = client.CoreV1().Secrets("test-ns").Get(
		ctx,
		sessionAllocationSecretName("pending-session"),
		metav1.GetOptions{},
	)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("allocation Secret still exists or returned unexpected error: %v", err)
	}
}

func TestDeletePendingSessionAllocationDeletesClaimedOrphan(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	client := fake.NewSimpleClientset()
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	ctx := context.Background()
	if err := manager.saveSessionAllocation(ctx, &sessionallocation.AllocationRequest{
		SessionID: "allocating-session",
		Request:   &entities.RunServerRequest{UserID: "test-user"},
		Status:    sessionallocation.StatusAllocating,
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}

	deleted, err := manager.DeletePendingSessionAllocation(ctx, "allocating-session")
	if err != nil {
		t.Fatalf("DeletePendingSessionAllocation() error = %v", err)
	}
	if !deleted {
		t.Fatal("DeletePendingSessionAllocation() deleted=false, want true")
	}
	if _, err := client.CoreV1().Secrets("test-ns").Get(
		ctx,
		sessionAllocationSecretName("allocating-session"),
		metav1.GetOptions{},
	); !apierrors.IsNotFound(err) {
		t.Fatalf("allocation Secret still exists or returned unexpected error: %v", err)
	}
}

func TestDeletePendingSessionAllocationDeletesFailedAllocation(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	ctx := context.Background()
	if err := manager.saveSessionAllocation(ctx, &sessionallocation.AllocationRequest{
		SessionID: "failed-session",
		Request:   &entities.RunServerRequest{UserID: "test-user"},
		Status:    sessionallocation.StatusError,
		Message:   "failed",
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}

	deleted, err := manager.DeletePendingSessionAllocation(ctx, "failed-session")
	if err != nil || !deleted {
		t.Fatalf("DeletePendingSessionAllocation() = (%t, %v), want (true, nil)", deleted, err)
	}
}

func TestListSessionsIncludesAllocatingSessionAllocation(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}

	if err := manager.saveSessionAllocation(context.Background(), &sessionallocation.AllocationRequest{
		SessionID: "test-session",
		Request: &entities.RunServerRequest{
			UserID: "test-user",
			Scope:  entities.ScopeUser,
			Tags:   map[string]string{"purpose": "test"},
		},
		Status: sessionallocation.StatusAllocating,
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}

	sessions := manager.ListSessions(entities.SessionFilter{
		UserID: "test-user",
		Status: "allocating",
		Tags:   map[string]string{"purpose": "test"},
		Scope:  entities.ScopeUser,
	})

	if len(sessions) != 1 {
		t.Fatalf("ListSessions() returned %d sessions, want 1", len(sessions))
	}
	if sessions[0].ID() != "test-session" {
		t.Fatalf("session.ID() = %q, want test-session", sessions[0].ID())
	}
	if sessions[0].Status() != "allocating" {
		t.Fatalf("session.Status() = %q, want allocating", sessions[0].Status())
	}
}

func TestSessionAllocationInvalidatesSessionListCache(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	cache := &recordingSessionListCacheRepo{}
	manager.SetSessionListCacheRepository(cache)

	if err := manager.saveSessionAllocation(context.Background(), &sessionallocation.AllocationRequest{
		SessionID: "test-session",
		Request:   &entities.RunServerRequest{UserID: "test-user", Scope: entities.ScopeUser},
		Status:    sessionallocation.StatusPending,
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}
	if cache.invalidations != 1 {
		t.Fatalf("invalidations after save = %d, want 1", cache.invalidations)
	}

	if _, err := manager.DeletePendingSessionAllocation(context.Background(), "test-session"); err != nil {
		t.Fatalf("deleteSessionAllocation() error = %v", err)
	}
	if cache.invalidations != 2 {
		t.Fatalf("invalidations after delete = %d, want 2", cache.invalidations)
	}
}

func TestListSessionsDoesNotUseRedisListCacheWithInformer(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"

	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	cache := &recordingSessionListCacheRepo{}
	manager.SetSessionListCacheRepository(cache)

	if err := manager.saveSessionAllocation(context.Background(), &sessionallocation.AllocationRequest{
		SessionID: "test-session",
		Request: &entities.RunServerRequest{
			UserID: "test-user",
			Scope:  entities.ScopeUser,
			Tags:   map[string]string{"purpose": "test"},
		},
		Status: sessionallocation.StatusPending,
	}); err != nil {
		t.Fatalf("saveSessionAllocation() error = %v", err)
	}

	sessions := manager.ListSessions(entities.SessionFilter{
		UserID: "test-user",
		Tags:   map[string]string{"purpose": "test"},
		Scope:  entities.ScopeUser,
	})
	if len(sessions) != 1 {
		t.Fatalf("ListSessions() returned %d sessions, want 1", len(sessions))
	}
	if cache.setCalls != 0 {
		t.Fatalf("SetSessionListCache calls = %d, want 0", cache.setCalls)
	}
}

type recordingSessionListCacheRepo struct {
	setCalls      int
	invalidations int
}

func (r *recordingSessionListCacheRepo) SetSessionListCache(context.Context, string, []portrepos.CachedSessionDTO, time.Duration) error {
	r.setCalls++
	return nil
}

func (r *recordingSessionListCacheRepo) GetSessionListCache(context.Context, string) ([]portrepos.CachedSessionDTO, error) {
	return nil, nil
}

func (r *recordingSessionListCacheRepo) InvalidateSessionListCache(context.Context, string) error {
	r.invalidations++
	return nil
}

func (r *recordingSessionListCacheRepo) UpdateSessionInCache(context.Context, string, portrepos.CachedSessionDTO, time.Duration) error {
	return nil
}

func (r *recordingSessionListCacheRepo) DeleteSessionFromCache(context.Context, string, string, time.Duration) error {
	return nil
}

type subscribeHookNotifier struct {
	onSubscribe func()
}

func (n *subscribeHookNotifier) Notify(context.Context) error {
	return nil
}

func (n *subscribeHookNotifier) Subscribe(context.Context) (<-chan struct{}, func(), error) {
	if n.onSubscribe != nil {
		n.onSubscribe()
		n.onSubscribe = nil
	}
	ch := make(chan struct{})
	return ch, func() { close(ch) }, nil
}

func TestExternalAllocationRevokesProvisionOnCancelAndRecreate(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())
	cfg := config.DefaultConfig()
	cfg.KubernetesSession.Namespace = "test-ns"
	m, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	submit := func() (*sessionallocation.AllocationRequest, *ProvisionRequest) {
		if err := m.SubmitExternalSessionAllocation(ctx, "manager", "session", &sessionsettings.SessionSettings{}, &entities.RunServerRequest{UserID: "owner"}, nil); err != nil {
			t.Fatal(err)
		}
		a, ok, err := m.NextExternalSessionAllocation(ctx, "manager", 0)
		if !ok || err != nil {
			t.Fatalf("claim: %v", err)
		}
		p, ok, err := m.ClaimProvisionRequest(ctx, "session", "pod")
		if !ok || err != nil {
			t.Fatalf("provision: %v", err)
		}
		if _, ok := m.CurrentProvisionClaim(ctx, "session", p.RequestID, "pod"); !ok {
			t.Fatal("current claim rejected")
		}
		if _, ok := m.CurrentProvisionClaim(ctx, "session", p.RequestID, "other"); ok {
			t.Fatal("other pod received settings")
		}
		return a, p
	}
	a, p := submit()
	if deleted, err := m.DeletePendingSessionAllocation(ctx, "session"); !deleted || err != nil {
		t.Fatalf("cancel: %v", err)
	}
	b, q := submit()
	if a.AllocationID == b.AllocationID || p.RequestID == q.RequestID {
		t.Fatal("identity reused")
	}
	if _, ok := m.CurrentProvisionClaim(ctx, "session", p.RequestID, "pod"); ok {
		t.Fatal("old claim received replacement settings")
	}
	if err := m.revokeAllocationProvision(ctx, "session", a.AllocationID); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.CurrentProvisionClaim(ctx, "session", q.RequestID, "pod"); !ok {
		t.Fatal("replacement revoked")
	}
	r := sessionallocation.AllocationResult{ManagerID: "manager", AllocationID: a.AllocationID, Generation: a.Generation, Status: sessionallocation.StatusAssigned, AllocatedSessionID: "session"}
	if _, err := m.CompleteExternalSessionAllocation(ctx, "session", r); err == nil {
		t.Fatal("old allocation accepted")
	}
	r.AllocationID = b.AllocationID
	r.ManagerID = "other"
	if _, err := m.CompleteExternalSessionAllocation(ctx, "session", r); err == nil {
		t.Fatal("other manager accepted")
	}
	r.ManagerID = "manager"
	if _, err := m.CompleteExternalSessionAllocation(ctx, "session", r); err != nil {
		t.Fatal(err)
	}
}

func TestProvisionRequestCleanupFencesIncompleteRecords(t *testing.T) {
	m := newWorkloadTestManager(t, false)
	ctx := context.Background()
	if err := m.CreateProvisionRequestFromSettings(ctx, "s", &sessionsettings.SessionSettings{}); err != nil {
		t.Fatal(err)
	}
	secrets := m.client.CoreV1().Secrets(m.namespace)
	name := provisionRequestSecretName("s")
	sec, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sec.Data = nil
	sec.Labels["agentapi.proxy/session-id"] = "other"
	if _, err := secrets.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteProvisionRequest(ctx, "s"); err == nil {
		t.Fatal("deleted request with mismatched owner")
	}
	sec.Labels["agentapi.proxy/session-id"] = "s"
	if _, err := secrets.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteProvisionRequest(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("incomplete request not removed")
	}
}
