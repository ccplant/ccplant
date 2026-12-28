package services

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestEnsureSessionWorkloadWaitsForSuspendedPodDeletionBeforeRecreate(t *testing.T) {
	const (
		namespace = "test-ns"
		sessionID = "session-1"
		podName   = "agentapi-session-session-1"
	)
	pvcEnabled := false
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: namespace, Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: &pvcEnabled, CPURequest: "100m", CPULimit: "1",
		MemoryRequest: "128Mi", MemoryLimit: "512Mi",
	}}
	settingsData, err := sessionsettings.MarshalYAML(&sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{
		ID: sessionID, UserID: "user-1", AgentType: "pi",
	}})
	if err != nil {
		t.Fatal(err)
	}
	oldUID := types.UID("old-workload")
	client := fake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: podName + "-svc", Namespace: namespace, Annotations: map[string]string{
			sessionSuspendedAtAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
		}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: podName + "-settings", Namespace: namespace}, Data: map[string][]byte{"settings.yaml": settingsData}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: namespace, UID: oldUID}},
	)
	var deleteRequested atomic.Bool
	var oldDeleted atomic.Bool
	var postDeleteGets atomic.Int32
	client.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		deleteAction := action.(k8stesting.DeleteAction)
		preconditions := deleteAction.GetDeleteOptions().Preconditions
		if preconditions == nil || preconditions.UID == nil || *preconditions.UID != oldUID {
			return true, nil, fmt.Errorf("delete did not fence old workload UID: %#v", preconditions)
		}
		deleteRequested.Store(true)
		return true, nil, nil
	})
	client.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if !deleteRequested.Load() || oldDeleted.Load() || postDeleteGets.Add(1) < 2 {
			return false, nil, nil
		}
		oldDeleted.Store(true)
		if err := client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), namespace, podName); err != nil {
			return true, nil, err
		}
		return false, nil, nil
	})
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatal(err)
	}
	if manager.suspendCancel != nil {
		manager.suspendCancel()
	}
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{UserID: "user-1", AgentType: "pi"}, podName, podName+"-svc", "", namespace, 9000, nil, nil)
	manager.sessions[sessionID] = session
	session.SetStatus("suspended")

	if err := manager.CheckRunningSessionWorkload(context.Background(), sessionID); err == nil {
		t.Fatal("running-workload check accepted a suspended session")
	}
	if deleteRequested.Load() {
		t.Fatal("running-workload check deleted the suspended workload")
	}
	if _, restoring, err := manager.EnsureSessionWorkload(context.Background(), sessionID); err != nil || !restoring {
		t.Fatalf("restoring=%v err=%v", restoring, err)
	}
	if !deleteRequested.Load() || postDeleteGets.Load() < 2 {
		t.Fatalf("resume did not wait for old workload deletion: delete=%v gets=%d", deleteRequested.Load(), postDeleteGets.Load())
	}
	recreated, err := client.CoreV1().Pods(namespace).Get(context.Background(), podName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("replacement pod was not created: %v", err)
	}
	if recreated.UID == oldUID {
		t.Fatal("resume reused the terminating workload")
	}
	service, err := client.CoreV1().Services(namespace).Get(context.Background(), podName+"-svc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if service.Annotations[sessionSuspendedAtAnnotation] != "" {
		t.Fatalf("suspended annotation remained after replacement: %#v", service.Annotations)
	}
}

