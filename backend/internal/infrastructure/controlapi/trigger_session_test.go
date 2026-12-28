package controlapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

func TestTriggerStartPreservesConfigurationAndIdentity(t *testing.T) {
	for _, origin := range []string{"schedule_id", "webhook_id", "slackbot_id"} {
		t.Run(origin, func(t *testing.T) {
			var start entities.StartRequest
			var claims executiontoken.ExecutionClaims
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/start" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				var err error
				claims, err = executiontoken.VerifyExecutionToken([]byte("secret"), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), time.Now())
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if err = json.NewDecoder(r.Body).Decode(&start); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Header.Get("Idempotency-Key") != "execution" {
					t.Error("missing execution id")
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "execution"})
			}))
			defer api.Close()
			control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("creation reached control API: %s", r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer control.Close()
			wait := 3
			authProxy := false
			req := &entities.RunServerRequest{
				TriggerExecutionID: "claim", TriggerExpiresAt: 1893456000, UserID: "owner", TriggeredUserID: "actor", Scope: entities.ScopeTeam, TeamID: "org/team", Teams: []string{"org/team"},
				Tags: map[string]string{origin: "trigger", "branch": "main", "pr": "42"}, Pool: "pool", ManagerID: "manager", AgentType: "codex-acp", Model: "model",
				InitialMessage: "finish", SessionTTL: "2m", InitialMessageWaitSecond: &wait,
				Environment: map[string]string{"EXPLICIT": "value"}, ResolvedSessionProfileID: "profile",
				RepoInfo: &entities.RepositoryInfo{FullName: "org/repo"}, CycleMessage: "continue", CycleMaxCount: 2,
				Docker: &entities.DockerParams{Enabled: true}, Sandbox: &entities.SandboxParams{Enabled: true}, AuthProxy: &authProxy,
				CredentialSource: "triggered_user", CodexAuthMode: "oauth", ClaudeAuthMode: "api_key", UnsyncedFilePaths: []string{"/tmp/private"},
				WorkspaceSelector: &entities.WorkspaceSelector{Name: "slackbot-base", Tags: map[string]string{"purpose": "slackbot"}},
			}
			payload := []byte(`{"event":"test"}`)
			session, err := NewSessionManager(control.URL, "control-secret").WithExecutionTokenSigningKey("secret").WithSessionAPIURL(api.URL).CreateSession(context.Background(), "execution", req, payload)
			require.NoError(t, err)
			require.Equal(t, "execution", session.ID())
			require.Equal(t, "owner", claims.UserID)
			require.Equal(t, "actor", claims.TriggeredUserID)
			require.Equal(t, req.Teams, claims.Teams)
			require.Equal(t, req.Scope, claims.Scope)
			require.Equal(t, req.TeamID, claims.TeamID)
			require.Equal(t, "execution", claims.SessionID)
			require.Equal(t, "claim", claims.ExecutionID)
			require.Equal(t, int64(1893456000), claims.ExpiresAt)
			require.Equal(t, "trigger", map[string]string{"schedule_id": claims.ScheduleID, "webhook_id": claims.WebhookID, "slackbot_id": claims.SlackBotID}[origin])
			require.Equal(t, req.Environment, start.Environment)
			if origin == "slackbot_id" {
				require.Equal(t, executiontoken.WebhookRequestDigest(start), claims.SlackRequestHash)
				require.False(t, claims.SlackDryRun)
			}
			require.Equal(t, "profile", start.SessionProfileID)
			require.Equal(t, payload, start.WebhookPayload)
			require.Equal(t, req.WorkspaceSelector, start.WorkspaceSelector)
			require.Equal(t, "org/repo", start.Tags["repository"])
			require.NotContains(t, req.Tags, "repository", "caller tags must not be mutated")
			require.Equal(t, "main", start.Tags["branch"])
			require.Equal(t, "42", start.Tags["pr"])
			require.Equal(t, &entities.SessionParams{Pool: "pool", ManagerID: "manager", RepoFullName: "org/repo", Message: "finish", AgentType: "codex-acp", Model: "model", SessionTTL: "2m", InitialMessageWaitSecond: &wait, CycleMessage: "continue", CycleMaxCount: 2, Docker: req.Docker, Sandbox: req.Sandbox, AuthProxy: &authProxy, CredentialSource: "triggered_user", CodexAuthMode: "oauth", ClaudeAuthMode: "api_key", UnsyncedFilePaths: req.UnsyncedFilePaths}, start.Params)
		})
	}
}

