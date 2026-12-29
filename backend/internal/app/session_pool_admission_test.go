package app

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

type poolFixtureAuth struct {
	auditAuth
	user *entities.User
}

func (f poolFixtureAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return f.user, nil
}

func poolFixture(t *testing.T, s *Server, id string) (context.Context, core.AuthorizedRoute) {
	t.Helper()
	if s.sessionRunnerStore == nil {
		s.sessionRunnerStore = infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	}
	req := httptest.NewRequest("POST", "/start", nil)
	req.Header.Set("X-API-Key", "test")
	c := echo.New().NewContext(req, httptest.NewRecorder())
	u := entities.NewUser(entities.UserID(id), entities.UserTypeRegular, id)
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, poolFixtureAuth{user: u})(func(echo.Context) error { return nil })(c))
	ctx := c.Request().Context()
	store := s.sessionRunnerStore
	if _, err := store.GetLogicalPool(ctx, "pool"); errors.Is(err, core.ErrNotFound) {
		require.NoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "pool", Enabled: true}))
		require.NoError(t, store.CreateBinding(ctx, &core.Binding{Pool: "pool", SubjectType: core.SubjectUser, SubjectID: id, Enabled: true, Role: core.BindingRoleUse}))
		require.NoError(t, store.CreateManager(ctx, &core.Manager{ID: "test-manager", Scope: core.ManagerScopeSystem, Enabled: true, LastHeartbeatAt: time.Now(), Capabilities: []string{core.CapabilityRunnerClaimV1, core.CapabilityDirectRuntimeV1}}))
		require.NoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "pool", ManagerID: "test-manager", Enabled: true}))
	}
	route, err := s.resolveSessionRoute(ctx, core.Subject{Type: core.SubjectUser, ID: id}, core.RouteRequest{RequestedPool: "pool"})
	require.NoError(t, err)
	require.NotNil(t, route)
	return ctx, route
}

func createTestPoolSession(t *testing.T, s *Server, sessionID string, req entities.StartRequest, id string, teams []string) (entities.Session, error) {
	t.Helper()
	ctx, route := poolFixture(t, s, id)
	return s.createPoolSession(ctx, route, sessionID, req, id, teams)
}

func TestPoolAdmissionRechecksBinding(t *testing.T) {
	s := &Server{}
	ctx, route := poolFixture(t, s, "owner")
	subject := core.Subject{Type: core.SubjectUser, ID: "owner"}
	g, ok := auth.AuthorizeSessionPoolUse(ctx, subject)
	require.True(t, ok)
	a := &core.Allocation{SessionID: "stale", Pool: "pool", BindingID: route.BindingID(), AuthorizedManagerIDs: []string{"test-manager"}}
	other, _ := poolFixture(t, s, "owner")
	require.ErrorIs(t, s.enqueuePoolAllocation(other, g, subject, route, a), core.ErrUnauthorized)
	require.NoError(t, s.sessionRunnerStore.DeleteBinding(ctx, a.BindingID))
	require.NoError(t, s.sessionRunnerStore.CreateBinding(ctx, &core.Binding{Pool: "pool", SubjectType: core.SubjectUser, SubjectID: "owner", Enabled: true, Role: core.BindingRoleUse}))
	require.ErrorIs(t, s.enqueuePoolAllocation(ctx, g, subject, route, a), core.ErrUnauthorized)
	_, err := s.sessionRunnerStore.GetAllocation(ctx, "stale")
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestPoolAdmissionSerializesQuota(t *testing.T) {
	s := &Server{}
	ctx, _ := poolFixture(t, s, "owner")
	bindings, err := s.sessionRunnerStore.ListBindings(ctx, "pool")
	require.NoError(t, err)
	require.Len(t, bindings, 1)
	bindings[0].MaxConcurrent = 1
	require.NoError(t, s.sessionRunnerStore.UpdateBinding(ctx, bindings[0]))
	subject := core.Subject{Type: core.SubjectUser, ID: "owner"}
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, id := range []string{"one", "two"} {
		ctx, route := poolFixture(t, s, "owner")
		g, ok := auth.AuthorizeSessionPoolUse(ctx, subject)
		require.True(t, ok)
		a := &core.Allocation{SessionID: id, Pool: "pool", BindingID: route.BindingID(), AuthorizedManagerIDs: []string{"test-manager"}, Status: core.AllocationPending}
		go func() { <-start; results <- s.enqueuePoolAllocation(ctx, g, subject, route, a) }()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	var exceeded *core.QuotaExceededError
	require.ErrorAs(t, second, &exceeded)
}

func TestPoolAdmissionPinsNativeIsolation(t *testing.T) {
	s := &Server{}
	ctx, _ := poolFixture(t, s, "owner")
	store := s.sessionRunnerStore
	pool, err := store.GetLogicalPool(ctx, "pool")
	require.NoError(t, err)
	manager, err := store.GetManager(ctx, "test-manager")
	require.NoError(t, err)
	pool.Labels = map[string]string{core.NativeIsolationLabel: "linux-v1"}
	manager.Labels = pool.Labels
	require.NoError(t, store.UpdateLogicalPool(ctx, pool))
	require.NoError(t, store.UpdateManager(ctx, manager))
	ctx, route := poolFixture(t, s, "owner")
	subject := core.Subject{Type: core.SubjectUser, ID: "owner"}
	grant, ok := auth.AuthorizeSessionPoolUse(ctx, subject)
	require.True(t, ok)
	a := &core.Allocation{SessionID: "isolated", Pool: pool.Name, BindingID: route.BindingID(), AuthorizedManagerIDs: []string{manager.ID}, Requirements: map[string]string{"dind": "false"}}
	require.NoError(t, s.enqueuePoolAllocation(ctx, grant, subject, route, a))
	saved, err := store.GetAllocation(ctx, a.SessionID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"dind": "false", core.NativeIsolationLabel: "linux-v1"}, saved.Requirements)
}
