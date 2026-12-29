package controllers

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// FileController handles user-managed file endpoints.
type FileController struct {
	repo portrepos.UserFileRepository
}

// NewFileController creates a new FileController.
func NewFileController(repo portrepos.UserFileRepository) *FileController {
	return &FileController{repo: repo}
}

// GetName returns the controller name for logging.
func (c *FileController) GetName() string { return "FileController" }

// CreateFileRequest is the request body for creating or updating a file.
type CreateFileRequest struct {
	Source      *entities.SecretKeyRef `json:"source,omitempty"`
	Name        string                 `json:"name"`
	Path        string                 `json:"path"`
	Content     string                 `json:"content"`
	Permissions string                 `json:"permissions"`
}

// UpdateFileRequest is the request body for updating an existing file.
type UpdateFileRequest struct {
	Source      *entities.SecretKeyRef `json:"source,omitempty"`
	Name        *string                `json:"name"`
	Path        *string                `json:"path"`
	Content     *string                `json:"content"`
	Permissions *string                `json:"permissions"`
}

// FileResponse is the response body for a single file.
type FileResponse struct {
	Source      *entities.SecretKeyRef `json:"source,omitempty"`
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Path        string                 `json:"path"`
	HasContent  bool                   `json:"has_content"`
	Permissions string                 `json:"permissions"`
	CreatedAt   string                 `json:"created_at"`
	UpdatedAt   string                 `json:"updated_at"`
}

// ListFilesResponse is the response body for listing files.
type ListFilesResponse struct {
	Files []FileResponse `json:"files"`
}

func fileGrant[Op auth.UserFileOperation](ctx echo.Context, id string) (string, auth.UserFileGrant[Op], error) {
	request := ctx.Request().Context()
	actor, ok := auth.AuthenticatedPrincipalFromContext(request)
	if !ok {
		return "", auth.UserFileGrant[Op]{}, echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}
	owner := actor.StorageIdentity().UserID
	grant, ok := auth.AuthorizeUserFile[Op](request, owner, id)
	if !ok {
		return "", grant, echo.NewHTTPError(http.StatusForbidden, "File access denied")
	}
	return owner, grant, nil
}

func userFileError(err error) error {
	switch {
	case errors.Is(err, portrepos.ErrUserFileDenied):
		return echo.NewHTTPError(http.StatusForbidden, "File access denied")
	case errors.Is(err, portrepos.ErrUserFileNotFound):
		return echo.NewHTTPError(http.StatusNotFound, "File not found")
	case errors.Is(err, portrepos.ErrUserFileConflict):
		return echo.NewHTTPError(http.StatusConflict, "File collection changed")
	case errors.Is(err, entities.ErrUserFilePathRequired), errors.Is(err, entities.ErrUserFilePermissions):
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid file path or permissions")
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, "File operation failed").SetInternal(err)
	}
}

func (c *FileController) CreateFile(ctx echo.Context) error {
	id := uuid.NewString()
	owner, grant, err := fileGrant[auth.UserFileCreate](ctx, id)
	if err != nil {
		return err
	}
	var req CreateFileRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}
	file := entities.NewUserFile(id, req.Name, req.Path, req.Content, req.Permissions)
	if req.Source != nil && req.Content != "" {
		return echo.ErrBadRequest
	}
	file.Source = req.Source
	version, err := c.repo.Create(ctx.Request().Context(), owner, file, grant)
	if err != nil {
		return userFileError(err)
	}
	ctx.Response().Header().Set("ETag", version)
	return ctx.JSON(http.StatusCreated, toFileResponse(file))
}

func (c *FileController) ListFiles(ctx echo.Context) error {
	owner, grant, err := fileGrant[auth.UserFileList](ctx, "")
	if err != nil {
		return err
	}
	files, err := c.repo.List(ctx.Request().Context(), owner, grant)
	if err != nil {
		return userFileError(err)
	}
	resp := ListFilesResponse{Files: make([]FileResponse, 0, len(files))}
	for _, file := range files {
		resp.Files = append(resp.Files, toFileResponse(file))
	}
	return ctx.JSON(http.StatusOK, resp)
}

func (c *FileController) GetFile(ctx echo.Context) error {
	id := ctx.Param("fileId")
	owner, grant, err := fileGrant[auth.UserFileRead](ctx, id)
	if err != nil {
		return err
	}
	file, version, err := c.repo.FindByID(ctx.Request().Context(), owner, id, grant)
	if err != nil {
		return userFileError(err)
	}
	ctx.Response().Header().Set("ETag", version)
	return ctx.JSON(http.StatusOK, toFileResponse(file))
}

func (c *FileController) UpdateFile(ctx echo.Context) error {
	id := ctx.Param("fileId")
	owner, grant, err := fileGrant[auth.UserFileUpdate](ctx, id)
	if err != nil {
		return err
	}
	var req UpdateFileRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}
	if req.Source != nil && req.Content != nil {
		return echo.ErrBadRequest
	}
	file, version, err := c.repo.Update(ctx.Request().Context(), owner, id, ctx.Request().Header.Get("If-Match"), grant, entities.UserFilePatch{Name: req.Name, Path: req.Path, Content: req.Content, Permissions: req.Permissions, Source: req.Source})
	if err != nil {
		return userFileError(err)
	}
	ctx.Response().Header().Set("ETag", version)
	return ctx.JSON(http.StatusOK, toFileResponse(file))
}

func (c *FileController) DeleteFile(ctx echo.Context) error {
	id := ctx.Param("fileId")
	owner, grant, err := fileGrant[auth.UserFileDelete](ctx, id)
	if err != nil {
		return err
	}
	if err := c.repo.Delete(ctx.Request().Context(), owner, id, ctx.Request().Header.Get("If-Match"), grant); err != nil {
		return userFileError(err)
	}
	return ctx.JSON(http.StatusOK, map[string]bool{"success": true})
}

// toFileResponse converts a UserFile entity to a FileResponse.
func toFileResponse(f *entities.UserFile) FileResponse {
	return FileResponse{Source: f.Source,
		ID:          f.ID(),
		Name:        f.Name(),
		Path:        f.Path(),
		HasContent:  f.HasContent(),
		Permissions: f.Permissions(),
		CreatedAt:   f.CreatedAt().Format("2006-01-02T15:04:05Z07:00"),
		UpdatedAt:   f.UpdatedAt().Format("2006-01-02T15:04:05Z07:00"),
	}
}