func TestTriggerStartFailureDoesNotFallBack(t *testing.T) {
	for _, origin := range []string{"schedule_id", "webhook_id"} {
		t.Run(origin, func(t *testing.T) {
			calls := 0
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/start" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer api.Close()
			_, err := NewSessionManager(api.URL, "control-secret").WithExecutionTokenSigningKey("secret").CreateSession(context.Background(), "session", &entities.RunServerRequest{UserID: "owner", Tags: map[string]string{origin: "trigger"}}, nil)
			require.ErrorContains(t, err, "503")
			require.Equal(t, 1, calls)
			_, err = NewSessionManager(api.URL, "").CreateSession(context.Background(), "session", &entities.RunServerRequest{UserID: "owner", Tags: map[string]string{origin: "trigger"}}, nil)
			require.ErrorContains(t, err, "signing key is required")
			require.Equal(t, 1, calls)
		})
	}
}

func TestDryRunTriggerSessionUsesStartDryRunAPI(t *testing.T) {
	var received entities.StartRequest
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/start", r.URL.Path)
		require.Equal(t, "true", r.URL.Query().Get("dry_run"))
		require.Equal(t, "execution", r.Header.Get("Idempotency-Key"))
		_, err := executiontoken.VerifyExecutionToken([]byte("secret"), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), time.Now())
		require.NoError(t, err)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&received))
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"dry_run": true, "session_id": "execution", "decision": "create",
			"placement": map[string]interface{}{"transport": "direct_runtime", "pool": "dev"},
		})
	}))
	defer api.Close()

	manager := NewSessionManager(api.URL, "control-secret").WithExecutionTokenSigningKey("secret")
	response, err := manager.DryRunTriggerSession(context.Background(), "execution", &entities.RunServerRequest{
		UserID: "owner", Tags: map[string]string{"slackbot_id": "bot"}, InitialMessage: "debug this",
	}, nil)
	require.NoError(t, err)
	require.Equal(t, true, response["dry_run"])
	require.Equal(t, "create", response["decision"])
	require.Equal(t, "debug this", received.Params.Message)
}

func TestLaunchTriggerPreservesWorkloadIdentitySource(t *testing.T) {
	const team = "example/builders"
	profile := entities.NewSessionProfile("team-profile", "shared", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID(team)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetTags(map[string]string{"wif": "analytics", "extra": "inherited", "priority": "profile"})
	profile.SetConfig(cfg)
	settings := entities.NewSettings("owner")
	settings.SetEnabledTeamSessionProfileIDs([]string{profile.ID()})
	for _, scenario := range []struct {
		name, origin string
		scope        entities.ResourceScope
		teamID       string
		explicit     bool
	}{
		{name: "inherited personal", origin: "schedule_id", scope: entities.ScopeUser},
		{name: "explicit same value", origin: "schedule_id", scope: entities.ScopeUser, explicit: true},
		{name: "inherited team", origin: "schedule_id", scope: entities.ScopeTeam, teamID: team},
		{name: "inherited webhook", origin: "webhook_id", scope: entities.ScopeUser},
		{name: "inherited Slack", origin: "slackbot_id", scope: entities.ScopeUser},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			requests := make(chan entities.StartRequest, 1)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var received entities.StartRequest
				if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requests <- received
				subject := sessionrunner.WorkloadIdentitySubject{Profile: "analytics", UserID: "owner", Scope: sessionrunner.SubjectType(received.Scope), TeamID: received.TeamID}
				if _, explicit := received.Tags["wif"]; !explicit && received.SessionProfileID == profile.ID() {
					subject.ResourceTeamID = team
				}
				if !(sessionrunner.WorkloadIdentityPolicy{AllowedTeams: []string{team}}).Allows(subject) {
					http.Error(w, "session workload identity is not allowed", http.StatusForbidden)
					return
				}
				_, _ = w.Write([]byte(`{"session_id":"started"}`))
			}))
			defer api.Close()
			manager := NewSessionManager(api.URL, "test-worker").WithExecutionTokenSigningKey("test-signing-key")
			launcher := sessionuc.NewLaunchUseCase(manager).WithSessionProfileRepository(
				&triggerProfileRepo{profile: profile},
			).WithSettingsRepository(&triggerSettingsRepo{settings: settings})
			tags := map[string]string{scenario.origin: "trigger", "priority": "explicit"}
			if scenario.explicit {
				tags["wif"] = "analytics"
			}
			result, err := launcher.Launch(t.Context(), "session", sessionuc.LaunchRequest{
				UserID: "owner", Scope: scenario.scope, TeamID: scenario.teamID, Teams: []string{team},
				SessionProfileID: profile.ID(), Tags: tags,
			})
			var received entities.StartRequest
			select {
			case received = <-requests:
			default:
				t.Fatalf("trigger did not send a start request: %v", err)
			}
			require.Equal(t, "inherited", received.Tags["extra"])
			require.Equal(t, "explicit", received.Tags["priority"])
			if scenario.explicit {
				require.ErrorContains(t, err, "403")
				require.Equal(t, "analytics", received.Tags["wif"])
				return
			}
			require.NoError(t, err)
			require.Equal(t, "started", result.SessionID)
			require.NotContains(t, received.Tags, "wif")
		})
	}
}

