package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

type DeliveryOperation uint8

const (
	QueueAgent DeliveryOperation = iota + 1
	QueueSlack
	ClaimDelivery
	DispatchDelivery
	ReadDelivery
	TraceDelivery
	CompleteDelivery
	RetryDelivery
	FailDelivery
)

type deliveryKey struct{}
type DeliveryGrant struct {
	principal serviceauth.Principal
	operation DeliveryOperation
	request   [32]byte
	current   func(context.Context, *entities.Delivery) bool
}

// AuthorizeDelivery binds one authenticated worker request. The live check is
// repeated on the row selected by each CAS attempt, never serialized to a job.
func AuthorizeDelivery(ctx context.Context, op DeliveryOperation, current func(context.Context, *entities.Delivery) bool, args ...any) context.Context {
	p, ok := serviceauth.FromContext(ctx)
	body, err := json.Marshal(args)
	if !ok || p.Kind() != serviceauth.SlackWorker || op < QueueAgent || op > FailDelivery || current == nil || err != nil {
		return context.WithValue(ctx, deliveryKey{}, DeliveryGrant{})
	}
	return context.WithValue(ctx, deliveryKey{}, DeliveryGrant{p, op, sha256.Sum256(body), current})
}
func DeliveryAccess(ctx context.Context, op DeliveryOperation, args ...any) (DeliveryGrant, bool) {
	g, _ := ctx.Value(deliveryKey{}).(DeliveryGrant)
	body, err := json.Marshal(args)
	return g, err == nil && g.operation == op && g.principal.Matches(ctx) && g.request == sha256.Sum256(body)
}
func (g DeliveryGrant) Allows(ctx context.Context, d *entities.Delivery) bool {
	return d != nil && g.current != nil && g.principal.Matches(ctx) && g.current(ctx, d)
}
