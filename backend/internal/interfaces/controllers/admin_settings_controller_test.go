package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/runtimeconfig"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	proxyconfig "github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func newAdminSettingsTestController() (*AdminSettingsController, kvstore.Store) {
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	return NewAdminSettingsController(store, "default"), store
}

func TestAdminSettingsControllerAutofillsRuntimeConfig(t *testing.T) {
	t.Setenv("NOTIFICATION_BASE_URL", "https://helm.example")
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	pvcEnabled := true
	cfg := &proxyconfig.Config{
		Auth: proxyconfig.AuthConfig{
			GitHub: &proxyconfig.GitHubAuthConfig{Enabled: true, OAuth: &proxyconfig.GitHubOAuthConfig{ClientID: "helm-client", ClientSecret: "helm-secret", Scope: "read:user"}, UserMapping: proxyconfig.GitHubUserMapping{TeamRoleMapping: map[string]proxyconfig.TeamRoleRule{"example/admins": {Role: "admin", Permissions: []string{"session:access"}}}}},
		},
		KubernetesSession: proxyconfig.KubernetesSessionConfig{Image: "session:helm", CPURequest: "500m", PVCEnabled: &pvcEnabled},
		KVStore:           proxyconfig.KVStoreConfig{Backend: "libsql", DatabaseURL: "libsql://helm", AuthToken: "db-secret"},
		Redis:             proxyconfig.RedisConfig{Addr: "redis:6379"},
	}
	controller := NewAdminSettingsController(store, "default", cfg)
	e := echo.New()
	ctx, recorder := adminSettingsRequest(t, e, http.MethodGet, "/admin/system-settings", "")
	require.NoError(t, controller.Get(ctx))

	var response adminSettingsResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, int64(0), response.Version)
	clientID, ok := getNestedString(response.Sections, "github.oauth.client_id")
	require.True(t, ok)
	require.Equal(t, "helm-client", clientID)
	require.Equal(t, "session:helm", response.Sections["sessions"].(map[string]interface{})["image"])
	require.Equal(t, "https://helm.example", response.Sections["notifications"].(map[string]interface{})["base_url"])
	mapping := response.Sections["authentication"].(map[string]interface{})["team_role_mapping"].(map[string]interface{})
	rule := mapping["example/admins"].(map[string]interface{})
	require.Equal(t, "admin", rule["role"])
	require.Equal(t, []interface{}{"session:access"}, rule["permissions"])
	require.True(t, response.SecretConfigured["github.oauth.client_secret"])
	require.True(t, response.SecretConfigured["storage.database_auth_token"])
	_, hasSessionPersistence := response.Sections["storage"].(map[string]interface{})["session_persistence_backend"]
	require.False(t, hasSessionPersistence)
	_, exposed := getNestedString(response.Sections, "github.oauth.client_secret")
	require.False(t, exposed)
}

func TestAdminSettingsControllerKVValuesOverrideRuntimeDefaults(t *testing.T) {
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	cfg := &proxyconfig.Config{Auth: proxyconfig.AuthConfig{GitHub: &proxyconfig.GitHubAuthConfig{OAuth: &proxyconfig.GitHubOAuthConfig{ClientID: "helm-client", ClientSecret: "helm-secret"}}}}
	controller := NewAdminSettingsController(store, "default", cfg)
	e := echo.New()

	ctx, recorder := adminSettingsRequest(t, e, http.MethodPut, "/admin/system-settings", `{"base_version":0,"sections":{"github":{"oauth":{"client_id":"kv-client"}}}}`)
	require.NoError(t, controller.Put(ctx))
	var saved adminSettingsResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &saved))
	clientID, ok := getNestedString(saved.Sections, "github.oauth.client_id")
	require.True(t, ok)
	require.Equal(t, "kv-client", clientID)
	require.True(t, saved.SecretConfigured["github.oauth.client_secret"])
}

