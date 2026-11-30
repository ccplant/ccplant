package controllers

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type storageControllerRepo struct{ created *entities.Storage }

func (r *storageControllerRepo) Create(_ context.Context, storage *entities.Storage) error {
	r.created = storage
	return nil
}
func (r *storageControllerRepo) GetByID(context.Context, string) (*entities.Storage, error) {
	return nil, entities.ErrStorageNotFound{}
}
func (r *storageControllerRepo) List(context.Context, portrepos.StorageFilter) ([]*entities.Storage, error) {
	return nil, nil
}
func (r *storageControllerRepo) Update(context.Context, *entities.Storage) error { return nil }
func (r *storageControllerRepo) Delete(context.Context, string) error            { return nil }

type storageControllerObjects struct{}

func (storageControllerObjects) Put(context.Context, string, string, []byte) error { return nil }
func (storageControllerObjects) Get(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func TestCreateStorageDefaultsScopeToUser(t *testing.T) {
	e := echo.New()
	repo := &storageControllerRepo{}
	controller := NewStorageController(repo, storageControllerObjects{})
	req := httptest.NewRequest(http.MethodPost, "/storages", bytes.NewBufferString(`{"name":"shared","kind":"object_snapshot"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("internal_user", entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice"))

	require.NoError(t, controller.Create(ctx))
	require.Equal(t, http.StatusCreated, rec.Code)
	require.NotNil(t, repo.created)
	require.Equal(t, entities.ScopeUser, repo.created.Scope())
	require.Equal(t, "alice", repo.created.OwnerID())
}

type storageStateRepo struct {
	storage   *entities.Storage
	updates   []entities.StorageState
	deleted   bool
	deleteErr error
}

func (r *storageStateRepo) Create(context.Context, *entities.Storage) error { return nil }
func (r *storageStateRepo) GetByID(context.Context, string) (*entities.Storage, error) {
	if r.deleted {
		return nil, entities.ErrStorageNotFound{ID: "storage-1"}
	}
	return r.storage, nil
}
func (r *storageStateRepo) List(context.Context, portrepos.StorageFilter) ([]*entities.Storage, error) {
	return nil, nil
}
func (r *storageStateRepo) Update(_ context.Context, storage *entities.Storage) error {
	r.updates = append(r.updates, storage.State())
	r.storage = storage
	return nil
}
func (r *storageStateRepo) Delete(context.Context, string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}
	r.deleted = true
	return nil
}

func storageStateContext(t *testing.T, method, path string) echo.Context {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(method, path, nil)
	ctx := e.NewContext(req, httptest.NewRecorder())
	ctx.SetPath("/storages/:id")
	ctx.SetParamNames("id")
	ctx.SetParamValues("storage-1")
	ctx.Set("internal_user", entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice"))
	return ctx
}

func TestDeleteStoragePersistsDeletingBeforeRemoval(t *testing.T) {
	storage := entities.NewStorage("storage-1", "shared", "", "alice", entities.ScopeUser, "", entities.StorageKindObjectSnapshot, "", "snapshots", "")
	repo := &storageStateRepo{storage: storage}
	controller := NewStorageController(repo, storageControllerObjects{})

	require.NoError(t, controller.Delete(storageStateContext(t, http.MethodDelete, "/storages/storage-1")))
	require.Equal(t, []entities.StorageState{entities.StorageStateDeleting}, repo.updates)
	require.True(t, repo.deleted)
}

func TestCommitFileRejectsStorageAfterDeletingStarts(t *testing.T) {
	storage := entities.NewStorage("storage-1", "shared", "", "alice", entities.ScopeUser, "", entities.StorageKindObjectSnapshot, "", "snapshots", "")
	storage.SetState(entities.StorageStateDeleting)
	repo := &storageStateRepo{storage: storage}
	controller := NewStorageController(repo, storageControllerObjects{})

	_, err := controller.commitFile(storageStateContext(t, http.MethodPut, "/storages/storage-1/files/a"), "storage-1", entities.StorageFile{Path: "a"})
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusConflict, httpErr.Code)
	require.Empty(t, repo.updates)
}

func TestDeleteStorageRetriesRemovalWithoutRepublishingReady(t *testing.T) {
	storage := entities.NewStorage("storage-1", "shared", "", "alice", entities.ScopeUser, "", entities.StorageKindObjectSnapshot, "", "snapshots", "")
	repo := &storageStateRepo{storage: storage, deleteErr: errors.New("temporary delete failure")}
	controller := NewStorageController(repo, storageControllerObjects{})

	require.Error(t, controller.Delete(storageStateContext(t, http.MethodDelete, "/storages/storage-1")))
	require.Equal(t, entities.StorageStateDeleting, storage.State())
	repo.deleteErr = nil
	require.NoError(t, controller.Delete(storageStateContext(t, http.MethodDelete, "/storages/storage-1")))
	require.Equal(t, []entities.StorageState{entities.StorageStateDeleting}, repo.updates)
	require.True(t, repo.deleted)
}
