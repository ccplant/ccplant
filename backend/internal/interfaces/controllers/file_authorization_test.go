package controllers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestUserFileAuthorizationHTTP(t *testing.T) {
	repo := repositories.NewKubernetesUserFileRepository(fake.NewSimpleClientset(), "ns")
	handler := controllers.NewFileController(repo)
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	e := echo.New()
	e.Use(auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: user}))
	e.GET("/files", handler.ListFiles, auth.RequireUserFile[auth.UserFileList])
	e.GET("/files/:fileId", handler.GetFile, auth.RequireUserFile[auth.UserFileRead])
	e.POST("/files", handler.CreateFile, auth.RequireUserFile[auth.UserFileCreate])
	e.PUT("/files/:fileId", handler.UpdateFile, auth.RequireUserFile[auth.UserFileUpdate])
	e.DELETE("/files/:fileId", handler.DeleteFile, auth.RequireUserFile[auth.UserFileDelete])
	check := func(method, path, body, version string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-API-Key", "test")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("If-Match", version)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code)
		require.NotContains(t, rec.Body.String(), "fixture-content")
		return rec
	}
	body := `{"name":"n","path":"/home/agentapi/a","content":"fixture-content"}`
	legacy := []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate}
	user.SetPermissions(legacy)
	rec := check(http.MethodPost, "/files", body, "", 201)
	var created controllers.FileResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.True(t, created.HasContent)
	path := "/files/" + created.ID
	old := rec.Header().Get("ETag")
	require.NotEmpty(t, old)
	user.MarkNamedAPIToken()
	require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	for _, op := range []struct{ method, path string }{{"POST", "/files"}, {"GET", "/files"}, {"GET", path}, {"PUT", path}, {"DELETE", path}} {
		check(op.method, op.path, body, "", 403)
	}
	user.SetPermissions([]entities.Permission{entities.PermissionUserFileList})
	check("GET", "/files", "", "", 200)
	check("GET", path, "", "", 403)
	user.SetPermissions([]entities.Permission{entities.PermissionUserFileRead})
	check("GET", path, "", "", 200)
	check("GET", "/files", "", "", 403)
	user.SetPermissions([]entities.Permission{entities.PermissionUserFileUpdate})
	updated := check("PUT", path, `{"name":"new"}`, old, 200)
	require.Contains(t, updated.Body.String(), `"has_content":true`)
	check("PUT", path, body, old, 409)
	user.SetPermissions(entities.InheritLegacyUserFilePermissions(legacy, false))
	check("DELETE", path, "", old, 409)
	check("DELETE", path, "", updated.Header().Get("ETag"), 200)
	check("GET", path, "", "", 404)
}
