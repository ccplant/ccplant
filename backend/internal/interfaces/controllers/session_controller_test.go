package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"k8s.io/client-go/kubernetes/fake"
)

type githubConnectionURLResolverStub struct {
	baseURL string
	apiURL  string
}

type githubRoutingResolver struct {
	githubConnectionURLResolverStub
	token        string
	connectionID string
	matched      bool
	err          error
}

func (r githubRoutingResolver) ResolveAccessToken(context.Context, *entities.User, string) (string, error) {
	return r.token, r.err
}

func (r githubRoutingResolver) ResolveAccessTokenForOrganization(context.Context, *entities.User, string) (string, string, bool, error) {
	return r.token, r.connectionID, r.matched, r.err
}

type githubRoutingProfileRepo struct {
	repositories.SessionProfileRepository
	profile *entities.SessionProfile
}

type versionedRoutingProfileRepo struct {
	githubRoutingProfileRepo
	versions map[int]*entities.SessionProfile
}

func (r versionedRoutingProfileRepo) GetVersion(_ context.Context, _ string, version int) (*entities.SessionProfile, error) {
	profile := r.versions[version]
	if profile == nil {
		return nil, entities.ErrSessionProfileNotFound{ID: "version"}
	}
	return profile, nil
}

func (r versionedRoutingProfileRepo) ListVersions(context.Context, string) ([]*entities.SessionProfile, error) {
	return nil, nil
}

func (r versionedRoutingProfileRepo) Rollback(context.Context, string, int, auth.ProfileRollbackGrant) (*entities.SessionProfile, error) {
	return nil, nil
}

type missingSettingsRepo struct {
	repositories.SettingsRepository
}

func (missingSettingsRepo) Exists(context.Context, string) (bool, error) { return false, nil }

type githubSettingsRepo struct {
	repositories.SettingsRepository
	settings *entities.Settings
}

func (r githubSettingsRepo) Exists(_ context.Context, name string) (bool, error) {
	return r.settings != nil && r.settings.Name() == name, nil
}

func (r githubSettingsRepo) FindByName(_ context.Context, name string) (*entities.Settings, error) {
	if r.settings == nil || r.settings.Name() != name {
		return nil, errors.New("settings not found")
	}
	return r.settings, nil
}

func (r githubRoutingProfileRepo) Get(context.Context, string) (*entities.SessionProfile, error) {
	return r.profile, nil
}

func (s githubConnectionURLResolverStub) ResolveAccessToken(context.Context, *entities.User, string) (string, error) {
	return "", nil
}

func (s githubConnectionURLResolverStub) ResolveAccessTokenForOrganization(context.Context, *entities.User, string) (string, string, bool, error) {
	return "", "", false, nil
}

func (s githubConnectionURLResolverStub) IssueBrokerLeaseForOrganization(context.Context, string, string, string) (string, string, bool, error) {
	return "", "", false, nil
}

func (s githubConnectionURLResolverStub) IssueBrokerLeaseForRepositories(context.Context, string, string, string, string, []string, *entities.User) (string, string, bool, error) {
	return "", "", false, nil
}

func (s githubConnectionURLResolverStub) ResolveSessionConnection(_ context.Context, _, token string) (string, string, string, error) {
	return s.baseURL, s.apiURL, token, nil
}

func (s githubConnectionURLResolverStub) RevokeBrokerLeases(context.Context, string) error {
	return nil
}

func TestSessionTokenDebugLogging(t *testing.T) {
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	log.SetOutput(&output)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
	})

	controller := NewSessionController(nil, nil)
	controller.logSessionTokenRouting("session-disabled", "explicit", "connection-a", "secret-token-a")
	if output.Len() != 0 {
		t.Fatalf("disabled debug logging produced output: %q", output.String())
	}

	controller.sessionTokenDebug = true
	controller.logSessionTokenRouting("session-enabled", "organization", "connection-b", "secret-token-b")
	got := output.String()
	if !strings.Contains(got, "session_id=session-enabled") || !strings.Contains(got, `connection_id="connection-b"`) || !strings.Contains(got, "token_fingerprint=35ef9b2c10f6") {
		t.Fatalf("unexpected debug output: %q", got)
	}
	if strings.Contains(got, "secret-token-b") {
		t.Fatalf("debug output leaked token: %q", got)
	}
}

type quotaErrorSessionCreator struct{}

func (quotaErrorSessionCreator) CreateSession(context.Context, string, entities.StartRequest, string, string, []string) (entities.Session, error) {
	return nil, &sessionrunnercore.QuotaExceededError{
		Pool: "linux", BindingID: "binding-alice", MaxConcurrent: 2, Active: 2,
	}
}

func (quotaErrorSessionCreator) DeleteSessionByID(string) error { return nil }

