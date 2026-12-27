package repositories

import (
	"context"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

var ErrDeliveryConflict = deliveryConflictError{}

type deliveryConflictError struct{}

func (deliveryConflictError) Error() string { return "delivery ownership changed" }

type DeliveryRepository interface {
	Enqueue(context.Context, *entities.Delivery) (*entities.Delivery, bool, error)
	ClaimNext(context.Context, string, []entities.DeliveryDestination, time.Time, time.Duration) (*entities.Delivery, error)
	Dispatch(context.Context, string, time.Time) (*entities.Delivery, error)
	Complete(context.Context, string, string, int64, time.Time) error
	Retry(context.Context, string, string, int64, string, time.Time, time.Time) error
	Fail(context.Context, string, string, int64, string, time.Time) error
	Get(context.Context, string) (*entities.Delivery, error)
	Trace(context.Context, string) (*entities.DeliveryTrace, error)
}
