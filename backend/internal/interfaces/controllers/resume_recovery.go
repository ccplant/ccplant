package controllers

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	repo "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/metrics"
)

const resumeAction = "Ask the operator to verify the runtime and saved workspace before retrying. Do not resend the initial message."

func resumeFailureMessage(r *repo.SessionRoute) string {
	last := "Last save time unavailable."
	if !r.LastSavedAt.IsZero() {
		last = "Last saved at " + r.LastSavedAt.UTC().Format(time.RFC3339) + "."
	}
	if !r.LastSuspendedAt.IsZero() {
		last += " Last suspended at " + r.LastSuspendedAt.UTC().Format(time.RFC3339) + "."
	}
	return r.ResumeFailure + ". " + last + " " + resumeAction
}

func resumeFailureResponse(ctx echo.Context, r *repo.SessionRoute) error {
	code := http.StatusConflict
	if ctx.Request().Method == http.MethodGet && strings.HasSuffix(ctx.Request().URL.Path, "/status") {
		code = http.StatusOK
	}
	last := "unknown"
	if !r.LastSuspendedAt.IsZero() {
		last = r.LastSuspendedAt.UTC().Format(time.RFC3339Nano)
	}
	saved := "unknown"
	if !r.LastSavedAt.IsZero() {
		saved = r.LastSavedAt.UTC().Format(time.RFC3339Nano)
	}
	return ctx.JSON(code, map[string]string{
		"session_id": r.SessionID, "status": "error", "reason": r.ResumeFailure,
		"last_suspended_at": last, "last_saved_at": saved,
		"action": resumeAction, "message": resumeFailureMessage(r),
	})
}

func (c *SessionPoolController) reconcileResumes(ctx context.Context, manager string, routes []*repo.SessionRoute, allocations []*core.Allocation, local map[string]bool, observations map[string]core.ResumeProbe) map[string]core.ResumeProbe {
	probes := map[string]core.ResumeProbe{}
	bySession := map[string]*core.Allocation{}
	for _, a := range allocations {
		if a != nil && a.ManagerID == manager && a.Status == core.AllocationRunning {
			bySession[a.SessionID] = a
		}
	}
	for _, r := range routes {
		if r == nil || r.ManagerID != manager || r.Transport != repo.SessionRouteTransportDirectRuntime || r.Status != "resuming" || r.DeletionRequestID != "" || !local[r.RemoteSessionID] || r.StatusUpdatedAt.IsZero() || c.now().Sub(r.StatusUpdatedAt) < missingResumingRunnerRecoveryDelay {
			continue
		}
		a := bySession[r.SessionID]
		if !observeRuntime(r).matchesAllocation(a, c.now()) {
			continue
		}
		p := observations[a.RunnerID]
		if p.AllocationID != a.AllocationID || p.Generation != a.Generation || !p.Since.Equal(r.StatusUpdatedAt) {
			probes[a.RunnerID] = core.ResumeProbe{AllocationID: a.AllocationID, Generation: a.Generation, Since: r.StatusUpdatedAt}
			continue
		}
		if (!p.Missing && (p.UID == "" || p.Reason == "")) || checkRuntimeConnection(ctx, c.managerTunnel, r.SessionID, nil) != probeDisconnected {
			continue
		}
		c.recoverTerminatedResume(ctx, r, a, p)
	}
	return probes
}

func (c *SessionPoolController) recoverTerminatedResume(ctx context.Context, r *repo.SessionRoute, a *core.Allocation, p core.ResumeProbe) {
	// A missing connection can also mean that the liveness store is
	// unavailable. Never move a running allocation on this evidence.
	reason := "Manager observed a failed Pod"
	if p.Missing {
		reason = "Manager could not find the Pod"
	} else if p.Reason == "Evicted" {
		reason = "Manager observed an evicted Pod"
	}
	next := *r
	next.Status = "error"
	if !inspectResumeCheckpoint(ctx, c.stateStore, &next) {
		reason += ". Checkpoint unavailable"
	}
	if next.ResumeRetried {
		reason += ". Retry limit reached"
	}
	// A checkpoint read may outlast the observed assignment. Revalidate
	// after I/O, then rely on the route revision to fence concurrent reports.
	assignment, ok := currentRuntimeAssignment(ctx, c.store, r, c.now())
	if !ok || assignment != a.AllocationID || checkRuntimeConnection(ctx, c.managerTunnel, r.SessionID, nil) != probeDisconnected {
		return
	}
	next.ResumeFailure = reason + ". Runtime execution is unconfirmed"
	next.StatusUpdatedAt = c.now()
	if err := c.routes.Save(ctx, &next); err != nil {
		return
	}
	metrics.ResumePodFailure(p.Missing, next.StatusUpdatedAt.Sub(r.StatusUpdatedAt))
	*r = next
	c.notifyRouteStatus(r)
}

// Only an explicit user request may retry. The same runtime must still own
// the allocation and its lifecycle handler must accept an in-place resume.
func (c *SessionController) canRetryResume(ctx context.Context, r *repo.SessionRoute) bool {
	if r.Status != "error" || r.ResumeFailure == "" || r.ResumeRetried || checkRuntimeConnection(ctx, c.esmControlTunnel, r.SessionID, nil) != probeConnected {
		return false
	}
	store, _ := c.sessionRunnerStore.(core.Store)
	if _, ok := currentRuntimeAssignment(ctx, store, r, time.Now()); !ok {
		return false
	}
	return inspectResumeCheckpoint(ctx, c.sessionStateStore, r)
}

func inspectResumeCheckpoint(ctx context.Context, store interface {
	Load(context.Context, string) (io.ReadCloser, error)
}, r *repo.SessionRoute) bool {
	if store == nil {
		return false
	}
	body, err := store.Load(ctx, r.SessionID)
	if err != nil || body == nil {
		return false
	}
	defer func() { _ = body.Close() }()
	if metadata, ok := body.(interface{ SavedAt() time.Time }); ok {
		r.LastSavedAt = metadata.SavedAt()
	}
	var first [1]byte
	_, err = io.ReadFull(body, first[:])
	return err == nil
}
