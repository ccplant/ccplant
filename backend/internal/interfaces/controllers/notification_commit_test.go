package controllers_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/notification"
	"k8s.io/client-go/kubernetes/fake"
)

func TestNotificationCommit(t *testing.T) {
	system := context.Background()
	db, err := kvstore.NewLibSQLStore(system, "file://"+filepath.Join(t.TempDir(), "notifications.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	store := services.NewKubernetesSubscriptionSecretSyncer(kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), db), "test", nil, "")
	svc, err := notification.NewService(t.TempDir())
	require.NoError(t, err)
	svc.SetStore(store)
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetPermissions(entities.NotificationPermissions())
	ec := echo.New().NewContext(httptest.NewRequest("POST", "/notifications/history/id/read", nil), httptest.NewRecorder())
	ec.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: user})(func(echo.Context) error { return nil })(ec))
	ctx := ec.Request().Context()
	_, err = store.History(ctx, "alice", func([]notification.NotificationHistory) ([]notification.NotificationHistory, error) {
		return []notification.NotificationHistory{{ID: "id", UserID: "alice", Delivered: true}}, nil
	})
	require.NoError(t, err)
	g, ok := auth.AuthorizeNotification[auth.NotificationMarkRead](ctx, "alice", "id")
	require.True(t, ok)
	require.Error(t, svc.MarkRead(ctx, g, "bob", "id"))
	require.Error(t, svc.MarkRead(ctx, g, "alice", "other"))
	require.NoError(t, svc.MarkRead(ctx, g, "alice", "id"))
	rows, err := store.History(ctx, "alice", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].Clicked)
	write := func([]notification.Subscription) ([]notification.Subscription, error) {
		return []notification.Subscription{{UserID: "alice", ID: "new", Active: true}}, nil
	}
	_, _, err = store.Subscriptions(ctx, "alice", write)
	require.NoError(t, err)
	_, _, err = store.Subscriptions(ctx, "alice", func([]notification.Subscription) ([]notification.Subscription, error) {
		_, _, inner := store.Subscriptions(ctx, "alice", write)
		require.NoError(t, inner)
		return nil, nil
	})
	require.Error(t, err, "stale write after concurrent replacement")
}

func TestNotificationRoutePointRead(t *testing.T) {
	system := context.Background()
	db, err := kvstore.NewLibSQLStore(system, "file://"+filepath.Join(t.TempDir(), "routes.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	routes := repositories.NewKubernetesSessionRouteRepository(kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), db), "test")
	require.NoError(t, routes.Save(system, &portrepos.SessionRoute{SessionID: "id", UserID: "alice", Scope: "user", Generation: 2, RuntimeTokenHash: "test", AuthorizedSecretIDs: []string{"test"}}))
	user := entities.NewUser("bob", entities.UserTypeRegular, "bob")
	require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	user.SetPermissions([]entities.Permission{entities.PermissionNotificationSend})
	ec := echo.New().NewContext(httptest.NewRequest("POST", "/notifications/send", nil), httptest.NewRecorder())
	ec.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxDomainAuthService{user: user})(func(echo.Context) error { return nil })(ec))
	ctx := ec.Request().Context()
	g, ok := auth.AuthorizeNotificationRoute(ctx, "id")
	require.True(t, ok)
	got, err := routes.NotificationRecipient(ctx, "id", g)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "alice", got.UserID)
	require.Equal(t, int64(2), got.Generation)
	require.Empty(t, got.RuntimeTokenHash)
	require.Empty(t, got.AuthorizedSecretIDs)
	got, err = routes.NotificationRecipient(ctx, "id", auth.NotificationRouteGrant{})
	require.NoError(t, err)
	require.Nil(t, got)
}