type previewSessionCreator struct {
	createCalled bool
	allowCreate  bool
	request      entities.StartRequest
}

func (p *previewSessionCreator) CreateSession(_ context.Context, sessionID string, req entities.StartRequest, _ string, _ string, _ []string) (entities.Session, error) {
	p.createCalled = true
	if p.allowCreate {
		p.request = req
		return &sessionListTestSession{id: sessionID}, nil
	}
	return nil, errors.New("CreateSession must not be called by dry-run")
}

func (*previewSessionCreator) DeleteSessionByID(string) error { return nil }

func (p *previewSessionCreator) PreviewSession(_ context.Context, _ string, req entities.StartRequest, _ string, _ string, _ []string) (*entities.SessionStartPreview, error) {
	p.request = req
	return &entities.SessionStartPreview{
		Placement: entities.SessionStartPlacement{Transport: repositories.SessionRouteTransportDirectRuntime, Pool: "linux", BindingID: "binding-alice"},
		Settings: &sessionsettings.SessionSettings{
			Session:     sessionsettings.SessionMeta{UserID: "alice", Scope: string(req.Scope)},
			Env:         map[string]string{"VISIBLE_NAME": "secret-value"},
			Credentials: "managed-secret",
		},
	}, nil
}

func TestStartSessionDryRunReturnsRedactedPlanWithoutCreatingSession(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start?dry_run=true", strings.NewReader(`{"scope":"user","environment":{"CUSTOM":"sensitive"},"params":{"github_token":"ghp_secret"}}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser(entities.UserID("alice"), entities.UserTypeAPIKey, "alice"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "alice", CanCreate: true, CanRead: true},
	})
	authenticateSessionFixture(ctx)
	creator := &previewSessionCreator{}
	controller := NewSessionController(nil, creator)

	require.NoError(t, controller.StartSession(ctx))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.False(t, creator.createCalled)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, true, body["dry_run"])
	require.Equal(t, "create", body["decision"])
	require.Equal(t, "linux", body["placement"].(map[string]interface{})["pool"])
	resolution := body["resolution"].(map[string]interface{})
	require.Equal(t, "reuse_not_requested", resolution["reuse"].(map[string]interface{})["reason"])
	effective := body["effective_request"].(map[string]interface{})
	require.Equal(t, "<redacted>", effective["environment"].(map[string]interface{})["CUSTOM"])
	require.Equal(t, "<redacted>", effective["params"].(map[string]interface{})["github_token"])
	settings := body["settings"].(map[string]interface{})
	require.Equal(t, "<redacted>", settings["env"].(map[string]interface{})["VISIBLE_NAME"])
	require.Equal(t, "<redacted>", settings["credentials"])
}

func loginFixture(token, id string) *auth.CredentialContext {
	return &auth.CredentialContext{Kind: auth.CredentialKindAPIKey, Provider: "github", ConnectionID: id, ResolveGitHubToken: func(context.Context) (string, error) { return token, nil }}
}

func TestStartSessionFallsBackToBuiltInGitHubTokenForUnlinkedOrganizationConnection(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start?dry_run=true", strings.NewReader(`{"scope":"user","tags":{"repository":"acme/repo"}}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "alice", CanCreate: true, CanRead: true},
	})
	authenticateSessionFixture(ctx)
	auth.SetCredentialContext(ctx, loginFixture("built-in-token", "builtin"))

	creator := &previewSessionCreator{}
	controller := NewSessionController(nil, creator, WithGitHubTokenResolver(githubRoutingResolver{githubConnectionURLResolverStub: githubConnectionURLResolverStub{baseURL: "https://github.com", apiURL: "https://api.github.com"}}))

	require.NoError(t, controller.StartSession(ctx))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "built-in-token", creator.request.Params.GithubToken)
	require.Equal(t, "builtin", creator.request.Params.ConnectionID)
}

func TestStartPersonalSessionWithoutRepositoryUsesBuiltInGitHubToken(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start?dry_run=true", strings.NewReader(`{"scope":"user"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "alice", CanCreate: true, CanRead: true},
	})
	authenticateSessionFixture(ctx)
	auth.SetCredentialContext(ctx, loginFixture("built-in-token", "builtin"))

	creator := &previewSessionCreator{}
	controller := NewSessionController(nil, creator, WithGitHubTokenResolver(githubRoutingResolver{githubConnectionURLResolverStub: githubConnectionURLResolverStub{baseURL: "https://github.com", apiURL: "https://api.github.com"}}))

	require.NoError(t, controller.StartSession(ctx))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "built-in-token", creator.request.Params.GithubToken)
	require.Equal(t, "builtin", creator.request.Params.ConnectionID)
	require.NotContains(t, creator.request.Environment, "AGENTAPI_GITHUB_BROKER_TOKEN")
}

