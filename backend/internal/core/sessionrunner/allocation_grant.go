package sessionrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

// Allocation grants are created after runner authentication. The private
// context key prevents rebinding an HTTP result to a different request.
type allocationKey struct{}
type allocationGrant struct {
	runner, manager, pool, credential string
	operation                         AllocationStatus
	session, id, lease                string
	generation                        int64
}

func WithRunnerClaim(ctx context.Context, r *Runner) context.Context {
	return withAllocation(ctx, r, AllocationLeased, "", "", "", 0)
}
func WithRunnerResult(ctx context.Context, r *Runner, op AllocationStatus, session, id, lease string, generation int64) context.Context {
	if op != AllocationClaimed && op != AllocationPending {
		return context.WithValue(ctx, allocationKey{}, allocationGrant{})
	}
	return withAllocation(ctx, r, op, session, id, lease, generation)
}
func withAllocation(ctx context.Context, r *Runner, op AllocationStatus, session, id, lease string, generation int64) context.Context {
	g := allocationGrant{}
	if r != nil {
		g = allocationGrant{r.ID, r.ManagerID, r.Pool, r.TokenHash, op, session, id, lease, generation}
	}
	return context.WithValue(ctx, allocationKey{}, g)
}
func AllocationAllowed(ctx context.Context, r *Runner, op AllocationStatus, a *Allocation) bool {
	g, ok := ctx.Value(allocationKey{}).(allocationGrant)
	if !ok || ctx.Err() != nil || r == nil || g.runner == "" || g.runner != r.ID || g.pool == "" || g.pool != r.Pool || g.manager != r.ManagerID || g.credential != r.TokenHash || g.operation != op {
		return false
	}
	if a != nil && len(a.AuthorizedManagerIDs) > 0 && !slices.Contains(a.AuthorizedManagerIDs, g.manager) {
		return false
	}
	if op == AllocationLeased {
		return a == nil || a.Pool == g.pool
	}
	return a != nil && a.RunnerRegistration == RegistrationDigest(r) && g.session != "" && g.session == a.SessionID && g.id != "" && g.id == a.AllocationID && g.generation > 0 && g.generation == a.Generation && g.lease != "" && g.lease == a.LeaseID && g.manager == a.ManagerID && g.pool == a.Pool && g.runner == a.RunnerID
}

type observationKey struct{}
type observation struct {
	id, session, pool, manager, runner, lease string
	generation                                int64
	status                                    AllocationStatus
	retry                                     bool
}

func observe(a *Allocation, retry bool) observation {
	if a == nil {
		return observation{}
	}
	return observation{a.AllocationID, a.SessionID, a.Pool, a.ManagerID, a.RunnerID, a.LeaseID, a.Generation, a.Status, retry}
}
func WithCancellation(ctx context.Context, a *Allocation) context.Context {
	return context.WithValue(ctx, observationKey{}, observe(a, false))
}
func WithRecovery(ctx context.Context, a *Allocation) context.Context {
	return context.WithValue(ctx, observationKey{}, observe(a, true))
}
func CancellationMatches(ctx context.Context, a *Allocation) bool {
	return matchesObservation(ctx, a, false)
}
func RecoveryMatches(ctx context.Context, a *Allocation) bool {
	return matchesObservation(ctx, a, true)
}
func matchesObservation(ctx context.Context, a *Allocation, retry bool) bool {
	before, ok := ctx.Value(observationKey{}).(observation)
	return ok && ctx.Err() == nil && before.session != "" && before.generation > 0 && before == observe(a, retry)
}

// RegistrationDigest binds a lease to one registration without copying
// the runner credential into the allocation.
func RegistrationDigest(r *Runner) string {
	if r == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(r.TokenHash + "\x00" + r.CreatedAt.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:])
}

// CurrentRuntime also checks the live allocation when a route projection
// still points to a previous runner after a failure or cancellation.
func (a *Allocation) CurrentRuntime(session, pool, manager, runner, hash string, generation int64, now time.Time) bool {
	if a == nil || a.SessionID != session || a.Pool != pool || manager == "" || a.ManagerID != manager || runner == "" || a.RunnerID != runner || hash == "" || a.RuntimeTokenHash != hash || generation <= 0 || generation != a.Generation {
		return false
	}
	return a.Status == AllocationRunning || a.Status == AllocationClaimed || a.Status == AllocationLeased && now.Before(a.LeaseExpiresAt)
}

// PinNativeIsolation preserves the admitted policy across retries and pool edits.
func PinNativeIsolation(route AuthorizedRoute, a *Allocation) {
	issued, ok := route.(*authorizedRoute)
	if !ok || issued == nil || issued.policy.isolation == "" {
		return
	}
	if a.Requirements == nil {
		a.Requirements = make(map[string]string)
	}
	a.Requirements[NativeIsolationLabel] = issued.policy.isolation
}
