package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type MemoryController struct {
	Repo *repositories.MemoryRepository
}

type saveMemoryRequest struct {
	Scope   string            `json:"scope"`
	TeamID  string            `json:"team_id"`
	Title   string            `json:"title"`
	Content string            `json:"content"`
	Tags    map[string]string `json:"tags"`
}

func memoryBody(c echo.Context, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, 512<<10))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func memoryError(err error) error {
	switch {
	case errors.Is(err, kvstore.ErrNotFound), errors.Is(err, kvstore.ErrAccessDenied):
		return echo.ErrNotFound
	case errors.Is(err, kvstore.ErrConflict):
		return echo.ErrConflict
	default:
		return echo.ErrServiceUnavailable
	}
}

func memoryTarget(c echo.Context) auth.MemoryTarget {
	t := auth.MemoryTarget{Scope: c.QueryParam("scope"), TeamID: c.QueryParam("team_id"), ID: c.Param("memoryId")}
	if t.Scope == "" {
		t.Scope = "user"
	}
	return t
}

func memoryResponse(c echo.Context, status int, row repositories.MemoryVersion) error {
	c.Response().Header().Set("ETag", `"`+row.Revision+`"`)
	c.Response().Header().Set("Cache-Control", "private, no-store")
	return c.JSON(status, row)
}

func (m MemoryController) Save(c echo.Context) error {
	var req saveMemoryRequest
	if !memoryBody(c, &req) || strings.TrimSpace(req.Title) == "" {
		return echo.ErrBadRequest
	}
	t := memoryTarget(c)
	if c.QueryParam("scope") != "" || t.TeamID != "" {
		return echo.ErrBadRequest
	}
	if req.Scope != "" {
		t.Scope = req.Scope
	}
	t.TeamID = req.TeamID
	t.ID = uuid.NewString()
	ctx := c.Request().Context()
	g, ok := auth.AuthorizeMemory(ctx, entities.PermissionMemorySave, t)
	if !ok {
		return echo.ErrForbidden
	}
	saved, err := m.Repo.Save(ctx, g, t, entities.Memory{ID: t.ID, Scope: t.Scope, OwnerID: g.Owner(), TeamID: t.TeamID, Title: req.Title, Content: req.Content, Tags: req.Tags})
	if err != nil {
		return memoryError(err)
	}
	return memoryResponse(c, http.StatusCreated, saved)
}

func (m MemoryController) Search(c echo.Context) error {
	ctx := c.Request().Context()
	t := memoryTarget(c)
	t.Query = c.QueryParam("q")
	g, ok := auth.AuthorizeMemory(ctx, entities.PermissionMemorySearch, t)
	if !ok {
		return echo.ErrForbidden
	}
	rows, err := m.Repo.Search(ctx, g, t)
	if err != nil {
		return memoryError(err)
	}
	c.Response().Header().Set("Cache-Control", "private, no-store")
	return c.JSON(http.StatusOK, map[string]any{"memories": rows, "total": len(rows)})
}

func (m MemoryController) Read(c echo.Context) error {
	ctx := c.Request().Context()
	t := memoryTarget(c)
	g, ok := auth.AuthorizeMemory(ctx, entities.PermissionMemoryRead, t)
	if !ok {
		return echo.ErrForbidden
	}
	row, err := m.Repo.Read(ctx, g, t)
	if err != nil {
		return memoryError(err)
	}
	return memoryResponse(c, http.StatusOK, row)
}

func (m MemoryController) Change(c echo.Context) error {
	t := memoryTarget(c)
	ctx := c.Request().Context()
	op := entities.PermissionMemoryUpdate
	if c.Request().Method == http.MethodDelete {
		op = entities.PermissionMemoryDelete
	}
	match := c.Request().Header.Get("If-Match")
	if len(match) < 3 || match[0] != '"' || match[len(match)-1] != '"' {
		return echo.NewHTTPError(http.StatusPreconditionRequired, "A quoted revision is required in If-Match")
	}
	t.Revision = match[1 : len(match)-1]
	g, ok := auth.AuthorizeMemory(ctx, op, t)
	if !ok {
		return echo.ErrForbidden
	}
	var err error
	if op == entities.PermissionMemoryDelete {
		err = m.Repo.Delete(ctx, g, t)
	} else {
		var patch repositories.MemoryUpdate
		if !memoryBody(c, &patch) || (patch.Title == nil && patch.Content == nil && patch.Tags == nil) || (patch.Title != nil && strings.TrimSpace(*patch.Title) == "") {
			return echo.ErrBadRequest
		}
		err = m.Repo.Update(ctx, g, t, patch)
	}
	if err != nil {
		return memoryError(err)
	}
	return c.NoContent(http.StatusNoContent)
}