func TestStartPersonalSessionUsesOrganizationBrokerBeforeAuthenticatedConnection(t *testing.T) {
	resolver := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "", true)
	for _, connection := range []githubConnection{
		{ID: "personal-connection", Name: "Enterprise login", Enabled: true, BaseURL: "https://ghe.example.com", APIURL: "https://ghe.example.com/api/v3", Organizations: []string{"enterprise-org"}},
		{ID: "organization-connection", Name: "GitHub.com", Enabled: true, BaseURL: "https://github.com", APIURL: "https://api.github.com", Organizations: []string{"acme"}},
	} {
		require.NoError(t, resolver.saveConnection(context.Background(), connection, "", ""))
	}
	principal, err := resolver.getOrCreatePrincipal(context.Background(), "internal:alice")
	require.NoError(t, err)
	_, err = resolver.linkIdentity(context.Background(), githubIdentity{
		ID: "enterprise-identity", PrincipalID: principal.ID, ConnectionID: "personal-connection", GitHubUserID: 73, Login: "alice",
	}, "personal-token", nil)
	require.NoError(t, err)
	_, err = resolver.linkIdentity(context.Background(), githubIdentity{
		ID: "identity", PrincipalID: principal.ID, ConnectionID: "organization-connection", GitHubUserID: 42, Login: "alice",
	}, "organization-token", nil)
	require.NoError(t, err)

	for _, tc := range []struct {
		name, path, repository string
		dryRun                 bool
	}{
		{name: "dry run with URL", path: "/start?dry_run=true", repository: "https://github.com/acme/repo.git", dryRun: true},
		{name: "start with owner and name", path: "/start", repository: "acme/repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"scope":"user","tags":{"repository":"`+tc.repository+`"}}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			ctx := e.NewContext(req, rec)
			ctx.Set("authz_context", &auth.AuthorizationContext{
				User:          entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice"),
				PersonalScope: auth.PersonalScopeAuth{UserID: "alice", CanCreate: true, CanRead: true},
			})
			authenticateSessionFixture(ctx)
			authenticateShareTest(t, ctx, entities.NewUser("alice", entities.UserTypeRegular, "alice"))
			auth.SetCredentialContext(ctx, loginFixture("personal-token", "personal-connection"))

			creator := &previewSessionCreator{allowCreate: !tc.dryRun}
			controller := NewSessionController(nil, creator, WithGitHubTokenResolver(resolver))
			require.NoError(t, controller.StartSession(ctx))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Nil(t, creator.request.Params)
			env := creator.request.Environment
			if tc.dryRun {
				require.Equal(t, "<generated-at-apply>", env["AGENTAPI_GITHUB_BROKER_TOKEN"])
			} else {
				require.NotEmpty(t, env["AGENTAPI_GITHUB_BROKER_TOKEN"])
			}
			require.Equal(t, "organization-connection", env["AGENTAPI_GITHUB_CONNECTION_ID"])
			require.Equal(t, "https://github.com", env["GITHUB_URL"])
			require.Equal(t, "https://api.github.com", env["GITHUB_API"])
			require.Equal(t, "github.com", env["GH_HOST"])
		})
	}
}

func TestStartSessionUsesProfileConnectionBeforeBuiltInGitHubToken(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "alice")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{ConnectionID: "profile-connection"})
	profile.SetConfig(cfg)

	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start?dry_run=true", strings.NewReader(`{"scope":"user","session_profile_id":"profile"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "alice", CanCreate: true, CanRead: true},
	})
	authenticateSessionFixture(ctx)
	auth.SetCredentialContext(ctx, loginFixture("built-in-token", "built-in"))

	creator := &previewSessionCreator{}
	resolver := githubRoutingResolver{
		githubConnectionURLResolverStub: githubConnectionURLResolverStub{baseURL: "https://github.example.com", apiURL: "https://github.example.com/api/v3"},
		token:                           "profile-token",
	}
	controller := NewSessionController(nil, creator,
		WithGitHubTokenResolver(resolver),
		WithSessionProfileRepository(githubRoutingProfileRepo{profile: profile}),
	)

	require.NoError(t, controller.StartSession(ctx))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "profile-token", creator.request.Params.GithubToken)
	require.Equal(t, "profile-connection", creator.request.Params.ConnectionID)
	require.Equal(t, "github.example.com", creator.request.Environment["GH_HOST"])
}

func TestStartSessionRejectsInvalidDryRun(t *testing.T) {
	e := echo.New()
	ctx := e.NewContext(httptest.NewRequest(http.MethodPost, "/start?dry_run=maybe", nil), httptest.NewRecorder())
	err := NewSessionController(nil, nil).StartSession(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code)
}

type unauthorizedWorkloadIdentityCreator struct{}

func (unauthorizedWorkloadIdentityCreator) CreateSession(context.Context, string, entities.StartRequest, string, string, []string) (entities.Session, error) {
	return nil, sessionrunnercore.ErrUnauthorized
}

