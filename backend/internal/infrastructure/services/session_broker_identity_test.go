package services

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
)

func newTestBrokerManager(t *testing.T) *KubernetesSessionManager {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}}
	k8sClient := fake.NewSimpleClientset(ns)
	cfg := &config.Config{
		KubernetesSession: config.KubernetesSessionConfig{
			Namespace:     "test-ns",
			Image:         "test-image:latest",
			BasePort:      9000,
			PVCEnabled:    boolPtrForTest(false),
			CPURequest:    "100m",
			CPULimit:      "1",
			MemoryRequest: "128Mi",
			MemoryLimit:   "512Mi",
		},
	}
	lgr := logger.NewLogger()
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, lgr, k8sClient)
	if err != nil {
		t.Fatalf("Failed to create manager: %v", err)
	}
	manager.namespace = "test-ns"
	return manager
}

type brokerSessionSource struct {
	repositories.SessionManager
	session entities.Session
}

func (b *brokerSessionSource) GetSession(string) entities.Session { return b.session }

func TestSessionBrokerIdentity(t *testing.T) {
	manager := newTestBrokerManager(t)
	manager.k8sConfig.ProvisionerToken = "fixture"
	req := &entities.RunServerRequest{UserID: "alice", Scope: entities.ScopeUser}
	session := NewKubernetesSession("session-1", req, "deployment", "service", "volume", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(context.Background(), session, req, nil)
	require.NotContains(t, settings.Env, "AGENTAPI_KEY")
	require.NotEmpty(t, settings.BrokerIdentity)
	mounted, err := marshalMountedSessionSettings(settings)
	require.NoError(t, err)
	require.NotContains(t, string(mounted), settings.BrokerIdentity)
	sessions := &brokerSessionSource{session: session}
	service := NewSimpleAuthService()
	service.SetBrokerSessions(sessions, nil)
	check := func(path, proof, id, control string) (*entities.User, error) {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+proof)
		r.Header.Set("X-CCPlant-Session-ID", id)
		r.Header.Set("X-CCPlant-Session-Control-Token", control)
		c := echo.New().NewContext(r, httptest.NewRecorder())
		c.SetPath(path)
		if path == "/storages/:id/files" {
			c.SetParamNames("id")
			c.SetParamValues("attached")
		}
		err := auth.AuthMiddleware(manager.config, service)(func(c echo.Context) error { return nil })(c)
		return auth.GetUserFromContext(c), err
	}
	proof, control := settings.BrokerIdentity, settings.AuthorizedTeamCapabilityToken
	user, err := check("/user/info", proof, session.ID(), control)
	require.NoError(t, err)
	require.Equal(t, entities.UserID("alice"), user.ID())
	require.True(t, user.HasPermission(entities.PermissionNotificationSend))
	require.False(t, user.IsAdmin())
	for _, args := range [][3]string{{proof, "other", control}, {proof, session.ID(), ""}, {proof + "x", session.ID(), control}, {proof, session.ID(), "changed"}} {
		_, err = check("/user/info", args[0], args[1], args[2])
		require.Error(t, err)
	}
	role, err := auth.SignSessionRoleCapability("fixture", auth.SessionRoleCapability{SessionID: session.ID(), UserID: req.UserID, Permissions: []entities.Permission{entities.PermissionSessionRead}})
	require.NoError(t, err)
	req.ProfileAPIRoleCapability = role
	restricted := manager.buildSessionSettings(context.Background(), session, req, nil)
	user, err = check("/user/info", restricted.BrokerIdentity, session.ID(), role)
	require.NoError(t, err)
	require.False(t, user.HasPermission(entities.PermissionNotificationSend))
	storage := auth.SessionBrokerIdentity("fixture", session.ID(), req.UserID, control, map[string]bool{"attached": false})
	user, err = check("/storages/:id/files", storage, "", "")
	require.NoError(t, err)
	require.True(t, user.HasPermission(entities.PermissionStorageFileRead))
	require.False(t, user.HasPermission(entities.PermissionStorageFilePut))
	_, err = check("/storages/:id/files", proof, "", "")
	require.Error(t, err)
	sessions.session = nil
	_, err = check("/user/info", proof, session.ID(), control)
	require.Error(t, err)
	identity := auth.SciaIdentity("fixture", "alice")
	_, err = check("/user/info", identity, "", "")
	require.NoError(t, err)
	_, err = check("/api-tokens", identity, "", "")
	require.Error(t, err)
}

func TestTeamSessionBrokerIdentity(t *testing.T) {
	manager := newTestBrokerManager(t)
	manager.k8sConfig.ProvisionerToken = "fixture"
	repo := newFakeTeamConfigRepo()
	manager.teamConfigRepo = repo
	service := NewSimpleAuthService()
	service.SetTeamMembershipResolver(repo, nil)
	_, account, err := service.CreateServiceAccountForTeam(context.Background(), "team", repo)
	require.NoError(t, err)
	req := &entities.RunServerRequest{UserID: "alice", Scope: entities.ScopeTeam, TeamID: "team"}
	session := NewKubernetesSession("session", req, "deployment", "service", "volume", "test-ns", 9000, nil, nil)
	sessions := &brokerSessionSource{session: session}
	service.SetBrokerSessions(sessions, nil)
	settings := manager.buildSessionSettings(context.Background(), session, req, nil)
	require.NotContains(t, settings.Env, "AGENTAPI_KEY")
	require.NotEmpty(t, settings.BrokerIdentity)
	mounted, err := marshalMountedSessionSettings(settings)
	require.NoError(t, err)
	require.NotContains(t, string(mounted), account.APIKey())
	require.NotContains(t, string(mounted), settings.BrokerIdentity)
	check := func(key, control string) error {
		r := httptest.NewRequest("GET", "/user/info", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("X-CCPlant-Session-ID", session.ID())
		r.Header.Set("X-CCPlant-Session-Control-Token", control)
		c := echo.New().NewContext(r, httptest.NewRecorder())
		c.SetPath("/user/info")
		return auth.AuthMiddleware(manager.config, service)(func(c echo.Context) error {
			user := auth.GetUserFromContext(c)
			require.Equal(t, account.UserID(), user.ID())
			require.Equal(t, "team", user.TeamID())
			require.True(t, user.HasPermission(entities.PermissionSessionRead))
			return nil
		})(c)
	}
	control := settings.AuthorizedTeamCapabilityToken
	require.NoError(t, check(settings.BrokerIdentity, control))
	require.Error(t, check(settings.BrokerIdentity, ""))
	require.Error(t, check(settings.BrokerIdentity, "changed"))
	_, _, err = service.CreateServiceAccountForTeam(context.Background(), "other", repo)
	require.NoError(t, err)
	require.Error(t, check(auth.TeamBrokerIdentity("fixture", session.ID(), "other", control, nil), control))
	sessions.session = nil
	require.Error(t, check(settings.BrokerIdentity, control))
}