func TestAdminSettingsControllerSavesWithoutApplyingToRuntimeProvider(t *testing.T) {
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	base := &proxyconfig.Config{KubernetesSession: proxyconfig.KubernetesSessionConfig{Image: "helm:image"}}
	provider := runtimeconfig.New(base, store, "default")
	controller := NewAdminSettingsController(store, "default", base).WithRuntimeConfigProvider(provider)
	e := echo.New()

	ctx, recorder := adminSettingsRequest(t, e, http.MethodPut, "/admin/system-settings", `{"base_version":0,"sections":{"sessions":{"image":"kv:image"},"agents":{"auth_mode":"bedrock"}}}`)
	require.NoError(t, controller.Put(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)
	var response map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, false, response["runtime_applied"])
	// The document is persisted to the KV store...
	saved, _, err := readTestSettings(t, controller, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1), saved.Version)
	// ...but runtime application of admin settings is disabled, so the provider
	// keeps reflecting the immutable base config and does not expose admin-set
	// agent defaults. See session 73a1e4 for the rationale.
	require.Equal(t, int64(0), provider.Version())
	require.Equal(t, "helm:image", provider.Current().KubernetesSession.Image)
	require.Empty(t, provider.SessionManager().AgentDefaults().AuthMode)
}

func adminSettingsRequest(t *testing.T, e *echo.Echo, method, target, body string) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	c := e.NewContext(req, recorder)
	user := entities.NewUser("admin", entities.UserTypeRegular, "admin")
	require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	authenticateShareTest(t, c, user)
	return c, recorder
}

func TestAdminSettingsControllerVersionsAndMasksSecrets(t *testing.T) {
	controller, store := newAdminSettingsTestController()
	e := echo.New()

	ctx, recorder := adminSettingsRequest(t, e, http.MethodPut, "/admin/system-settings", `{"base_version":0,"sections":{"github":{"oauth":{"client_id":"client","client_secret":"secret"}},"slack":{"session_ttl":"72h"}}}`)
	require.NoError(t, controller.Put(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)
	var first adminSettingsResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &first))
	require.Equal(t, int64(1), first.Version)
	require.True(t, first.SecretConfigured["github.oauth.client_secret"])
	_, exposed := getNestedString(first.Sections, "github.oauth.client_secret")
	require.False(t, exposed)

	ctx, recorder = adminSettingsRequest(t, e, http.MethodPut, "/admin/system-settings", `{"base_version":1,"sections":{"github":{"oauth":{"client_id":"changed"}},"slack":{"session_ttl":"48h"}}}`)
	require.NoError(t, controller.Put(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)

	oldDoc, _, err := readTestSettings(t, controller, 1)
	require.NoError(t, err)
	require.Equal(t, "client", oldDoc.Sections["github"].(map[string]interface{})["oauth"].(map[string]interface{})["client_id"])
	newDoc, _, err := readTestSettings(t, controller, 2)
	require.NoError(t, err)
	require.Equal(t, "changed", newDoc.Sections["github"].(map[string]interface{})["oauth"].(map[string]interface{})["client_id"])
	secret, ok := getNestedString(newDoc.Sections, "github.oauth.client_secret")
	require.True(t, ok)
	require.Equal(t, "secret", secret)

	records, err := store.List(context.Background(), kvstore.Query{
		Kind:          kvstore.KindSecret,
		Namespace:     "default",
		LabelSelector: "agentapi.proxy/type in (admin-system-settings-head,admin-system-settings-version)",
	})
	require.NoError(t, err)
	require.Len(t, records, 3) // head plus two immutable settings.json snapshots
}

func TestAdminSettingsControllerRejectsStaleVersion(t *testing.T) {
	controller, _ := newAdminSettingsTestController()
	e := echo.New()
	ctx, _ := adminSettingsRequest(t, e, http.MethodPut, "/", `{"base_version":0,"sections":{"github":{}}}`)
	require.NoError(t, controller.Put(ctx))

	ctx, _ = adminSettingsRequest(t, e, http.MethodPut, "/", `{"base_version":0,"sections":{"github":{}}}`)
	err := controller.Put(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusConflict, httpErr.Code)
}

