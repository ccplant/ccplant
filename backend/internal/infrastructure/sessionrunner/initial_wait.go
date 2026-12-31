package sessionrunner

import (
	"context"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

// FailUnclaimed competes with ClaimNext on the same record version. Keep a
// terminal receipt so a failed route write can be retried after a restart.
func (s *Store) FailUnclaimed(ctx context.Context, expected *core.Allocation) error {
	if expected == nil || expected.AllocationID == "" {
		return core.ErrConflict
	}
	var a core.Allocation
	return s.mutate(ctx, allocationName(expected.SessionID), &a, func() error {
		if !a.InitialWait() || !core.CancellationMatches(ctx, &a) || a.RuntimeTokenHash != expected.RuntimeTokenHash || !a.CreatedAt.Equal(expected.CreatedAt) {
			return core.ErrConflict
		}
		a.Status = core.AllocationFailed
		a.RuntimeToken = ""
		a.UpdatedAt = s.now()
		return nil
	})
}
