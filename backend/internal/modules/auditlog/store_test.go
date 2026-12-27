package auditlog

import (
	"context"
	"encoding/base64"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAppendReturnsKVConflict(t *testing.T) {
	store := NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "audit")
	event := Event{ID: uuid.NewString(), Scope: "system", Kind: "api", RecordedAt: time.Now(), API: &APIRequest{}}
	require.NoError(t, writeFixture(store, t.Context(), event))
	require.ErrorIs(t, writeFixture(store, t.Context(), event), kvstore.ErrConflict)
}

func TestAuditPageOmitsBashArgsUntilDetail(t *testing.T) {
	ctx := adminRequest(t, append(entities.AuditPermissions(), entities.PermissionAdmin)...)
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "audit.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = backend.Close() })
	store := NewStore(backend, "audit")
	id, session := uuid.NewString(), uuid.NewString()
	args := []string{"bash", "-c", "echo audit-test"}
	require.NoError(t, writeFixture(store, ctx, Event{
		ActorID: "fixture", Scope: "user", Owner: "fixture", RecordedAt: time.Now(), ID: id, Kind: "executor", SessionID: session,
		Executor: &executorproxy.AuditEvent{ID: id, Directory: "/workspace", Args: args},
	}))
	g, err := authorize(ctx, store, page{"", 25})
	require.NoError(t, err)
	events, _, err := store.listPage(ctx, g)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "/workspace", events[0].Executor.Directory)
	require.Empty(t, events[0].Executor.Args)

	detail, err := authorize(ctx, store, executorDetail{session, id})
	require.NoError(t, err)
	event, err := store.getExecutor(ctx, detail)
	require.NoError(t, err)
	require.Equal(t, args, event.Executor.Args)
}

type fixtureAuth struct {
	services.AuthService
	user *entities.User
}

func (a fixtureAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}
func adminRequest(t *testing.T, perms ...entities.Permission) context.Context {
	t.Helper()
	u := entities.NewUser("fixture", entities.UserTypeRegular, "fixture")
	u.SetPermissions(perms)
	u.MarkNamedAPIToken()
	c := echo.New().NewContext(httptest.NewRequest("GET", "/admin/audit-events", nil), httptest.NewRecorder())
	c.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, fixtureAuth{user: u})(func(echo.Context) error { return nil })(c))
	return c.Request().Context()
}

