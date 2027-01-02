package app

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/controlapi"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

type manualReservation struct{ schedule.Manager }

func (manualReservation) AdmitStart(_ context.Context, x executiontoken.ExecutionClaims, out *entities.StartRequest) error {
	if x.ScheduleID != "schedule" || x.ExecutionID != "execution" || x.ScheduleProfileHash == "" {
		return schedule.ErrExecutionUnavailable
	}
	*out = entities.StartRequest{Scope: entities.ScopeUser, SessionProfileID: "profile"}
	return nil
}

func TestManualScheduleProfileRoles(t *testing.T) {
	for _, name := range []string{"owner", "changed roles", "changed secret", "missing caller", "restricted caller", "missing reservation"} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Worker.ExecutionTokenSigningKey = "test-execution"
			cfg.KubernetesSession.ProvisionerToken = "test-provisioner"
			profiles := func(current bool) roleProfileRepo {
				p := entities.NewSessionProfile("profile", "test", "owner")
				c := entities.NewSessionProfileConfig()
				c.SetAPITokenRoles([]string{"session-editor", "session-secret-editor", "webhook-editor", "session-profile-editor", "storage-editor", "workspace-editor", "settings-editor", "team-editor", "schedule-editor", "session_profile:secret_detach"})
				c.SetSecretIDs([]string{"reference"})
				if current && name == "changed roles" {
					c.SetAPITokenRoles([]string{"session-viewer"})
				}
				if current && name == "changed secret" {
					c.SetSecretIDs([]string{"other"})
				}
				p.SetConfig(c)
				return roleProfileRepo{profile: p}
			}
			creator := roleCreator{server: &Server{config: cfg, apiTokenRoleCatalog: apitoken.NewRoleCatalog(webhookRoleCatalog{})}, signed: make(chan string, 1)}
			e := echo.New()
			controller := controllers.NewSessionController(nil, creator, controllers.WithScheduleExecutionManager(manualReservation{}), controllers.WithSessionProfileRepository(profiles(true)))
			e.POST("/start", controller.StartSession, auth.AuthMiddleware(cfg, nil))
			api := httptest.NewServer(e)
			defer api.Close()
			manager := controlapi.NewSessionManager(api.URL, "").WithExecutionTokenSigningKey(cfg.Worker.ExecutionTokenSigningKey)
			launcher := sessionuc.NewLaunchUseCase(manager).WithSessionProfileRepository(profiles(false))
			user := entities.NewUser("owner", entities.UserTypeRegular, "owner")
			user.AddPermission(entities.PermissionSessionUpdate)
			user.AddPermission(entities.PermissionSessionDelete)
			if name == "restricted caller" {
				user.MarkNamedAPIToken()
				user.SetPermissions([]entities.Permission{entities.PermissionSessionStart})
			}
			parent := e.NewContext(httptest.NewRequest("POST", "/schedules/schedule/trigger", nil), httptest.NewRecorder())
			parent.Request().Header.Set("X-API-Key", "fixture")
			require.NoError(t, auth.AuthMiddleware(&config.Config{}, poolFixtureAuth{user: user})(func(echo.Context) error { return nil })(parent))
			ctx := parent.Request().Context()
			if name == "missing caller" {
				ctx = t.Context()
			}
			req := sessionuc.LaunchRequest{UserID: "owner", Scope: entities.ScopeUser, SessionProfileID: "profile", AutonomousLaunch: true, TriggerExecutionID: "execution", TriggerExpiresAt: time.Now().Add(time.Minute).Unix(), Tags: map[string]string{"schedule_id": "schedule"}, DeferReuseToStart: true}
			if name == "missing reservation" {
				req.TriggerExecutionID = ""
			}
			_, err := launcher.Launch(ctx, "session", req)
			if name != "owner" {
				require.Error(t, err)
				require.Empty(t, creator.signed)
				return
			}
			require.NoError(t, err)
			require.Len(t, creator.signed, 1)
			require.True(t, auth.IsSessionRoleCapability(<-creator.signed))
		})
	}
}