func TestEnsureSessionWorkloadWaitsForSuspendedDeploymentDeletionBeforeRecreate(t *testing.T) {
	const (
		namespace = "test-ns"
		sessionID = "session-1"
		name      = "agentapi-session-session-1"
	)
	pvcEnabled := true
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: namespace, Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: &pvcEnabled, CPURequest: "100m", CPULimit: "1",
		MemoryRequest: "128Mi", MemoryLimit: "512Mi",
	}, SessionPersistence: config.SessionPersistenceConfig{Backend: "volume", SuspendAfter: "1h"}}
	settingsData, err := sessionsettings.MarshalYAML(&sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{
		ID: sessionID, UserID: "user-1", AgentType: "codex-acp", PersistenceEnabled: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	oldUID := types.UID("old-deployment")
	client := fake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name + "-svc", Namespace: namespace, Annotations: map[string]string{
			sessionSuspendedAtAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
		}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-settings", Namespace: namespace}, Data: map[string][]byte{"settings.yaml": settingsData}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: oldUID}},
	)
	var deleteRequested atomic.Bool
	var oldDeleted atomic.Bool
	var postDeleteGets atomic.Int32
	client.PrependReactor("delete", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		deleteAction := action.(k8stesting.DeleteAction)
		preconditions := deleteAction.GetDeleteOptions().Preconditions
		if preconditions == nil || preconditions.UID == nil || *preconditions.UID != oldUID {
			return true, nil, fmt.Errorf("delete did not fence old workload UID: %#v", preconditions)
		}
		deleteRequested.Store(true)
		return true, nil, nil
	})
	client.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if !deleteRequested.Load() || oldDeleted.Load() || postDeleteGets.Add(1) < 2 {
			return false, nil, nil
		}
		oldDeleted.Store(true)
		if err := client.Tracker().Delete(appsv1.SchemeGroupVersion.WithResource("deployments"), namespace, name); err != nil {
			return true, nil, err
		}
		return false, nil, nil
	})
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatal(err)
	}
	if manager.suspendCancel != nil {
		manager.suspendCancel()
	}
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{UserID: "user-1", AgentType: "codex-acp"}, name, name+"-svc", name+"-pvc", namespace, 9000, nil, nil)
	manager.sessions[sessionID] = session
	session.SetStatus("suspended")

	if _, restoring, err := manager.EnsureSessionWorkload(context.Background(), sessionID); err != nil || !restoring {
		t.Fatalf("restoring=%v err=%v", restoring, err)
	}
	if !deleteRequested.Load() || postDeleteGets.Load() < 2 {
		t.Fatalf("resume did not wait for old workload deletion: delete=%v gets=%d", deleteRequested.Load(), postDeleteGets.Load())
	}
	recreated, err := client.AppsV1().Deployments(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("replacement deployment was not created: %v", err)
	}
	if recreated.UID == oldUID {
		t.Fatal("resume reused the terminating workload")
	}
}

