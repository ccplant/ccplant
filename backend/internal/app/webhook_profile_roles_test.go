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
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type webhookRoleCatalog struct{ apitoken.RoleCatalogRepository }

func (webhookRoleCatalog) Load(context.Context) (apitoken.RoleCatalogDocument, error) {
	return apitoken.RoleCatalogDocument{Roles: []apitoken.CustomRole{{ID: "custom-read", Label: "Read", Permissions: []entities.Permission{entities.PermissionSessionRead}}}}, nil
}

type roleHookRepo struct {
	repositories.WebhookRepository
	repositories.WebhookDeliveryRepository
	hook *entities.Webhook
}

func (r roleHookRepo) Get(context.Context, string) (*entities.Webhook, error) { return r.hook, nil }
func (r roleHookRepo) ClaimDelivery(ctx context.Context, id, key string) (*entities.WebhookDeliveryRecord, bool, error) {
	_, ok := repositories.WebhookDispatchFor(ctx, r.hook, key)
	return nil, ok && id == r.hook.ID(), nil
}

type roleProfileRepo struct {
	repositories.SessionProfileRepository
	profile *entities.SessionProfile
}

func (r roleProfileRepo) Get(context.Context, string) (*entities.SessionProfile, error) {
	return r.profile, nil
}

type roleCreator struct {
	controllers.SessionCreator
	server *Server
	signed chan string
}

func (r roleCreator) CreateSession(ctx context.Context, id string, req entities.StartRequest, user, role string, teams []string) (entities.Session, error) {
	if err := r.server.prepareProfileAPIRoles(ctx, id, user, teams, &req); err != nil {
		return nil, err
	}
	r.signed <- req.ProfileAPIRoleCapability
	return entities.NewProxySessionWithStatus(id, user, req.Scope, req.TeamID, req.Tags, time.Now(), "creating"), nil
}

func TestWebhookProfileRolesThroughSignedStart(t *testing.T) {
	for _, tt := range []struct {
		name, initial, current string
		verified, success      bool
	}{
		{"owner", "session-viewer", "session-viewer", true, true},
		{"editor", "session-editor", "session-editor", true, true},
		{"custom", "custom-read", "custom-read", true, true},
		{"team", "session-viewer", "session-viewer", true, true},
		{"wrong-profile", "session-viewer", "session-viewer", true, false},
		{"manual", "session-viewer", "session-viewer", false, false},
		{"changed", "session-viewer", "session-editor", true, false},
		{"removed", "session-viewer", "", true, false},
		{"unknown", "unknown-role", "unknown-role", true, false},
		{"privileged", "system-settings-editor", "system-settings-editor", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Worker.ExecutionTokenSigningKey = "test-execution"
			cfg.KubernetesSession.ProvisionerToken = "test-provisioner"
			hook := entities.NewWebhook("hook", "test", "owner", entities.WebhookTypeGitHub)
			scope, team, owner := entities.ScopeUser, "", "owner"
			var teams []string
			if tt.name == "team" {
				scope, team, owner = entities.ScopeTeam, "org/team", ""
				teams = []string{team}
			}
			hook.SetOwnership(scope, "owner", team)
			sc := entities.NewWebhookSessionConfig()
			sc.SetSessionProfileID("profile")
			if tt.name == "wrong-profile" {
				sc.SetSessionProfileID("other")
			}
			hook.SetSessionConfig(sc)
			hook.SetRevision("r1")
			hook.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("trigger", "pr")})
			profiles := func(role string) roleProfileRepo {
				p := entities.NewSessionProfile("profile", "test", "owner")
				p.SetOwnership(scope, "owner", team)
				c := entities.NewSessionProfileConfig()
				if role != "" {
					c.SetAPITokenRoles([]string{role})
				}
				p.SetConfig(c)
				return roleProfileRepo{profile: p}
			}
			creator := roleCreator{server: &Server{config: cfg, apiTokenRoleCatalog: apitoken.NewRoleCatalog(webhookRoleCatalog{})}, signed: make(chan string, 1)}
			e := echo.New()
			controller := controllers.NewSessionController(nil, creator, controllers.WithGitHubWebhookRepository(roleHookRepo{hook: hook}), controllers.WithSessionProfileRepository(profiles(tt.current)))
			e.POST("/start", controller.StartSession, auth.AuthMiddleware(cfg, nil))
			api := httptest.NewServer(e)
			defer api.Close()
			manager := controlapi.NewSessionManager(api.URL, "").WithExecutionTokenSigningKey(cfg.Worker.ExecutionTokenSigningKey)
			launcher := sessionuc.NewLaunchUseCase(manager).WithSessionProfileRepository(profiles(tt.initial))
			_, err := launcher.Launch(t.Context(), "session", sessionuc.LaunchRequest{
				UserID: "owner", TriggeredUserID: "sender", Scope: scope, TeamID: team, Teams: teams, SessionProfileID: "profile", VerifiedWebhook: tt.verified, AutonomousLaunch: true,
				Tags:         map[string]string{"webhook_id": "hook", "trigger_id": "trigger", "webhook_revision": "r1"},
				ReuseSession: true, ReuseMatchTags: map[string]string{"webhook_id": "hook"}, DeferReuseToStart: true,
			})
			if !tt.success {
				require.Error(t, err)
				require.Empty(t, creator.signed)
				return
			}
			require.NoError(t, err)
			permissions := entities.APITokenRolePermissions(tt.current)
			if tt.current == "custom-read" {
				permissions = []entities.Permission{entities.PermissionSessionRead}
			}
			expected, err := auth.SignSessionRoleCapability(cfg.KubernetesSession.ProvisionerToken, auth.SessionRoleCapability{SessionID: "session", UserID: owner, TeamID: team, Permissions: permissions})
			require.NoError(t, err)
			require.Len(t, creator.signed, 1)
			require.True(t, expected == <-creator.signed)
		})
	}
}
