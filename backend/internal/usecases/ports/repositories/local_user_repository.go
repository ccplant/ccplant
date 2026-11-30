package repositories

import (
	"context"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type LocalUserRepository interface {
	Create(context.Context, *entities.LocalUser) error
	GetByID(context.Context, entities.UserID) (*entities.LocalUser, error)
	GetByUsername(context.Context, string) (*entities.LocalUser, error)
	TransitionStatus(context.Context, entities.UserID, entities.UserStatus, entities.UserStatus) (*entities.LocalUser, error)
	Delete(context.Context, entities.UserID) error
}
