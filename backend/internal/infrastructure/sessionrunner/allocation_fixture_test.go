package sessionrunner

import (
	"context"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

func testRunnerClaim(ctx context.Context, store core.Store, id string) context.Context {
	runner, _ := store.GetRunner(ctx, id)
	return core.WithRunnerClaim(ctx, runner)
}
func testRunnerResult(ctx context.Context, store core.Store, id string, a *core.Allocation, status core.AllocationStatus) context.Context {
	runner, _ := store.GetRunner(ctx, id)
	return core.WithRunnerResult(ctx, runner, status, a.SessionID, a.AllocationID, a.LeaseID, a.Generation)
}
func testObservation(ctx context.Context, store core.Store, id string, retry bool) context.Context {
	a, _ := store.GetAllocation(ctx, id)
	if retry {
		return core.WithRecovery(ctx, a)
	}
	return core.WithCancellation(ctx, a)
}