type triggerProfileRepo struct {
	repositories.SessionProfileRepository
	profile *entities.SessionProfile
}

func (r *triggerProfileRepo) Get(context.Context, string) (*entities.SessionProfile, error) {
	return r.profile, nil
}

func (r *triggerProfileRepo) List(context.Context, repositories.SessionProfileFilter) ([]*entities.SessionProfile, error) {
	return []*entities.SessionProfile{r.profile}, nil
}

type triggerSettingsRepo struct {
	repositories.SettingsRepository
	settings *entities.Settings
}

func (r *triggerSettingsRepo) Exists(context.Context, string) (bool, error) { return true, nil }
func (r *triggerSettingsRepo) FindByName(context.Context, string) (*entities.Settings, error) {
	return r.settings, nil
}

func TestScheduledLaunchPreservesAuthModeProvenance(t *testing.T) {
	const teamID = "example/builders"
	profile := entities.NewSessionProfile("team-profile", "shared", "profile-owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID(teamID)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{CodexAuthMode: "openai_compatible", ClaudeAuthMode: "anthropic_compatible"})
	profile.SetConfig(cfg)
	settings := entities.NewSettings("owner")
	settings.SetEnabledTeamSessionProfileIDs([]string{profile.ID()})
	settings.SetTeamProfileCredentialSources(map[string]string{profile.ID(): "session_user"})

	for _, explicit := range []string{"", "anthropic_compatible"} {
		t.Run("explicit="+explicit, func(t *testing.T) {
			var start entities.StartRequest
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&start); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"session_id":"started"}`))
			}))
			defer api.Close()
			manager := NewSessionManager(api.URL, "test-worker").WithExecutionTokenSigningKey("test-signing-key")
			launcher := sessionuc.NewLaunchUseCase(manager).
				WithSessionProfileRepository(&triggerProfileRepo{profile: profile}).
				WithSettingsRepository(&triggerSettingsRepo{settings: settings})
			_, err := launcher.Launch(t.Context(), "session", sessionuc.LaunchRequest{
				UserID: "owner", Scope: entities.ScopeUser, Teams: []string{teamID},
				SessionProfileID: profile.ID(), Tags: map[string]string{"schedule_id": "schedule"},
				ClaudeAuthMode: explicit,
			})
			require.NoError(t, err)
			require.Equal(t, profile.ID(), start.SessionProfileID)
			require.Equal(t, "session_user", start.Params.CredentialSource)
			require.Equal(t, explicit, start.Params.ClaudeAuthMode)
			require.Empty(t, start.Params.CodexAuthMode)
		})
	}
}
