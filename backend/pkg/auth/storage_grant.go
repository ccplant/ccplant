package auth

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type StorageOperation interface {
	StorageList | StorageRead | StorageCreate | StorageUpdate | StorageDelete | StorageFileList | StorageFileRead | StorageFilePut | StorageFileDelete | StorageAttach
	permission() entities.Permission
}

type StorageList struct{}

func (StorageList) permission() entities.Permission { return entities.PermissionStorageList }

type StorageRead struct{}

func (StorageRead) permission() entities.Permission { return entities.PermissionStorageRead }

type StorageCreate struct{}

func (StorageCreate) permission() entities.Permission { return entities.PermissionStorageCreate }

type StorageUpdate struct{}

func (StorageUpdate) permission() entities.Permission { return entities.PermissionStorageUpdate }

type StorageDelete struct{}

func (StorageDelete) permission() entities.Permission { return entities.PermissionStorageDelete }

type StorageFileList struct{}

func (StorageFileList) permission() entities.Permission { return entities.PermissionStorageFileList }

type StorageFileRead struct{}

func (StorageFileRead) permission() entities.Permission { return entities.PermissionStorageFileRead }

type StorageFilePut struct{}

func (StorageFilePut) permission() entities.Permission { return entities.PermissionStorageFilePut }

type StorageFileDelete struct{}

func (StorageFileDelete) permission() entities.Permission {
	return entities.PermissionStorageFileDelete
}

type StorageAttach struct{}

func (StorageAttach) permission() entities.Permission { return entities.PermissionStorageAttach }

// StorageGrant binds one operation to an authenticated request. A collection
// grant is checked against each returned row, never against a filter alone.
type StorageGrant[Op StorageOperation] struct {
	_        Op
	actor    AuthenticatedPrincipal
	id, path string
}

func AuthorizeStorage[Op StorageOperation](ctx context.Context, id, path string) (StorageGrant[Op], bool) {
	var op Op
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || !actor.HasPermission(op.permission()) {
		return StorageGrant[Op]{}, false
	}
	switch any(op).(type) {
	case StorageList:
		if id != "" || path != "" {
			return StorageGrant[Op]{}, false
		}
	case StorageFileRead, StorageFilePut, StorageFileDelete:
		if id == "" || path == "" {
			return StorageGrant[Op]{}, false
		}
	default:
		if id == "" || path != "" {
			return StorageGrant[Op]{}, false
		}
	}
	return StorageGrant[Op]{actor: actor, id: id, path: path}, true
}

func (g StorageGrant[Op]) Allows(ctx context.Context, s *entities.Storage, path string) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || actor != g.actor || s == nil || s.ID() == "" || (g.id != "" && s.ID() != g.id) || g.path != path {
		return false
	}
	identity := actor.snapshot.storage
	switch s.Scope() {
	case entities.ScopeUser:
		return !actor.snapshot.teamOnly && authzscope.Allows(authzscope.UserScope(s.OwnerID()), authzscope.UserScope(identity.UserID))
	case entities.ScopeTeam:
		return authzscope.AllowsTeamMembership(s.TeamID(), identity.TeamIDs)
	default:
		return false
	}
}

// A retry may see a newer manifest but must never switch owners or incarnations.
type StorageFileGrant struct {
	actor                 AuthenticatedPrincipal
	id, path, owner, team string
	scope                 entities.ResourceScope
	created               time.Time
	deleted               bool
}

func BindStorageFile[Op interface {
	StorageOperation
	StorageFilePut | StorageFileDelete
}](ctx context.Context, g StorageGrant[Op], s *entities.Storage) (StorageFileGrant, bool) {
	if !g.Allows(ctx, s, g.path) {
		return StorageFileGrant{}, false
	}
	var op Op
	_, deleted := any(op).(StorageFileDelete)
	return StorageFileGrant{g.actor, s.ID(), g.path, s.OwnerID(), s.TeamID(), s.Scope(), s.CreatedAt(), deleted}, true
}
func (g StorageFileGrant) Matches(ctx context.Context, s *entities.Storage, file entities.StorageFile) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == g.actor && s != nil && g.id == s.ID() && g.scope == s.Scope() && g.owner == s.OwnerID() && g.team == s.TeamID() && g.created.Equal(s.CreatedAt()) && g.path == file.Path && g.deleted == file.Deleted
}

