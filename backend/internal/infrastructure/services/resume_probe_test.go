package services

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestResumeRecoveryEvictedStandalonePod(t *testing.T) {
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
	}, SessionPersistence: config.SessionPersistenceConfig{Backend: "s3", SuspendAfter: "1h"}}
	settingsData, err := sessionsettings.MarshalYAML(&sessionsettings.SessionSettings{InitialMessage: "first", Session: sessionsettings.SessionMeta{
		ID: sessionID, UserID: "user-1", AgentType: "pi", PersistenceEnabled: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	oldUID := types.UID("old-workload")
	client := fake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: podName + "-svc", Namespace: namespace}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: podName + "-settings", Namespace: namespace}, Data: map[string][]byte{"settings.yaml": settingsData}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: namespace, UID: oldUID}, Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}},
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
	session.SetStatus("starting")

	if _, restoring, err := manager.EnsureSessionWorkload(context.Background(), sessionID); err != nil || !restoring {
		t.Fatalf("resume: %v %v", restoring, err)
	}
	if !deleteRequested.Load() || !oldDeleted.Load() {
		t.Fatal("old UID was not replaced")
	}
	st, err := manager.CurrentSessionSettings(context.Background(), sessionID)
	if err != nil || !st.Restart || st.Session.ResumeFrom != sessionID || st.InitialMessage != "" {
		t.Fatalf("unsafe resume settings, err=%v", err)
	}
}
