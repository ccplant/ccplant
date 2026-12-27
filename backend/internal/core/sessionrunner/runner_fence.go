package sessionrunner

import "context"

// RunnerIdentity distinguishes registrations even when an ID is reused.
type RunnerIdentity struct {
	ID, Manager, Pool string
	credential        string
	Created           int64
}

func IdentityOf(r *Runner) RunnerIdentity {
	if r == nil {
		return RunnerIdentity{}
	}
	return RunnerIdentity{r.ID, r.ManagerID, r.Pool, r.TokenHash, r.CreatedAt.UnixNano()}
}

type runnerFenceKey struct{}

func WithRunnerFence(ctx context.Context, r *Runner) context.Context {
	return context.WithValue(ctx, runnerFenceKey{}, IdentityOf(r))
}

func CheckRunnerFence(ctx context.Context, r *Runner) bool {
	expected, ok := ctx.Value(runnerFenceKey{}).(RunnerIdentity)
	return !ok || expected == IdentityOf(r)
}

type staleRunnerKey struct{}

func WithStaleRunnerFence(ctx context.Context, r *Runner) context.Context {
	return context.WithValue(WithRunnerFence(ctx, r), staleRunnerKey{}, r.LastSeen.UnixNano())
}

func SameLastSeen(ctx context.Context, r *Runner) bool {
	seen, ok := ctx.Value(staleRunnerKey{}).(int64)
	return !ok || seen == r.LastSeen.UnixNano()
}
