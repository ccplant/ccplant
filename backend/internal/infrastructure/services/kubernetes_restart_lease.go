package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	restartOwner         = "agentapi.proxy/restart-owner"
	restartGeneration    = "agentapi.proxy/restart-generation"
	restartExpiry        = "agentapi.proxy/restart-expires-at"
	restartLeaseDuration = 10 * time.Minute
)

type restartLease struct{ request, owner, generation string }
type restartLeaseKey struct{}

// A late phase must not outlive the parent worker's absolute deadline.
func restartDeadline(ctx context.Context) string {
	expiry := time.Now().Add(restartLeaseDuration)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(expiry) {
		expiry = deadline
	}
	return expiry.UTC().Format(time.RFC3339Nano)
}

func restartBusy(a map[string]string) bool {
	switch a[restartPhaseAnnotation] {
	case "pausing", "stopping", "resuming":
		until, _ := time.Parse(time.RFC3339Nano, a[restartExpiry])
		return until.After(time.Now())
	}
	return false
}

func (l restartLease) owns(a map[string]string) bool {
	return l.owner != "" && a[restartOwner] == l.owner && a[restartGeneration] == l.generation && a[restartRequestAnnotation] == l.request && restartBusy(a)
}

// Update the exact Service we inspected. A competing claim changes resourceVersion.
func (m *KubernetesSessionManager) claimRestart(ctx context.Context, svc *corev1.Service, request, phase string) (context.Context, error) {
	svc = svc.DeepCopy()
	if svc.Annotations == nil {
		svc.Annotations = map[string]string{}
	}
	a := svc.Annotations
	until, _ := time.Parse(time.RFC3339Nano, a[sessionSuspendOwnerExpiresAtAnnotation])
	if a[sessionSuspendOwnerAnnotation] != "" && until.After(time.Now()) {
		return ctx, fmt.Errorf("session suspend is in progress")
	}
	if restartBusy(a) {
		return ctx, errSessionRestartInProgress
	}
	n, _ := strconv.ParseUint(a[restartGeneration], 10, 64)
	l := restartLease{request, uuid.NewString(), strconv.FormatUint(n+1, 10)}
	a[restartOwner], a[restartGeneration], a[restartRequestAnnotation] = l.owner, l.generation, l.request
	a[restartHoldAnnotation], a[restartPhaseAnnotation] = "true", phase
	a[restartExpiry] = restartDeadline(ctx)
	if _, err := m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{}); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, restartLeaseKey{}, l), nil
}

var errRestartLost = errors.New("restart ownership changed")

func (m *KubernetesSessionManager) ownedRestart(ctx context.Context, ks *KubernetesSession) (*corev1.Service, error) {
	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, ks.ServiceName(), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	l, _ := ctx.Value(restartLeaseKey{}).(restartLease)
	if !l.owns(svc.Annotations) {
		return nil, errRestartLost
	}
	return svc, nil
}

func (m *KubernetesSessionManager) setRestartPhase(ctx context.Context, ks *KubernetesSession, id, phase string) (result error) {
	// Even a lost Update acknowledgement can mean that a terminal write
	// committed. Preserve the underlying error for ownership checks and logs.
	if phase != "resuming" {
		defer func() {
			if result != nil {
				result = errors.Join(repositories.ErrRestartOutcomeUnknown, result)
			}
		}()
	}
	saveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var err error
	for range 3 {
		var svc *corev1.Service
		svc, err = m.ownedRestart(saveCtx, ks)
		if errors.Is(err, errRestartLost) {
			return err
		}
		if err == nil {
			a := svc.Annotations
			if a[restartRequestAnnotation] != id {
				return errRestartLost
			}
			a[restartPhaseAnnotation] = phase
			// Resuming continues the original claim through Pod recreation.
			// The persistence timeout only bounds the Service RPCs.
			if phase != "resuming" {
				delete(a, restartOwner)
				delete(a, restartExpiry)
				if phase == "ready" {
					delete(a, restartHoldAnnotation)
				}
			}
			_, err = m.client.CoreV1().Services(m.namespace).Update(saveCtx, svc, metav1.UpdateOptions{})
			if err == nil {
				return nil
			}
		}
		log.Printf("[SESSION_RESTART] service=%s phase=%s persistence failed (%T)", ks.ServiceName(), phase, err)
	}
	return err
}

// Reconciliation never starts or stops an agent. Only a checkpointed snapshot
// and the corresponding runtime can establish completion after a lost reply.
func (m *KubernetesSessionManager) ReconcileRestart(ctx context.Context, id, request string, pause bool) error {
	ks, ok := m.GetSession(id).(*KubernetesSession)
	if !ok || ks == nil {
		return fmt.Errorf("session unavailable")
	}
	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, ks.ServiceName(), metav1.GetOptions{})
	if err != nil {
		return err
	}
	a := svc.Annotations
	phase := a[restartPhaseAnnotation]
	if request == "" || a[restartRequestAnnotation] != request {
		return errRestartLost
	}
	if pause && (phase == "paused" || phase == "process_paused") && a[restartHoldAnnotation] == "true" {
		return nil
	}
	if !pause && phase == "ready" && a[restartHoldAnnotation] != "true" {
		return nil
	}
	if pause && phase != "pausing" || !pause && phase != "stopping" && phase != "resuming" {
		return errRestartLost
	}
	ctx, err = m.claimRestart(ctx, svc, request, phase)
	if errors.Is(err, errSessionRestartInProgress) {
		return repositories.ErrRestartOutcomeUnknown
	}
	if err != nil {
		return err
	}
	saved, err := m.restartSettings(ctx, ks, false)
	result := "failed"
	checkpointed := err == nil && saved.Session.ID != "" && saved.Session.ResumeFrom == saved.Session.ID
	if pause && checkpointed && !saved.Paused {
		// An already suspended workload has no process to answer /status.
		if exists, lookupErr := m.sessionWorkloadExists(ctx, ks); lookupErr == nil && !exists {
			result = "paused"
		}
	} else if checkpointed && saved.Restart {
		status, rid := m.restartStatus(ctx, ks)
		if pause && saved.Paused && status == "paused" {
			result = "process_paused"
		}
		if !pause && !saved.Paused && saved.RestartID == request && rid == request && status == "ready" {
			result = "ready"
		}
	}
	if err := m.setRestartPhase(context.WithoutCancel(ctx), ks, request, result); err != nil {
		return err
	}
	if result == "failed" {
		return fmt.Errorf("interrupted operation: checkpoint or runtime could not be confirmed; retry with a new request")
	}
	return nil
}
