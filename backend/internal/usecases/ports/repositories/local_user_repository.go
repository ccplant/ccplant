package repositories

import (
	"context"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// LocalUserAuthenticator is the pre-principal lookup for a verified key owner.
type LocalUserAuthenticator interface {
	LookupForAuthentication(context.Context, entities.UserID) (*entities.LocalUser, error)
}

type LocalUserRepository interface {
	LocalUserAuthenticator
	Create(context.Context, auth.LocalUserGrant[auth.LocalUserCreate]) error
	List(context.Context, auth.LocalUserGrant[auth.LocalUserList]) ([]entities.LocalUser, error)
	Get(context.Context, auth.LocalUserGrant[auth.LocalUserRead]) (*entities.LocalUser, error)
	Update(context.Context, auth.LocalUserGrant[auth.LocalUserUpdate]) (*entities.LocalUser, error)
	TransitionStatus(context.Context, auth.LocalUserGrant[auth.LocalUserTransition]) (*entities.LocalUser, error)
	Delete(context.Context, auth.LocalUserGrant[auth.LocalUserDelete]) error
	ForTokenCreate(context.Context, auth.LocalUserGrant[auth.LocalUserTokenCreate]) (*entities.LocalUser, error)
	ForTokenList(context.Context, auth.LocalUserGrant[auth.LocalUserTokenList]) (*entities.LocalUser, error)
	ForTokenDelete(context.Context, auth.LocalUserGrant[auth.LocalUserTokenDelete]) (*entities.LocalUser, error)
}