func TestEnsureSessionWorkloadRecreatesMissingDeployment(t *testing.T) {
	pvcEnabled := true
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: &pvcEnabled, CPURequest: "100m", CPULimit: "1",
		MemoryRequest: "128Mi", MemoryLimit: "512Mi",
	}, SessionPersistence: config.SessionPersistenceConfig{Backend: "volume", SuspendAfter: "1h"}}
	settingsData, err := sessionsettings.MarshalYAML(&sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{
		ID: "session-1", UserID: "user-1", AgentType: "codex-acp", PersistenceEnabled: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-session-1-svc", Namespace: "test-ns", Annotations: map[string]string{
			sessionSuspendedAtAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
		}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-session-1-settings", Namespace: "test-ns"}, Data: map[string][]byte{"settings.yaml": settingsData}},
	)
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatal(err)
	}
	if manager.suspendCancel != nil {
		manager.suspendCancel()
	}
	request := &entities.RunServerRequest{UserID: "user-1", AgentType: "codex-acp"}
	session := NewKubernetesSession(
		"session-1", request, "agentapi-session-session-1",
		"agentapi-session-session-1-svc", "agentapi-session-session-1-pvc",
		"test-ns", 9000, nil, nil,
	)
	manager.sessions[session.id] = session
	session.SetStatus("suspended")

	got, restoring, err := manager.EnsureSessionWorkload(context.Background(), session.id)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !restoring {
		t.Fatalf("got session=%v restoring=%v", got, restoring)
	}
	if _, err := client.AppsV1().Deployments("test-ns").Get(context.Background(), session.DeploymentName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("deployment was not recreated: %v", err)
	}
	deployment, err := client.AppsV1().Deployments("test-ns").Get(context.Background(), session.DeploymentName(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	deployment.Status.ReadyReplicas = 1
	if _, err := client.AppsV1().Deployments("test-ns").UpdateStatus(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	service, err := client.CoreV1().Services("test-ns").Get(context.Background(), session.ServiceName(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if service.Annotations[sessionSuspendedAtAnnotation] != "" {
		t.Fatalf("suspended annotation was not cleared: %#v", service.Annotations)
	}
	secret, err := client.CoreV1().Secrets("test-ns").Get(context.Background(), "agentapi-session-session-1-settings", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var resumedSettings sessionsettings.SessionSettings
	if err := yaml.Unmarshal(secret.Data["settings.yaml"], &resumedSettings); err != nil {
		t.Fatal(err)
	}
	if resumedSettings.Session.ResumeFrom != session.ID() {
		t.Fatalf("resume_from = %q, want %q", resumedSettings.Session.ResumeFrom, session.ID())
	}
	deadline := time.Now().Add(3 * time.Second)
	for service.Annotations[sessionSuspendAtAnnotation] == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		service, err = client.CoreV1().Services("test-ns").Get(context.Background(), session.ServiceName(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}
	if service.Annotations[sessionSuspendAtAnnotation] == "" {
		t.Fatalf("post-resume suspend deadline was not scheduled: %#v", service.Annotations)
	}
}

func TestEnsureSessionWorkloadKeepsLocalManagerResumeBehavior(t *testing.T) {
	pvcEnabled := true
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: &pvcEnabled, CPURequest: "100m", CPULimit: "1",
		MemoryRequest: "128Mi", MemoryLimit: "512Mi",
	}, SessionPersistence: config.SessionPersistenceConfig{Backend: "volume", SuspendAfter: "1h"}}
	settingsData, err := sessionsettings.MarshalYAML(&sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{
		ID: "session-1", UserID: "user-1", AgentType: "claude-acp", PersistenceEnabled: true, ResumeFrom: "tpl_source",
	}})
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-session-1-svc", Namespace: "test-ns", Annotations: map[string]string{
			sessionSuspendedAtAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
		}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-session-1-settings", Namespace: "test-ns"}, Data: map[string][]byte{"settings.yaml": settingsData}},
	)
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), client)
	if err != nil {
		t.Fatal(err)
	}
	if manager.suspendCancel != nil {
		manager.suspendCancel()
	}
	session := NewKubernetesSession(
		"session-1", &entities.RunServerRequest{UserID: "user-1", AgentType: "claude-acp"}, "agentapi-session-session-1",
		"agentapi-session-session-1-svc", "agentapi-session-session-1-pvc",
		"test-ns", 9000, nil, nil,
	)
	manager.sessions[session.id] = session
	session.SetStatus("suspended")

	if _, restoring, err := manager.EnsureSessionWorkload(context.Background(), session.id); err != nil || !restoring {
		t.Fatalf("restoring=%v err=%v", restoring, err)
	}
	if _, err := client.AppsV1().Deployments("test-ns").Get(context.Background(), session.DeploymentName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("local manager runtime access did not recreate the workload: %v", err)
	}
	secret, err := client.CoreV1().Secrets("test-ns").Get(context.Background(), "agentapi-session-session-1-settings", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var resumed sessionsettings.SessionSettings
	if err := yaml.Unmarshal(secret.Data["settings.yaml"], &resumed); err != nil {
		t.Fatal(err)
	}
	if resumed.Session.ResumeFrom != "tpl_source" {
		t.Fatalf("resume_from=%q, want unchanged local manager value tpl_source", resumed.Session.ResumeFrom)
	}
}
