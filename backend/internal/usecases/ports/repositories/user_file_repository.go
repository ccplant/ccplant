package repositories

import (
	"context"
	"errors"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

var (
	ErrUserFileDenied   = errors.New("user file access denied")
	ErrUserFileNotFound = errors.New("user file not found")
	ErrUserFileConflict = errors.New("user files changed")
)

// UserFileRepository applies edits to the same snapshot used for the CAS.
// Only the session-use operation returns content for provisioning.
type UserFileRepository interface {
	Create(context.Context, string, *entities.UserFile, auth.UserFileGrant[auth.UserFileCreate]) (string, error)
	List(context.Context, string, auth.UserFileGrant[auth.UserFileList]) ([]*entities.UserFile, error)
	FindByID(context.Context, string, string, auth.UserFileGrant[auth.UserFileRead]) (*entities.UserFile, string, error)
	Update(context.Context, string, string, string, auth.UserFileGrant[auth.UserFileUpdate], entities.UserFilePatch) (*entities.UserFile, string, error)
	Delete(context.Context, string, string, string, auth.UserFileGrant[auth.UserFileDelete]) error
	ForSession(context.Context, string, string, auth.UserFileUseGrant) ([]*entities.UserFile, error)
}
