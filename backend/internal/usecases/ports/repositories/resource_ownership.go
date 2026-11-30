package repositories

import (
	"context"
	"errors"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

var ErrResourceOwnershipConflict = errors.New("resource ownership changed during transfer")

type ResourceOwnership struct {
	Scope   entities.ResourceScope
	OwnerID string
	TeamID  string
}

// ResourceOwnershipTransferRepository atomically changes only ownership
// metadata when the persisted owner still matches expected. Implementations
// must preserve every non-ownership field, including write-only secret data.
type ResourceOwnershipTransferRepository interface {
	TransferOwnership(ctx context.Context, id string, expected, target ResourceOwnership) error
}
