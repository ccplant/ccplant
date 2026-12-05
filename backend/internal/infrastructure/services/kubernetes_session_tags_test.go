package services

import (
	"context"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestUpdateSessionTagsPersistsServiceAndMemory(t *testing.T) {
	const sessionID = "session-1"
	client := fake.NewSimpleClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: "agentapi-session-" + sessionID + "-svc", Namespace: "test",
		Labels: map[string]string{"agentapi.proxy/session-id": sessionID, "agentapi.proxy/tag-existing": "kept"},
	}})
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{Tags: map[string]string{"existing": "kept"}}, "", "", "", "test", 0, nil, nil)
	manager := &KubernetesSessionManager{client: client, namespace: "test", sessions: map[string]*KubernetesSession{sessionID: session}}
	tags := map[string]string{"slack_channel": "C1", "slack_thread_ts": "100.1", "slack_delivery_transport": "worker-rpc-v1"}

	if err := manager.UpdateSessionTags(context.Background(), sessionID, tags); err != nil {
		t.Fatal(err)
	}
	svc, err := client.CoreV1().Services("test").Get(context.Background(), "agentapi-session-"+sessionID+"-svc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Labels["agentapi.proxy/tag-existing"] != "kept" || svc.Labels["agentapi.proxy/tag-slack_channel"] != "C1" || svc.Labels["agentapi.proxy/tag-slack_thread_ts"] != "100.1" {
		t.Fatalf("service labels = %#v", svc.Labels)
	}
	if session.Tags()["existing"] != "kept" || session.Tags()["slack_channel"] != "C1" || session.Tags()["slack_delivery_transport"] != "worker-rpc-v1" {
		t.Fatalf("session tags = %#v", session.Tags())
	}
}