func TestAdminSettingsControllerListsVersionsNewestFirst(t *testing.T) {
	controller, _ := newAdminSettingsTestController()
	e := echo.New()
	for version := 0; version < 2; version++ {
		ctx, _ := adminSettingsRequest(t, e, http.MethodPut, "/", `{"base_version":`+strconv.Itoa(version)+`,"sections":{"workers":{}}}`)
		require.NoError(t, controller.Put(ctx))
	}
	ctx, recorder := adminSettingsRequest(t, e, http.MethodGet, "/admin/system-settings/versions", "")
	require.NoError(t, controller.ListVersions(ctx))
	var response struct {
		Versions []adminSettingsVersion `json:"versions"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Versions, 2)
	require.Equal(t, int64(2), response.Versions[0].Version)
}

func readTestSettings(t *testing.T, c *AdminSettingsController, v int64) (adminSettingsDocument, kvstore.Record, error) {
	t.Helper()
	req, _ := adminSettingsRequest(t, echo.New(), "GET", "/", "")
	ctx := req.Request().Context()
	g, ok := auth.AuthorizeSystemSettings(ctx, entities.PermissionSystemSettingsRead, c.target(v))
	require.True(t, ok)
	return c.loadVersion(ctx, g, v)
}

func TestSystemSettingsBoundary(t *testing.T) {
	c, store := newAdminSettingsTestController()
	req, _ := adminSettingsRequest(t, echo.New(), "PUT", "/", "")
	ctx := req.Request().Context()
	g, ok := auth.AuthorizeSystemSettings(ctx, entities.PermissionSystemSettingsUpdate, c.target(0))
	require.True(t, ok)
	other, _ := adminSettingsRequest(t, echo.New(), "PUT", "/", "")
	for _, invalid := range []context.Context{other.Request().Context(), t.Context(), authzscope.WithoutPrincipal(ctx), authzscope.WithPrincipal(t.Context(), authzscope.Principal{ActorID: "admin", Admin: true})} {
		require.ErrorIs(t, c.commit(invalid, g, adminSettingsDocument{Version: 1}, kvstore.Record{}), kvstore.ErrAccessDenied)
		_, _, err := c.loadCurrent(invalid, g, entities.PermissionSystemSettingsUpdate, 0)
		require.ErrorIs(t, err, kvstore.ErrAccessDenied)
	}
	require.ErrorIs(t, c.commit(ctx, g, adminSettingsDocument{Version: 2}, kvstore.Record{}), kvstore.ErrAccessDenied)
	_, _, err := c.loadVersion(ctx, g, 1)
	require.ErrorIs(t, err, kvstore.ErrAccessDenied)
	_, err = c.listVersions(ctx, g)
	require.ErrorIs(t, err, kvstore.ErrAccessDenied)
	_, err = store.Get(ctx, kvstore.KindSecret, "default", adminSettingsHeadKey)
	require.ErrorIs(t, err, kvstore.ErrNotFound)
}

func TestSystemSettingsNamedAdmin(t *testing.T) {
	c, _ := newAdminSettingsTestController()
	for _, admin := range []bool{false, true} {
		for _, explicit := range []bool{false, true} {
			user := entities.NewUser("named", entities.UserTypeRegular, "named")
			user.MarkNamedAPIToken()
			user.SetPermissions(nil)
			if admin {
				require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
			}
			if explicit {
				user.SetPermissions(entities.SystemSettingsPermissions())
			}
			req := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
			authenticateShareTest(t, req, user)
			for _, op := range entities.SystemSettingsPermissions() {
				_, ok := auth.AuthorizeSystemSettings(req.Request().Context(), op, c.target(0))
				require.Equal(t, admin && explicit, ok)
			}
		}
	}
}

func TestSystemSettingsEncryptedCAS(t *testing.T) {
	ctx := t.Context()
	raw, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "system.db"), "")
	require.NoError(t, err)
	ring, err := kvstore.NewLocalKeyring("test", map[string]string{"test": base64.StdEncoding.EncodeToString(make([]byte, 32))})
	require.NoError(t, err)
	store, err := kvstore.NewEncryptedStore(raw, ring)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	c := NewAdminSettingsController(store, "default")
	e := echo.New()
	put := func(base int) error {
		req, _ := adminSettingsRequest(t, e, "PUT", "/", `{"base_version":`+strconv.Itoa(base)+`,"sections":{"fixture":true}}`)
		return c.Put(req)
	}
	require.NoError(t, put(0))
	require.NoError(t, put(1))
	var conflict *echo.HTTPError
	require.ErrorAs(t, put(1), &conflict)
	require.Equal(t, 409, conflict.Code)
	doc, record, err := readTestSettings(t, c, 2)
	require.NoError(t, err)
	require.Equal(t, int64(2), doc.Version)
	record.Labels["agentapi.proxy/scope"] = "user"
	_, err = decodeDocument(record)
	require.ErrorIs(t, err, kvstore.ErrAccessDenied)
}
