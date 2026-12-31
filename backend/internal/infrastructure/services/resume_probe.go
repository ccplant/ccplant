package services

import (
	"context"
	"fmt"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (m *KubernetesSessionManager) ObserveResume(ctx context.Context, id string, p core.ResumeProbe) core.ResumeProbe {
	result := core.ResumeProbe{AllocationID: p.AllocationID, Generation: p.Generation, Since: p.Since}
	name := "agentapi-session-" + id
	if m.isPVCEnabled() {
		return result
	}
	ready, err := m.sessionHasReadyEndpoint(ctx, name+"-svc")
	if err != nil || ready {
		return result
	}
	pod, err := m.client.CoreV1().Pods(m.namespace).Get(ctx, name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		result.Missing = true
		return result
	}
	if err != nil || pod.DeletionTimestamp != nil || metav1.GetControllerOf(pod) != nil || pod.CreationTimestamp.After(p.Since) || pod.Status.Phase != v1.PodFailed {
		return result
	}
	result.UID = string(pod.UID)
	result.Reason = pod.Status.Reason
	if result.Reason == "" {
		result.Reason = "Failed"
	}
	return result
}

const resumeAttemptAnnotation = "agentapi.proxy/recovered-resume"

func (m *KubernetesSessionManager) prepareFailedResume(ctx context.Context, s *KubernetesSession, svc *v1.Service, reason string) error {
	if reason == "" {
		reason = "Failed"
	}
	if svc.Annotations[resumeAttemptAnnotation] != "" {
		return fmt.Errorf("%s: resume attempt exhausted; last save unknown, inspect the checkpoint before retrying", reason)
	}
	settings, err := m.CurrentSessionSettings(ctx, s.ID())
	if err != nil || settings == nil || settings.Session.ID == "" || !settings.Session.PersistenceEnabled || m.config.SessionPersistence.Backend == "" {
		return fmt.Errorf("%s: saved conversation unavailable; last save unknown, restore a checkpoint before retrying", reason)
	}
	// Claim this retry with the Service resourceVersion before deleting anything.
	if svc.Annotations == nil {
		svc.Annotations = map[string]string{}
	}
	svc.Annotations[resumeAttemptAnnotation] = reason
	if _, err = m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{}); err != nil {
		return err
	}
	settings.RequireCheckpoint()
	return m.PrepareSessionResume(ctx, s.ID(), settings)
}
