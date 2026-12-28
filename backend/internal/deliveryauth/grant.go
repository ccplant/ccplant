// Package deliveryauth binds outbox operations to an authenticated Slack worker
// request. Only the assignment snapshot crosses the queue, never a grant.
package deliveryauth

import (
	"context"
	"crypto/sha256"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

type Enqueue struct{}
type Claim struct{}
type Dispatch struct{}
type Complete struct{}
type Retry struct{}
type Fail struct{}
type Read struct{}
type Trace struct{}
type operation interface {
	Enqueue | Claim | Dispatch | Complete | Retry | Fail | Read | Trace
}

type Target struct {
	Assignment       entities.DeliveryBinding
	Key, Trace       string
	Body             [32]byte
	Agent, Slack     bool
	ID, Owner, Proof string
	Generation       int64
	Destination      entities.DeliveryDestination
}
type Check func(context.Context, *entities.Delivery) bool
type grant[Op operation] struct {
	principal serviceauth.Principal
	target    Target
	check     Check
	done      <-chan struct{}
}
type key struct{}

func Slack(ctx context.Context) bool {
	p, ok := serviceauth.FromContext(ctx)
	return ok && p.Kind() == serviceauth.SlackWorker && ctx.Err() == nil
}

func Bind[Op operation](ctx context.Context, target Target, check Check) context.Context {
	p, ok := serviceauth.FromContext(ctx)
	if !ok || p.Kind() != serviceauth.SlackWorker || ctx.Err() != nil || check == nil {
		return context.WithValue(ctx, key{}, struct{}{})
	}
	return context.WithValue(ctx, key{}, grant[Op]{p, target, check, ctx.Done()})
}

func Allows[Op operation](ctx context.Context, target Target) bool {
	g, ok := ctx.Value(key{}).(grant[Op])
	select {
	case <-g.done:
		return false
	default:
	}
	return ok && ctx.Err() == nil && g.principal.Matches(ctx) && g.target == target
}

func Current[Op operation](ctx context.Context, d *entities.Delivery) bool {
	g, ok := ctx.Value(key{}).(grant[Op])
	return ok && d != nil && Allows[Op](ctx, g.target) && g.check(ctx, d) && Allows[Op](ctx, g.target)
}

func Lease[Op operation](ctx context.Context, d *entities.Delivery) bool {
	if d == nil || d.LeaseProof == "" || d.LeaseOwner == "" || d.LeaseGeneration <= 0 {
		return false
	}
	return Allows[Op](ctx, Target{ID: d.ID, Owner: d.LeaseOwner, Generation: d.LeaseGeneration, Proof: d.LeaseProof}) && Current[Op](ctx, d)
}

func EnqueueTarget(d *entities.Delivery) Target {
	return Target{ID: d.SessionID, Destination: d.Destination, Assignment: d.Binding, Key: d.IdempotencyKey, Trace: d.TraceID, Body: sha256.Sum256(d.Payload)}
}
func ClaimTarget(owner string, destinations []entities.DeliveryDestination) Target {
	target := Target{Owner: owner}
	for _, dest := range destinations {
		switch dest {
		case entities.DeliveryDestinationAgent:
			target.Agent = true
		case entities.DeliveryDestinationSlack:
			target.Slack = true
		}
	}
	return target
}