func RequireStorage[Op StorageOperation](next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		var op Op
		actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
		if !ok {
			return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
		}
		if !actor.HasPermission(op.permission()) {
			return echo.NewHTTPError(http.StatusForbidden, "Access denied")
		}
		return next(c)
	}
}

// StorageWriteGrant freezes the exact metadata submitted to the CAS, including
// its resource version. A retry must authorize the newly loaded row again.
type StorageWriteGrant struct {
	actor     AuthenticatedPrincipal
	row       entities.Storage
	operation entities.Permission
	path      string
}

func storageWrite(actor AuthenticatedPrincipal, s *entities.Storage, operation entities.Permission, path string) StorageWriteGrant {
	snapshot := *s
	snapshot.SetFiles(s.Files())
	return StorageWriteGrant{actor: actor, row: snapshot, operation: operation, path: path}
}

func BindStorageUpdate[Op interface {
	StorageOperation
	StorageUpdate | StorageDelete
}](ctx context.Context, g StorageGrant[Op], s *entities.Storage) StorageWriteGrant {
	if !g.Allows(ctx, s, "") {
		return StorageWriteGrant{}
	}
	var op Op
	_, deleting := any(op).(StorageDelete)
	if deleting && s.State() != entities.StorageStateDeleting || !deleting && s.State() != entities.StorageStateReady {
		return StorageWriteGrant{}
	}
	return storageWrite(g.actor, s, op.permission(), "")
}

func (g StorageFileGrant) BindManifest(ctx context.Context, s *entities.Storage) StorageWriteGrant {
	if s == nil || s.State() != entities.StorageStateReady {
		return StorageWriteGrant{}
	}
	file, ok := s.File(g.path)
	if !ok || !g.Matches(ctx, s, file) || file.Revision != s.Revision() {
		return StorageWriteGrant{}
	}
	permission := entities.PermissionStorageFilePut
	if g.deleted {
		permission = entities.PermissionStorageFileDelete
	}
	return storageWrite(g.actor, s, permission, g.path)
}

func (g StorageWriteGrant) Matches(ctx context.Context, s *entities.Storage) bool {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor == g.actor && s != nil && reflect.DeepEqual(g.row, *s)
}

// AllowsTransition checks the persisted preimage, so a file permission cannot
// change ownership, edit metadata or replace a different manifest entry.
func (g StorageWriteGrant) AllowsTransition(ctx context.Context, old, next *entities.Storage) bool {
	if !g.Matches(ctx, next) || old == nil || old.State() != entities.StorageStateReady ||
		old.ID() != next.ID() || old.Version() != next.Version() || !old.CreatedAt().Equal(next.CreatedAt()) ||
		old.OwnerID() != next.OwnerID() || old.Scope() != next.Scope() || old.TeamID() != next.TeamID() ||
		old.Kind() != next.Kind() || old.Pool() != next.Pool() || old.Provider() != next.Provider() {
		return false
	}
	before, after := old.Files(), next.Files()
	if g.operation == entities.PermissionStorageUpdate {
		return old.Revision() == next.Revision() && maps.Equal(before, after)
	}
	if old.Name() != next.Name() || old.Description() != next.Description() || old.Size() != next.Size() {
		return false
	}
	switch g.operation {
	case entities.PermissionStorageDelete:
		return old.Revision() == next.Revision() && maps.Equal(before, after)
	case entities.PermissionStorageFilePut, entities.PermissionStorageFileDelete:
		if next.Revision() != old.Revision()+1 || before[g.path].Deleted && !after[g.path].Deleted {
			return false
		}
		delete(before, g.path)
		delete(after, g.path)
		return maps.Equal(before, after)
	}
	return false
}