func (unauthorizedWorkloadIdentityCreator) DeleteSessionByID(string) error { return nil }

func TestStartSessionRejectsUnauthorizedWorkloadIdentity(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{"scope":"user","tags":{"wif":"analytics"}}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	user := entities.NewUser(entities.UserID("alice"), entities.UserTypeAPIKey, "alice")
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User: user,
		PersonalScope: auth.PersonalScopeAuth{
			UserID: "alice", CanCreate: true, CanRead: true,
		},
	})
	authenticateSessionFixture(ctx)

	controller := NewSessionController(nil, unauthorizedWorkloadIdentityCreator{})
	var httpErr *echo.HTTPError
	require.ErrorAs(t, controller.StartSession(ctx), &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.Code)
}

func TestStartSessionReturnsQuotaExceeded(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{"scope":"user"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	user := entities.NewUser(entities.UserID("alice"), entities.UserTypeAPIKey, "alice")
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User: user,
		PersonalScope: auth.PersonalScopeAuth{
			UserID: "alice", CanCreate: true, CanRead: true,
		},
	})
	authenticateSessionFixture(ctx)

	controller := NewSessionController(nil, quotaErrorSessionCreator{})
	if err := controller.StartSession(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusTooManyRequests, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["binding_id"] != "binding-alice" || body["max_concurrent"] != float64(2) || body["active"] != float64(2) {
		t.Fatalf("unexpected response: %#v", body)
	}
}

func TestPopulateLoginConnection(t *testing.T) {
	tests := []struct {
		name           string
		scope          entities.ResourceScope
		existingToken  string
		credential     *auth.CredentialContext
		wantToken      string
		wantConnection string
	}{
		{name: "user scope receives authenticated GitHub token", scope: entities.ScopeUser, credential: loginFixture("oauth-token", "builtin"), wantToken: "oauth-token", wantConnection: "builtin"},
		{name: "connection credential carries verified routing", scope: entities.ScopeUser, credential: loginFixture("ghec-token", "ghec"), wantToken: "ghec-token", wantConnection: "ghec"},
		{name: "API key is never treated as GitHub token", scope: entities.ScopeUser, credential: &auth.CredentialContext{Kind: auth.CredentialKindAPIKey}, wantToken: ""},
		{name: "explicit token is preserved", scope: entities.ScopeUser, existingToken: "explicit-token", credential: loginFixture("oauth-token", "builtin"), wantToken: "explicit-token"},
		{name: "team scope excludes user token", scope: entities.ScopeTeam, credential: loginFixture("oauth-token", "builtin"), wantToken: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodPost, "/start", nil)
			req.Header.Set("Authorization", "Bearer oauth-token")
			ctx := e.NewContext(req, httptest.NewRecorder())
			auth.SetCredentialContext(ctx, tt.credential)
			startReq := entities.StartRequest{Scope: tt.scope, Params: &entities.SessionParams{GithubToken: tt.existingToken}}

			require.NoError(t, populateLoginConnection(ctx, &startReq))

			if startReq.Params.GithubToken != tt.wantToken {
				t.Fatalf("GithubToken = %q, want %q", startReq.Params.GithubToken, tt.wantToken)
			}
			if startReq.Params.ConnectionID != tt.wantConnection {
				t.Fatalf("ConnectionID = %q, want %q", startReq.Params.ConnectionID, tt.wantConnection)
			}
		})
	}
}

func TestRepositoryOwner(t *testing.T) {
	t.Parallel()
	if got := repositoryOwner(" Example-Org/repository "); got != "example-org" {
		t.Fatalf("repositoryOwner() = %q", got)
	}
	for _, value := range []string{"", "repository", "/repository", "org/"} {
		if got := repositoryOwner(value); got != "" {
			t.Fatalf("repositoryOwner(%q) = %q, want empty", value, got)
		}
	}
}

func TestApplyGitHubConnectionURLsOverridesDeploymentDefaults(t *testing.T) {
	controller := &SessionController{githubTokenResolver: githubConnectionURLResolverStub{
		baseURL: "https://github.selected.example",
		apiURL:  "https://github.selected.example/api/v3",
	}}
	startReq := entities.StartRequest{Environment: map[string]string{
		"GITHUB_URL": "https://github.enterprise.example",
		"GITHUB_API": "https://github.enterprise.example/api/v3",
		"GH_HOST":    "github.enterprise.example",
	}}

	require.NoError(t, controller.applyGitHubConnectionURLs(context.Background(), &startReq, "selected"))
	require.Equal(t, "https://github.selected.example", startReq.Environment["GITHUB_URL"])
	require.Equal(t, "https://github.selected.example/api/v3", startReq.Environment["GITHUB_API"])
	require.Equal(t, "github.selected.example", startReq.Environment["GH_HOST"])
}

