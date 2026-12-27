package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func runnerTestUser(u *entities.User, h echo.HandlerFunc) echo.HandlerFunc {
	return func(ec echo.Context) error {
		ec.Request().Header.Set("X-API-Key", "runner-test-fixture")
		return auth.AuthMiddleware(&config.Config{}, runnerFixtureAuth{user: u})(h)(ec)
	}
}

func runnerTestAdmin(t *testing.T, h echo.HandlerFunc) echo.HandlerFunc {
	u := entities.NewUser("admin", entities.UserTypeRegular, "admin")
	requireNoError(t, u.SetRoles([]entities.Role{entities.RoleAdmin}))
	return runnerTestUser(u, h)
}

type runnerFixtureAuth struct {
	services.AuthService
	user *entities.User
}

func (a runnerFixtureAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}

func TestRunnerPermitOperationAndRequest(t *testing.T) {
	for _, admin := range []bool{true, false} {
		for _, named := range []bool{true, false} {
			for _, explicit := range []bool{true, false} {
				user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
				if admin {
					require.NoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
				}
				if named {
					user.MarkNamedAPIToken()
				}
				perms := []entities.Permission{entities.PermissionSessionRead}
				if explicit {
					perms = append(perms, entities.PermissionRunnerList, entities.PermissionRunnerLogs)
				}
				user.SetPermissions(perms)
				ec := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/admin/session-runners", nil), httptest.NewRecorder())
				require.NoError(t, runnerTestUser(user, func(c echo.Context) error {
					grant, ok := runnerPermit[runnerListOp](c)
					require.Equal(t, admin && (!named || explicit), ok)
					require.Equal(t, ok, grant.matches(c))
					c.SetParamNames("id")
					c.SetParamValues("r")
					_, allowed := runnerPermit[runnerLogOp](c)
					require.Equal(t, !named || explicit, allowed)
					require.False(t, grant.matches(c))
					c.SetParamValues("")
					c.SetRequest(c.Request().Clone(c.Request().Context()))
					require.False(t, grant.matches(c))
					return nil
				})(ec))
			}
		}
	}
}

func TestRunnerCrossManagerAndPoolDenied(t *testing.T) {
	ctx := context.Background()
	s := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	for _, id := range []string{"m", "other"} {
		require.NoError(t, s.CreateManager(ctx, &core.Manager{ID: id, Enabled: true}))
	}
	require.NoError(t, s.CreateRunner(ctx, &core.Runner{ID: "r", ManagerID: "m", Pool: "pool"}))
	require.NoError(t, s.CreateBinding(ctx, &core.Binding{Pool: "different", SubjectType: core.SubjectUser, SubjectID: "alice", Enabled: true, Role: core.BindingRoleManage}))
	c := NewSessionPoolController(s, nil)
	params := map[string]string{"id": "r"}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		h := c.GetAdminRunnerLogs
		if method == http.MethodDelete {
			h = c.DeleteAdminRunner
		}
		rec := callSessionPoolHandler(t, runnerTestAdmin(t, h), method, "/admin/session-runners/r?manager_id=other&force=true", nil, params, nil)
		require.Equal(t, http.StatusNotFound, rec.Code)
	}
	u := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	rec := callSessionPoolHandler(t, runnerTestUser(u, c.GetRunnerLogs), http.MethodGet, "/session-runners/r/logs", nil, params, nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
	_, err := s.GetRunner(ctx, "r")
	require.NoError(t, err)
}

func TestRunnerHeartbeatRequestFence(t *testing.T) {
	token, hash, err := newSessionRunnerToken()
	require.NoError(t, err)
	r := &core.Runner{ID: "r", ManagerID: "manager", Pool: "p", TokenHash: hash, Status: core.RunnerIdle}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Session-Runner-ID", r.ID)
	req.Header.Set("Authorization", "Bearer "+token)
	g := runnerServiceGrant[heartbeatRunnerOp]{request: req, identity: core.IdentityOf(r)}
	require.True(t, g.matches(req, r))
	req.Header.Add("X-Session-Runner-ID", "other")
	require.False(t, g.matches(req, r))
	req.Header.Set("X-Session-Runner-ID", r.ID)
	req.Header.Add("Authorization", "Bearer other")
	require.False(t, g.matches(req, r))
	req.Header.Set("Authorization", "Bearer "+token)
	require.False(t, g.matches(req.Clone(req.Context()), r))
	for _, change := range []func(*core.Runner){
		func(r *core.Runner) { r.ManagerID = "changed" },
		func(r *core.Runner) { r.Pool = "changed" },
		func(r *core.Runner) { r.Status = core.RunnerDraining },
		func(r *core.Runner) { r.TokenHash = "changed" },
		func(r *core.Runner) { r.ID = "changed" },
	} {
		copy := *r
		change(&copy)
		require.False(t, g.matches(req, &copy))
	}
}