func TestAuditTenantReplayAndRetention(t *testing.T) {
	db, err := kvstore.NewLibSQLStore(t.Context(), "file://"+filepath.Join(t.TempDir(), "audit.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ring, err := kvstore.NewLocalKeyring("test", map[string]string{"test": base64.StdEncoding.EncodeToString(make([]byte, 32))})
	require.NoError(t, err)
	backend, err := kvstore.NewEncryptedStore(db, ring)
	require.NoError(t, err)
	a, b := NewStore(backend, "first"), NewStore(backend, "second")
	now := time.Now().UTC()
	id := uuid.NewString()
	old := Event{Scope: "team", Owner: "first", ID: id, Kind: "api", RecordedAt: now.Add(-48 * time.Hour), ActorID: "fixture", API: &APIRequest{IP: "192.0.2.2"}}
	for _, s := range []*Store{a, b} {
		require.NoError(t, writeFixture(s, t.Context(), old))
	}
	for _, ctx := range []context.Context{t.Context(), adminRequest(t, entities.PermissionAdmin), adminRequest(t, entities.PermissionAuditRead)} {
		_, err := authorize(ctx, a, apiDetail{id})
		require.Error(t, err)
	}
	reader := adminRequest(t, entities.PermissionAdmin, entities.PermissionAuditRead)
	g, err := authorize(reader, a, apiDetail{id})
	require.NoError(t, err)
	e, err := a.get(reader, g)
	require.NoError(t, err)
	require.Empty(t, e.API.IP)
	require.Empty(t, e.Owner)
	require.Empty(t, e.ActorID)
	_, err = b.get(reader, g)
	require.Error(t, err)
	_, err = a.get(adminRequest(t, entities.PermissionAdmin, entities.PermissionAuditRead), g)
	require.Error(t, err)
	_, err = authorize(reader, a, retentionUpdate{})
	require.Error(t, err)
	ctx := adminRequest(t, entities.PermissionAdmin, entities.PermissionAuditRetentionUpdate)
	write, err := authorize(ctx, a, retentionUpdate{Retention{1, "0"}})
	require.NoError(t, err)
	saved, err := a.savePolicy(ctx, write)
	require.NoError(t, err)
	_, err = a.savePolicy(ctx, write)
	require.ErrorIs(t, err, kvstore.ErrConflict)
	rec, err := backend.Get(ctx, kvstore.KindSecret, a.namespace, keyPrefix+id)
	require.NoError(t, err)
	stale := expiration{a, saved, rec.Key, rec.Version, now.Add(-24 * time.Hour)}
	disable, err := authorize(ctx, a, retentionUpdate{Retention{0, saved.Version}})
	require.NoError(t, err)
	disabled, err := a.savePolicy(ctx, disable)
	require.NoError(t, err)
	require.ErrorIs(t, a.expire(ctx, stale), kvstore.ErrConflict)
	require.NoError(t, a.sweep(ctx, now))
	_, err = a.get(reader, g)
	require.NoError(t, err)
	enable, err := authorize(ctx, a, retentionUpdate{Retention{1, disabled.Version}})
	require.NoError(t, err)
	_, err = a.savePolicy(ctx, enable)
	require.NoError(t, err)
	require.NoError(t, a.sweep(ctx, now))
	_, err = a.get(reader, g)
	require.ErrorIs(t, err, kvstore.ErrNotFound)
	other, err := authorize(reader, b, apiDetail{id})
	require.NoError(t, err)
	_, err = b.get(reader, other)
	require.NoError(t, err)
}

func writeFixture(s *Store, ctx context.Context, event Event) error {
	req := httptest.NewRequest("GET", "/fixture", nil)
	return s.appendEvent(ctx, req, appendGrant{req, s, event, func() bool { return true }})
}
func TestAuditRejectsMissingOwnerAndForgedAppend(t *testing.T) {
	s := NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "tenant")
	e := Event{ID: uuid.NewString(), Kind: "api", RecordedAt: time.Now(), API: &APIRequest{}}
	for _, scope := range []string{"", "unknown", "user", "team"} {
		e.Scope = scope
		require.ErrorIs(t, writeFixture(s, t.Context(), e), kvstore.ErrAccessDenied)
	}
	e.Scope = "system"
	req := httptest.NewRequest("GET", "/fixture", nil)
	g := appendGrant{req, s, e, func() bool { return true }}
	require.ErrorIs(t, s.appendEvent(t.Context(), req.Clone(t.Context()), g), kvstore.ErrAccessDenied)
	require.NoError(t, s.appendEvent(t.Context(), req, g))
	r, err := s.kv.Get(t.Context(), kvstore.KindSecret, s.namespace, keyPrefix+e.ID)
	require.NoError(t, err)
	r.Namespace = "other"
	_, err = s.decode(r)
	require.ErrorIs(t, err, kvstore.ErrNotFound)
	r.Namespace = s.namespace
	r.Labels[scopeLabel] = "user"
	_, err = s.decode(r)
	require.ErrorIs(t, err, kvstore.ErrNotFound)
}

func TestAuditMixedServiceAndAdminDenied(t *testing.T) {
	w := serviceauth.NewWorkers("control", "slack")
	s := NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "tenant")
	ctx := adminRequest(t, entities.PermissionAdmin, entities.PermissionAuditList)
	g, err := authorize(ctx, s, page{"", 25})
	require.NoError(t, err)
	for token, middleware := range map[string]echo.MiddlewareFunc{"control": w.Control, "slack": w.Slack} {
		req := httptest.NewRequestWithContext(ctx, "GET", "/admin/audit-events", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		called := false
		require.NoError(t, middleware(func(c echo.Context) error {
			called = true
			mixed := c.Request().Context()
			_, err := authorize(mixed, s, page{"", 25})
			require.ErrorIs(t, err, echo.ErrForbidden)
			_, _, err = s.listPage(mixed, g)
			require.ErrorIs(t, err, kvstore.ErrAccessDenied)
			return nil
		})(c))
		require.True(t, called)
	}
}