func TestApplyGitHubConnectionURLsClearsEnterpriseHostForGitHubDotCom(t *testing.T) {
	controller := &SessionController{githubTokenResolver: githubConnectionURLResolverStub{
		baseURL: "https://github.com",
		apiURL:  "https://api.github.com",
	}}
	startReq := entities.StartRequest{Environment: map[string]string{
		"GITHUB_URL": "https://github.enterprise.example",
		"GITHUB_API": "https://github.enterprise.example/api/v3",
		"GH_HOST":    "github.enterprise.example",
	}}

	require.NoError(t, controller.applyGitHubConnectionURLs(context.Background(), &startReq, "selected"))
	require.Equal(t, "https://github.com", startReq.Environment["GITHUB_URL"])
	require.Equal(t, "https://api.github.com", startReq.Environment["GITHUB_API"])
	require.Equal(t, "github.com", startReq.Environment["GH_HOST"])
}

func TestSessionRepository(t *testing.T) {
	tests := []struct {
		name  string
		input entities.StartRequest
		want  string
	}{
		{name: "params takes precedence", input: entities.StartRequest{Params: &entities.SessionParams{RepoFullName: "params/repo"}, Tags: map[string]string{"repository": "tags/repo"}}, want: "params/repo"},
		{name: "falls back to repository tag", input: entities.StartRequest{Params: &entities.SessionParams{}, Tags: map[string]string{"repository": "tags/repo"}}, want: "tags/repo"},
		{name: "supports nil params", input: entities.StartRequest{Tags: map[string]string{"repository": "tags/repo"}}, want: "tags/repo"},
		{name: "empty when unspecified", input: entities.StartRequest{}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sessionRepository(tt.input); got != tt.want {
				t.Fatalf("sessionRepository() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGitHubRoutingDefaultsUsesProfileRepositoryAndConnection(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user-1")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{ConnectionID: "connection-1"})
	cfg.SetProfileRepositories([]entities.ProfileRepository{{Repository: "acme/shared", Path: "/home/agentapi/workdir/shared"}})
	profile.SetConfig(cfg)
	controller := &SessionController{sessionProfileRepo: githubRoutingProfileRepo{profile: profile}}
	authz := &auth.AuthorizationContext{User: entities.NewUser("user-1", entities.UserTypeRegular, "user-1"), PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true, CanCreate: true}}

	repository, connectionID, err := controller.githubRoutingDefaults(context.Background(), entities.StartRequest{SessionProfileID: "profile", Scope: entities.ScopeUser}, "user-1", authz)
	require.NoError(t, err)
	require.Equal(t, "acme/shared", repository)
	require.Equal(t, "connection-1", connectionID)
}

func TestGitHubRoutingDefaultsUsesRequestedProfileVersion(t *testing.T) {
	current := entities.NewSessionProfile("profile", "Current", "user-1")
	currentConfig := entities.NewSessionProfileConfig()
	currentConfig.SetProfileRepositories([]entities.ProfileRepository{{Repository: "acme/current", Path: "/current"}})
	current.SetConfig(currentConfig)
	historical := entities.NewSessionProfile("profile", "Historical", "user-1")
	historical.SetVersion(2)
	historicalConfig := entities.NewSessionProfileConfig()
	historicalConfig.SetProfileRepositories([]entities.ProfileRepository{{Repository: "acme/historical", Path: "/historical"}})
	historical.SetConfig(historicalConfig)
	repo := versionedRoutingProfileRepo{githubRoutingProfileRepo: githubRoutingProfileRepo{profile: current}, versions: map[int]*entities.SessionProfile{2: historical}}
	controller := &SessionController{sessionProfileRepo: repo}
	authz := &auth.AuthorizationContext{User: entities.NewUser("user-1", entities.UserTypeRegular, "user-1"), PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true, CanCreate: true}}

	repository, _, err := controller.githubRoutingDefaults(context.Background(), entities.StartRequest{SessionProfileID: "profile", SessionProfileVersion: 2, Scope: entities.ScopeUser}, "user-1", authz)
	require.NoError(t, err)
	require.Equal(t, "acme/historical", repository)
}

func TestGitHubRepositoriesForSessionAllowsTeamWithoutSettings(t *testing.T) {
	controller := &SessionController{settingsRepo: missingSettingsRepo{}}
	repositories, err := controller.githubRepositoriesForSession(context.Background(), entities.StartRequest{
		Scope:                     entities.ScopeTeam,
		TeamID:                    "team-1",
		ProfileGitHubRepositories: []string{"^acme/shared$"},
	}, "user-1", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"^acme/shared$"}, repositories)
}

