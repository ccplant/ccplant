package controllers_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCredentialAuthorizationHTTP(t *testing.T) {
	repo := repositories.NewKubernetesCredentialsRepository(fake.NewSimpleClientset(), "test")
	handler := controllers.NewCredentialsController(repo)
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetResolvedTeamIDs([]string{"team"})
	e := echo.New()
	e.Use(auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: user}))
	e.GET("/credentials/:name", handler.GetCredentials, auth.RequireCredentialPermission(entities.PermissionCredentialsRead))
	e.PUT("/credentials/:name", handler.UploadCredentials, auth.RequireCredentialPermission(entities.PermissionCredentialsWrite))
	e.DELETE("/credentials/:name", handler.DeleteCredentials, auth.RequireCredentialPermission(entities.PermissionCredentialsDelete))
	check := func(method, name string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, "/credentials/"+name, strings.NewReader(`{"marker":"fixture-content"}`))
		req.Header.Set("X-API-Key", "test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code)
		require.NotContains(t, rec.Body.String(), "fixture-content")
	}
	legacy := []entities.Permission{entities.PermissionSessionCreate, entities.PermissionSessionRead}
	user.SetPermissions(legacy)
	check(http.MethodPut, "alice", 200)
	check(http.MethodPut, "team", 200)
	check(http.MethodPut, "other", 403)
	user.MarkNamedAPIToken()
	check(http.MethodGet, "alice", 403)
	check(http.MethodPut, "alice", 403)
	check(http.MethodDelete, "team", 403)
	user.SetPermissions(entities.InheritLegacyCredentialPermissions(legacy, false))
	check(http.MethodGet, "alice", 200)
	check(http.MethodGet, "team", 200)
	user.SetResolvedTeamIDs(nil)
	check(http.MethodGet, "team", 403)
	check(http.MethodDelete, "team", 403)
	require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	user.SetPermissions([]entities.Permission{entities.PermissionCredentialsRead})
	check(http.MethodGet, "team", 200)
	check(http.MethodDelete, "team", 403)
	user.SetPermissions([]entities.Permission{entities.PermissionCredentialsDelete})
	check(http.MethodDelete, "team", 200)
}

func TestCredentialManagerGrant(t *testing.T) {
	hash := sha256.Sum256([]byte("fixture"))
	manager := &sessionrunner.Manager{ID: "manager", ConnectionTokenHash: hex.EncodeToString(hash[:])}
	route := &portrepos.SessionRoute{ManagerID: "manager", UserID: "alice", SessionID: "public", RemoteSessionID: "local"}
	for _, id := range []string{"local", "public"} {
		ctx, ok := auth.CredentialManagerContext(context.Background(), manager, route, id, "fixture")
		require.True(t, ok)
		require.True(t, auth.CredentialGranted(ctx, "alice", entities.PermissionCredentialsWrite))
		require.False(t, auth.CredentialGranted(ctx, "bob", entities.PermissionCredentialsWrite))
		require.False(t, auth.CredentialGranted(ctx, "alice", entities.PermissionCredentialsUse))
	}
	_, ok := auth.CredentialManagerContext(context.Background(), manager, route, "other", "fixture")
	require.False(t, ok)
	_, ok = auth.CredentialManagerContext(context.Background(), manager, route, "local", "invalid")
	require.False(t, ok)
	route.ManagerID = "other"
	_, ok = auth.CredentialManagerContext(context.Background(), manager, route, "local", "fixture")
	require.False(t, ok)
}
