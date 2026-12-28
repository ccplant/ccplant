package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

func TestApplySessionTeamCapabilityRequiresValidSessionToken(t *testing.T) {
	const master, sessionID = "master", "session-1"
	mac := hmac.New(sha256.New, []byte(master))
	_, _ = mac.Write([]byte(sessionTeamCapabilityContext))
	_, _ = mac.Write([]byte(sessionID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte("acme/platform"))
	token := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	emptyMAC := hmac.New(sha256.New, []byte(master))
	_, _ = emptyMAC.Write([]byte(sessionTeamCapabilityContext))
	_, _ = emptyMAC.Write([]byte(sessionID))
	_, _ = emptyMAC.Write([]byte{0})
	emptyToken := base64.RawURLEncoding.EncodeToString(emptyMAC.Sum(nil))
	legacyMAC := hmac.New(sha256.New, []byte(master))
	_, _ = legacyMAC.Write([]byte(sessionControlTokenContext))
	_, _ = legacyMAC.Write([]byte(sessionID))
	legacyToken := base64.RawURLEncoding.EncodeToString(legacyMAC.Sum(nil))

	for _, tt := range []struct {
		name, token, encodedTeams string
		wantTeams                 []string
	}{
		{name: "valid", token: token, encodedTeams: "acme/platform", wantTeams: []string{"acme/platform"}},
		{name: "valid empty capability clears ambient membership", token: emptyToken},
		{name: "legacy empty capability clears ambient membership", token: legacyToken},
		{name: "legacy token cannot authorize teams", token: legacyToken, encodedTeams: "acme/platform", wantTeams: []string{"ambient/team"}},
		{name: "tampered team capability preserves ambient membership", token: token, encodedTeams: "other/team", wantTeams: []string{"ambient/team"}},
		{name: "invalid capability preserves ambient membership", token: "invalid", encodedTeams: "acme/platform", wantTeams: []string{"ambient/team"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest("GET", "/schedules?scope=team&team_id=acme/platform", nil)
			req.Header.Set("X-CCPlant-Session-ID", sessionID)
			req.Header.Set("X-CCPlant-Session-Control-Token", tt.token)
			req.Header.Set("X-CCPlant-Authorized-Teams", tt.encodedTeams)
			ctx := e.NewContext(req, httptest.NewRecorder())
			user := entities.NewUser("user-1", entities.UserTypeRegular, "user-1")
			user.AddPermission(entities.PermissionSessionRead)
			user.SetResolvedTeamIDs([]string{"ambient/team"})
			authz := buildAuthorizationContext(user)
			applySessionTeamCapability(ctx, &config.Config{KubernetesSession: config.KubernetesSessionConfig{ProvisionerToken: master}}, authz)
			attachStoragePrincipal(ctx, authz)
			requestCtx := ctx.Request().Context()
			grant, ok := IssueTeamGrant(requestCtx, entities.PermissionTeamRead, "ambient/team")
			team := entities.NewTeamConfig("ambient/team", nil, nil)
			team.SetOwnerIDs([]string{"user-1"})
			ambient := len(tt.wantTeams) > 0 && tt.wantTeams[0] == "ambient/team"
			if !ok || grant.Allows(requestCtx, entities.PermissionTeamRead, team) != ambient {
				t.Fatal("team owner escaped signed session scope")
			}
			if len(authz.TeamScope.Teams) != len(tt.wantTeams) {
				t.Fatalf("teams = %v, want %v", authz.TeamScope.Teams, tt.wantTeams)
			}
			if len(tt.wantTeams) > 0 && !authz.CanReadInTeam(tt.wantTeams[0]) {
				t.Fatalf("expected read capability for %s", tt.wantTeams[0])
			}
		})
	}
}

func TestWorkerControlAPIUsesInternalTokenAuthentication(t *testing.T) {
	if !isInternalTokenEndpoint("/internal/worker/sessions") {
		t.Fatal("worker control API must bypass user authentication middleware")
	}
	if isInternalTokenEndpoint("/internal/workers") {
		t.Fatal("unrelated path must not bypass user authentication middleware")
	}
}

func TestSlackWorkerAPIUsesInternalTokenAuthentication(t *testing.T) {
	if !isInternalTokenEndpoint("/internal/slack-worker/slackbots") {
		t.Fatal("Slack worker API must bypass user authentication middleware")
	}
	if isInternalTokenEndpoint("/internal/slack-workers") {
		t.Fatal("unrelated path must not bypass user authentication middleware")
	}
}

func TestCodexDeviceAuthCallbackUsesAttemptTokenAuthentication(t *testing.T) {
	if !isInternalTokenEndpoint("/internal/codex-device-auth/cda-123/challenge") {
		t.Fatal("Codex device auth callback must bypass user authentication middleware")
	}
	if !isInternalTokenEndpoint("/internal/codex-device-auth/cda-123/result") {
		t.Fatal("Codex device auth result must bypass user authentication middleware")
	}
	if isInternalTokenEndpoint("/internal/codex-device-auth") {
		t.Fatal("Codex device auth path without an attempt must not bypass user authentication middleware")
	}
}

func TestAuthenticateTriggerExecution(t *testing.T) {
	for _, origin := range []string{"schedule", "webhook"} {
		t.Run(origin, func(t *testing.T) {
			now := time.Now()
			claims := executiontoken.ExecutionClaims{ExecutionID: "e", SessionID: "session", UserID: "alice", Teams: []string{"org/team"}, ExpiresAt: now.Add(time.Minute).Unix()}
			if origin == "schedule" {
				claims.ScheduleID = "s"
			} else {
				claims.WebhookID = "w"
			}
			token, err := executiontoken.SignExecutionToken([]byte("secret"), claims)
			if err != nil {
				t.Fatal(err)
			}
			e := echo.New()
			req := httptest.NewRequest("POST", "/start", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			ctx := e.NewContext(req, httptest.NewRecorder())
			if !authenticateTriggerExecution(ctx, "secret", now) {
				t.Fatal("valid execution token rejected")
			}
			if user := GetUserFromContext(ctx); user == nil || string(user.ID()) != "alice" {
				t.Fatalf("user=%v", user)
			}
			if !GetAuthorizationContext(ctx).CanCreateInTeam("org/team") {
				t.Fatal("team context not restored")
			}
		})
	}
}

func TestGitHubConnectionCallbackUsesStateAuthentication(t *testing.T) {
	if !isOAuthEndpoint("/auth/github-connections/callback") {
		t.Fatal("GitHub connection callback must bypass bearer authentication and validate its one-time state")
	}
	if isOAuthEndpoint("/auth/github-connections") {
		t.Fatal("authenticated GitHub connection endpoints must not bypass authentication")
	}
}