func TestStartPersonalSessionWithoutRepositoryUsesConnectionBroker(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start?dry_run=true", strings.NewReader(`{"scope":"user","params":{"connection_id":"connection-1"}}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("alice", entities.UserTypeRegular, "alice"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "alice", CanRead: true, CanCreate: true},
	})
	authenticateSessionFixture(ctx)
	settings := entities.NewSettings("alice")
	settings.SetGitHubRepositories([]string{"^acme/shared$"})
	creator := &previewSessionCreator{}
	controller := NewSessionController(nil, creator, WithGitHubTokenResolver(githubConnectionURLResolverStub{
		baseURL: "https://github.com", apiURL: "https://api.github.com",
	}))
	controller.settingsRepo = githubSettingsRepo{settings: settings}

	require.NoError(t, controller.StartSession(ctx))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, entities.ScopeUser, creator.request.Scope)
	require.Empty(t, sessionRepository(creator.request))
	require.Equal(t, "connection-1", creator.request.Params.ConnectionID)
	require.NotEmpty(t, creator.request.Environment["AGENTAPI_GITHUB_BROKER_URL"])
	require.Equal(t, "<generated-at-apply>", creator.request.Environment["AGENTAPI_GITHUB_BROKER_TOKEN"])
	require.Equal(t, "connection-1", creator.request.Environment["AGENTAPI_GITHUB_CONNECTION_ID"])
}

func TestShouldUseGitHubBrokerPreservesExplicitCredentials(t *testing.T) {
	tests := []struct {
		name  string
		input entities.StartRequest
		repo  string
		want  bool
	}{
		{name: "team repository uses broker", input: entities.StartRequest{Scope: entities.ScopeTeam, Params: &entities.SessionParams{}}, repo: "acme/repo", want: true},
		{name: "legacy explicit token wins", input: entities.StartRequest{Scope: entities.ScopeTeam, Params: &entities.SessionParams{GithubToken: "legacy-token"}}, repo: "acme/repo", want: false},
		{name: "explicit connection wins", input: entities.StartRequest{Scope: entities.ScopeTeam, Params: &entities.SessionParams{ConnectionID: "connection-1"}}, repo: "acme/repo", want: false},
		{name: "user repository uses broker", input: entities.StartRequest{Scope: entities.ScopeUser, Params: &entities.SessionParams{}}, repo: "acme/repo", want: true},
		{name: "user explicit connection uses broker", input: entities.StartRequest{Scope: entities.ScopeUser, Params: &entities.SessionParams{ConnectionID: "connection-1"}}, repo: "acme/repo", want: true},
		{name: "user explicit token wins", input: entities.StartRequest{Scope: entities.ScopeUser, Params: &entities.SessionParams{GithubToken: "legacy-token"}}, repo: "acme/repo", want: false},
		{name: "repository is required", input: entities.StartRequest{Scope: entities.ScopeTeam, Params: &entities.SessionParams{}}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldUseGitHubBroker(tt.input, tt.repo); got != tt.want {
				t.Fatalf("shouldUseGitHubBroker() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestGitHubBrokerURLUsesForwardedPrefix(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start", nil)
	req.Host = "backend.internal"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "dev.ccplant.com")
	req.Header.Set("X-Forwarded-Prefix", "/api/proxy")

	got, err := githubBrokerURL(e.NewContext(req, httptest.NewRecorder()), "session/id", "")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://dev.ccplant.com/api/proxy/internal/sessions/session%2Fid/github-credentials"
	if got != want {
		t.Fatalf("githubBrokerURL() = %q, want %q", got, want)
	}
}

func TestGitHubBrokerURLRejectsInvalidForwardedPrefix(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/start", nil)
	req.Host = "backend.internal"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Prefix", "/api/../admin")

	if _, err := githubBrokerURL(e.NewContext(req, httptest.NewRecorder()), "session-1", ""); err == nil {
		t.Fatal("githubBrokerURL() accepted an invalid forwarded prefix")
	}
}

func TestGitHubBrokerURLConfiguredBase(t *testing.T) {
	tests := []struct {
		name string
		base string
		want string
	}{
		{name: "internal service", base: "http://backend.internal:8080", want: "http://backend.internal:8080"},
		{name: "public API prefix", base: "https://broker.example.test/api/proxy/", want: "https://broker.example.test/api/proxy"},
		{name: "trailing slashes", base: "https://broker.example.test///", want: "https://broker.example.test"},
		{name: "surrounding whitespace", base: " https://broker.example.test/api/v1/ \n", want: "https://broker.example.test/api/v1"},
		{name: "escaped prefix", base: "https://broker.example.test/team%20api", want: "https://broker.example.test/team%20api"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodPost, "https://ui.example.test/start", nil)
			req.Header.Set("X-Forwarded-Host", "ui.example.test")
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("X-Forwarded-Prefix", "/browser-api")
			controller := NewSessionController(nil, nil, WithGitHubBrokerBaseURL(tt.base))
			got, err := githubBrokerURL(e.NewContext(req, httptest.NewRecorder()), "session/id", controller.githubBrokerBaseURL)
			require.NoError(t, err)
			require.Equal(t, tt.want+"/internal/sessions/session%2Fid/github-credentials", got)
		})
	}
}

