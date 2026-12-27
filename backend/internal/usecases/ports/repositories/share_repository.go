package repositories

import (
	"context"
	"errors"
	"net/http"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

var ErrShareNotFound = errors.New("session share not found")
var ErrShareConflict = errors.New("session sharing changed")

type ShareRepository interface {
	Save(context.Context, *entities.SessionShare, auth.ShareWriteGrant) error
	FindByToken(*http.Request, string, auth.LegacyShareGrant) (*entities.SessionShare, error)
	Runtime(*http.Request, string, auth.ShareLookupGrant) (auth.ShareRuntimeGrant, bool)
	FindForChange(context.Context, string, auth.ShareLookupGrant) (*entities.SessionShare, error)
	FindBySessionID(context.Context, string, auth.ShareLookupGrant) (*entities.SessionShare, error)
	Delete(context.Context, string, auth.ShareRevokeGrant) error
	CleanupSession(DeletedSession) error
	CleanupExpired() (int, error)
}

// DeletedSession can only be obtained after the session manager accepts deletion.
type DeletedSession struct{ id string }

func (d DeletedSession) ID() string { return d.id }
func DeleteSessionAndShare(manager SessionManager, shares ShareRepository, id string) error {
	if err := manager.DeleteSession(id); err != nil {
		return err
	}
	if shares != nil {
		_ = shares.CleanupSession(DeletedSession{id})
	}
	return nil
}
