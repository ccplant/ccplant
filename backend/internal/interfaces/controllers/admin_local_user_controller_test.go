package controllers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"k8s.io/client-go/kubernetes/fake"
)

func localUserContext(t *testing.T, method, path string, body any, caller *entities.User, names, values []string) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	b, _ := json.Marshal(body)
	e := echo.New()
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	req.Header.Set("X-API-Key", "fixture")
	svc := &MockAuthService{validateAPIKey: func(context.Context, string) (*entities.User, error) { return caller, nil }}
	if err := auth.AuthMiddleware(&config.Config{}, svc)(func(echo.Context) error { return nil })(ctx); err != nil {
		t.Fatal(err)
	}
	ctx.SetParamNames(names...)
	ctx.SetParamValues(values...)
	return ctx, rec
}

func TestAdminLocalUserCreateIssueTokenAndAuthenticate(t *testing.T) {
	kube := fake.NewSimpleClientset()
	users := repositories.NewKubernetesLocalUserRepository(kube, "default")
	tokens := repositories.NewKubernetesAPITokenRepository(kube, "default")
	authSvc := infra.NewSimpleAuthService()
	authSvc.SetLocalUserRepository(users)
	controller := NewAdminLocalUserController(users, tokens, authSvc)
	admin := entities.NewUser("admin", entities.UserTypeAPIKey, "admin")
	_ = admin.SetRoles([]entities.Role{entities.RoleAdmin})
	ctx, rec := localUserContext(t, http.MethodPost, "/admin/users", map[string]any{"username": "alice", "display_name": "Alice"}, admin, nil, nil)
	if err := controller.Create(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var created entities.LocalUser
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == entities.UserID(created.Username) {
		t.Fatal("principal id must be independent from username")
	}
	ctx, rec = localUserContext(t, http.MethodPost, "/admin/users/"+string(created.ID)+"/api-tokens", map[string]any{"name": "initial"}, admin, []string{"id"}, []string{string(created.ID)})
	if err := controller.CreateToken(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var issued createLocalUserTokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.PlaintextToken == "" {
		t.Fatal("missing one-time plaintext token")
	}
	authenticated, err := authSvc.ValidateAPIKey(context.Background(), issued.PlaintextToken)
	if err != nil {
		t.Fatal(err)
	}
	if authenticated.ID() != created.ID || authenticated.Username() != "alice" || !authenticated.HasPermission(entities.PermissionSessionCreate) {
		t.Fatalf("unexpected identity: %s %s", authenticated.ID(), authenticated.Username())
	}
}

func TestAdminLocalUserStatusTransitionAndStaleRestore(t *testing.T) {
	users := repositories.NewKubernetesLocalUserRepository(fake.NewSimpleClientset(), "default")
	controller := NewAdminLocalUserController(users, nil, nil)
	admin := entities.NewUser("admin", entities.UserTypeAdmin, "admin")
	created, err := entities.NewLocalUser("alice", "Alice", "", entities.RoleUser, admin.ID())
	if err != nil {
		t.Fatal(err)
	}
	_ = admin.SetRoles([]entities.Role{entities.RoleAdmin})
	c, _ := localUserContext(t, http.MethodPost, "/admin/users", nil, admin, nil, nil)
	req := c.Request().Context()
	grant, _ := auth.AuthorizeLocalUser(req, created.ID, auth.LocalUserCreate{User: *created})
	if err := users.Create(req, grant); err != nil {
		t.Fatal(err)
	}

	transition := func(from, to string) error {
		ctx, _ := localUserContext(t, http.MethodPut, "/admin/users/"+string(created.ID)+"/status", map[string]string{"from": from, "to": to}, admin, []string{"id"}, []string{string(created.ID)})
		return controller.TransitionStatus(ctx)
	}
	if err := transition("active", "suspended"); err != nil {
		t.Fatal(err)
	}
	if err := transition("suspended", "inactive"); err != nil {
		t.Fatal(err)
	}
	err = transition("suspended", "active")
	var httpErr *echo.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Code != http.StatusConflict {
		t.Fatalf("stale restore error = %v", err)
	}
	got, err := users.LookupForAuthentication(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != entities.UserStatusInactive {
		t.Fatalf("status = %s", got.Status)
	}
}

func TestAdminLocalUserEncryptedTokenBoundary(t *testing.T) {
	store, err := kvstore.NewLibSQLStore(context.Background(), "file://"+filepath.Join(t.TempDir(), "users.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	ring, err := kvstore.NewLocalKeyring("test", map[string]string{"test": base64.StdEncoding.EncodeToString(make([]byte, 32))})
	require.NoError(t, err)
	encrypted, err := kvstore.NewEncryptedStore(store, ring)
	require.NoError(t, err)
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), encrypted)
	users := repositories.NewKubernetesLocalUserRepository(client, "default")
	tokens := repositories.NewKubernetesAPITokenRepository(client, "default")
	c := NewAdminLocalUserController(users, tokens, nil)
	admin := entities.NewUser("issuer", entities.UserTypeRegular, "issuer")
	require.NoError(t, admin.SetRoles([]entities.Role{entities.RoleAdmin}))
	create := func(name string) string {
		ctx, rec := localUserContext(t, http.MethodPost, "/admin/users", map[string]string{"username": name}, admin, nil, nil)
		require.NoError(t, c.Create(ctx))
		var user entities.LocalUser
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &user))
		return string(user.ID)
	}
	id, other := create("fixture"), create("other")
	// UUID delegation authorizes storage access only. A named administrator
	// without the default session permissions may not mint those permissions.
	limited := admin.Clone()
	limited.SetPermissions([]entities.Permission{entities.PermissionAdmin, entities.PermissionLocalUserTokenCreate})
	limited.MarkNamedAPIToken()
	denied, _ := localUserContext(t, http.MethodPost, "/admin/users/"+id+"/api-tokens", map[string]string{"name": "blocked"}, limited, []string{"id"}, []string{id})
	var deniedErr *echo.HTTPError
	require.ErrorAs(t, c.CreateToken(denied), &deniedErr)
	require.Equal(t, http.StatusForbidden, deniedErr.Code)
	rows, err := tokens.ListByOwner(context.Background(), entities.UserID(id))
	require.NoError(t, err)
	require.Empty(t, rows)

	ops := []entities.Permission{entities.PermissionSessionList, entities.PermissionSessionStart, entities.PermissionSessionPoolUse, entities.PermissionProfileRead, entities.PermissionCredentialsUse, entities.PermissionSettingsWrite, entities.PermissionNotificationConfigure}
	limited.SetPermissions(append([]entities.Permission{entities.PermissionAdmin, entities.PermissionLocalUserTokenCreate}, ops...))
	for _, invalid := range []string{"session:terminate", "session:read", "*", "unknown"} {
		req, _ := localUserContext(t, http.MethodPost, "/admin/users/"+id+"/api-tokens", map[string]any{"name": "denied", "permissions": []string{"session:search", invalid}}, limited, []string{"id"}, []string{id})
		require.ErrorAs(t, c.CreateToken(req), &deniedErr)
		require.Equal(t, http.StatusForbidden, deniedErr.Code)
	}
	delegated, _ := localUserContext(t, http.MethodPost, "/admin/users/"+id+"/api-tokens", map[string]any{"name": "delegated", "permissions": ops}, limited, []string{"id"}, []string{id})
	require.NoError(t, c.CreateToken(delegated))
	rows, err = tokens.ListByOwner(context.Background(), entities.UserID(id))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.ElementsMatch(t, ops, rows[0].Permissions())

	ctx, rec := localUserContext(t, http.MethodPost, "/admin/users/"+id+"/api-tokens", map[string]any{"name": "test", "permissions": []string{"local_user:read"}}, admin, []string{"id"}, []string{id})
	require.NoError(t, c.CreateToken(ctx))
	var token createLocalUserTokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &token))
	_, err = tokens.GetByID(ctx.Request().Context(), token.Token.ID)
	require.Error(t, err)
	ctx, rec = localUserContext(t, http.MethodGet, "/admin/users/"+id+"/api-tokens", nil, admin, []string{"id"}, []string{id})
	require.NoError(t, c.ListTokens(ctx))
	require.Contains(t, rec.Body.String(), token.Token.ID)
	for _, owner := range []string{other, id} {
		ctx, _ = localUserContext(t, http.MethodDelete, "/admin/users/"+owner+"/api-tokens/"+token.Token.ID, nil, admin, []string{"id", "tokenId"}, []string{owner, token.Token.ID})
		err = c.DeleteToken(ctx)
		if owner == other {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
	}
}