func TestGitHubBrokerURLRejectsInvalidConfiguredBase(t *testing.T) {
	for _, base := range []string{
		"/api/proxy", "//broker.example.test", "ftp://broker.example.test", "https:///api",
		"https://user:secret@broker.example.test", "https://broker.example.test?token=secret",
		"https://broker.example.test#fragment", "https://broker.example.test?", "https://broker.example.test#",
		"https://broker.example.test/%zz", "https://broker.example.test\r\nInjected: value",
	} {
		t.Run(base, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "https://ui.example.test/start", nil)
			got, err := githubBrokerURL(echo.New().NewContext(req, httptest.NewRecorder()), "session-1", base)
			require.ErrorContains(t, err, "github_broker_base_url")
			require.Empty(t, got, "invalid configuration must not fall back to request headers")
			require.NotContains(t, err.Error(), "secret")
		})
	}
}

type sessionListTestSession struct {
	id     string
	status string
}

func (s *sessionListTestSession) ID() string                    { return s.id }
func (s *sessionListTestSession) Addr() string                  { return "" }
func (s *sessionListTestSession) UserID() string                { return "user-1" }
func (s *sessionListTestSession) Scope() entities.ResourceScope { return entities.ScopeUser }
func (s *sessionListTestSession) TeamID() string                { return "" }
func (s *sessionListTestSession) Tags() map[string]string       { return nil }
func (s *sessionListTestSession) Status() string {
	if s.status == "" {
		return "running"
	}
	return s.status
}
func (s *sessionListTestSession) StartedAt() time.Time     { return time.Time{} }
func (s *sessionListTestSession) UpdatedAt() time.Time     { return time.Time{} }
func (s *sessionListTestSession) LastMessageAt() time.Time { return time.Time{} }
func (s *sessionListTestSession) Description() string      { return "" }
func (s *sessionListTestSession) Cancel()                  {}

func TestExcludeAllocatedSessions(t *testing.T) {
	sessions := []entities.Session{
		&sessionListTestSession{id: "public-id"},
		&sessionListTestSession{id: "allocated-id"},
		&sessionListTestSession{id: "local-id"},
	}
	routes := []*repositories.SessionRoute{
		{SessionID: "public-id", RemoteSessionID: "allocated-id"},
	}

	got := excludeAllocatedSessions(sessions, routes)
	if len(got) != 2 {
		t.Fatalf("excludeAllocatedSessions() returned %d sessions, want 2", len(got))
	}
	if got[0].ID() != "public-id" || got[1].ID() != "local-id" {
		t.Fatalf("excludeAllocatedSessions() returned IDs %q and %q, want public-id and local-id", got[0].ID(), got[1].ID())
	}
}

func TestExcludeTemplatedSessions(t *testing.T) {
	sessions := []entities.Session{
		&sessionListTestSession{id: "templated-public-id"},
		&sessionListTestSession{id: "templated-runtime-id"},
		&sessionListTestSession{id: "active-id"},
	}
	routes := []*repositories.SessionRoute{
		{SessionID: "templated-public-id", RemoteSessionID: "templated-runtime-id", Status: "templated"},
		{SessionID: "active-id", Status: "active"},
	}

	got := excludeTemplatedSessions(sessions, routes)
	require.Len(t, got, 1)
	require.Equal(t, "active-id", got[0].ID())
}

func TestIndexAllocatedSessionsPreservesRuntimeStatus(t *testing.T) {
	sessions := []entities.Session{
		&sessionListTestSession{id: "allocated-running", status: "running"},
		&sessionListTestSession{id: "allocated-stable", status: "stable"},
		&sessionListTestSession{id: "local-id", status: "active"},
	}
	routes := []*repositories.SessionRoute{
		{SessionID: "public-running", RemoteSessionID: "allocated-running"},
		{SessionID: "public-stable", RemoteSessionID: "allocated-stable"},
	}

	got := indexAllocatedSessions(sessions, routes)
	if len(got) != 2 {
		t.Fatalf("indexAllocatedSessions() returned %d sessions, want 2", len(got))
	}
	if got["allocated-running"].Status() != "running" {
		t.Fatalf("running session status = %q, want running", got["allocated-running"].Status())
	}
	if got["allocated-stable"].Status() != "stable" {
		t.Fatalf("stable session status = %q, want stable", got["allocated-stable"].Status())
	}
	if status := routedSessionStatus(routes[0], got); status != "running" {
		t.Fatalf("public running session status = %q, want running", status)
	}
	if status := routedSessionStatus(routes[1], got); status != "stable" {
		t.Fatalf("public stable session status = %q, want stable", status)
	}
}

func TestRoutedSessionStatusFallbacks(t *testing.T) {
	tests := []struct {
		name  string
		route *repositories.SessionRoute
		want  string
	}{
		{name: "allocation pending", route: &repositories.SessionRoute{SessionID: "public-id"}, want: "creating"},
		{name: "assigned but unconfirmed session", route: &repositories.SessionRoute{SessionID: "public-id", RemoteSessionID: "remote-id"}, want: "starting"},
		{name: "confirmed session", route: &repositories.SessionRoute{SessionID: "public-id", RemoteSessionID: "remote-id", Status: "stable"}, want: "stable"},
		{name: "direct runtime pushed status", route: &repositories.SessionRoute{SessionID: "public-id", Transport: repositories.SessionRouteTransportDirectRuntime, Status: "active"}, want: "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := routedSessionStatus(tt.route, nil); got != tt.want {
				t.Fatalf("routedSessionStatus() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyContextTemplateLaunchRestoresCompatibleSourceSettings(t *testing.T) {
	req := &entities.StartRequest{
		Tags:   map[string]string{"caller": "kept", "repository": "wrong/repository"},
		Params: &entities.SessionParams{Message: "continue"},
	}
	template := &entities.SessionContextTemplate{
		AgentType:        "codex-acp",
		SessionProfileID: "profile-source",
		Tags: map[string]string{
			"repository": "owner/source",
			"branch":     "feature/context",
		},
	}

	applyContextTemplateLaunch(req, template)

	require.Equal(t, "owner/source", req.Tags["repository"])
	require.Equal(t, "feature/context", req.Tags["branch"])
	require.Equal(t, "kept", req.Tags["caller"])
	require.Equal(t, "profile-source", req.SessionProfileID)
	require.Equal(t, "codex-acp", req.Params.AgentType)
	require.Equal(t, "continue", req.Params.Message)
}

func TestFindUncreatedSessionAllocation(t *testing.T) {
	pending := &sessionListTestSession{id: "pending-id", status: "pending"}
	sessions := []entities.Session{
		&sessionListTestSession{id: "running-id", status: "running"},
		pending,
		&sessionListTestSession{id: "allocating-id", status: "allocating"},
	}

	if got := findUncreatedSessionAllocation(sessions, "pending-id"); got != pending {
		t.Fatalf("findUncreatedSessionAllocation() = %v, want pending session", got)
	}
	if got := findUncreatedSessionAllocation(sessions, "running-id"); got != nil {
		t.Fatalf("findUncreatedSessionAllocation() returned running session %v", got)
	}
	if got := findUncreatedSessionAllocation(sessions, "allocating-id"); got != sessions[2] {
		t.Fatalf("findUncreatedSessionAllocation() = %v, want allocating session", got)
	}
}

func TestStartSessionDryRunRedactsMountedModelRouting(t *testing.T) {
	const baseURL = "https://private-model-gateway.example"
	const endpointPath = "/private-model-endpoint"
	connection := &modelprovider.Connection{BaseURL: baseURL, EndpointPath: endpointPath}
	settings := &sessionsettings.SessionSettings{
		CompatibleAPISecretMounted: true,
		CodexConnection:            connection,
		ClaudeConnection:           connection,
		Pi: sessionsettings.PiConfig{
			Connection: connection,
			ModelsJSON: map[string]interface{}{
				"providers": map[string]interface{}{
					"ccplant": map[string]interface{}{"baseUrl": baseURL},
				},
			},
		},
	}
	preview, paths, err := redactSessionStartPreview(settings)
	require.NoError(t, err)
	data, err := json.Marshal(preview)
	require.NoError(t, err)
	require.NotContains(t, string(data), baseURL)
	require.NotContains(t, string(data), endpointPath)
	require.Contains(t, paths, "/pi/models_json/providers/ccplant/baseUrl")
	require.Contains(t, paths, "/claude_connection/endpoint_path")
	require.Contains(t, paths, "/codex_connection/endpoint_path")
}

func authenticateSessionFixture(c echo.Context) {
	az := auth.GetAuthorizationContext(c)
	u := az.User
	if u == nil {
		u = entities.NewUser(entities.UserID(az.PersonalScope.UserID), entities.UserTypeRegular, az.PersonalScope.UserID)
	}
	u.SetResolvedTeamIDs(az.TeamScope.Teams)
	c.Request().Header.Set("X-API-Key", "fixture")
	service := &MockAuthService{validateAPIKey: func(context.Context, string) (*entities.User, error) { return u, nil }}
	if err := auth.AuthMiddleware(&config.Config{}, service)(func(echo.Context) error { return nil })(c); err != nil {
		panic(err)
	}
}
