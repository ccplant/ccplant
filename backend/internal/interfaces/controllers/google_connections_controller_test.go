package controllers

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestValidateGoogleClaims(t *testing.T) {
	connection := googleConnection{HostedDomains: []string{"example.com"}, EmailDomains: []string{"example.com"}}
	require.NoError(t, validateGoogleClaims(connection, &googleClaims{Subject: "subject-1", Email: "user@example.com", EmailVerified: true, HostedDomain: "example.com"}))
	require.Error(t, validateGoogleClaims(connection, &googleClaims{Subject: "subject-1", Email: "user@other.test", EmailVerified: true, HostedDomain: "other.test"}))
	require.Error(t, validateGoogleClaims(connection, &googleClaims{Subject: "subject-1", Email: "user@example.com", HostedDomain: "example.com"}))
}

func TestGoogleAuthorizationURLUsesOIDCSecurityParameters(t *testing.T) {
	connection := googleConnection{OAuthClientID: "client-id", HostedDomains: []string{"example.com"}}
	state := googleOAuthState{ID: "state-id", CallbackURL: "https://ccplant.example/api/v1/auth/google-connections/callback", Nonce: "nonce", PKCEVerifier: "verifier"}
	authURL, err := url.Parse(googleAuthorizationURL(connection, state))
	require.NoError(t, err)
	require.Equal(t, "https://accounts.google.com/o/oauth2/v2/auth", authURL.Scheme+"://"+authURL.Host+authURL.Path)
	require.Equal(t, "openid email profile", authURL.Query().Get("scope"))
	require.Equal(t, "nonce", authURL.Query().Get("nonce"))
	require.Equal(t, "S256", authURL.Query().Get("code_challenge_method"))
	require.NotEmpty(t, authURL.Query().Get("code_challenge"))
	require.Equal(t, "example.com", authURL.Query().Get("hd"))
}

func TestGoogleIdentitySecretNameDoesNotExposeSubject(t *testing.T) {
	name := googleIdentitySecretName("connection", "sensitive-subject")
	require.NotContains(t, name, "sensitive-subject")
	require.Equal(t, name, googleIdentitySecretName("connection", "sensitive-subject"))
}

func TestGoogleLoginUsesApplicationUserIDFromLinkedPrincipal(t *testing.T) {
	t.Parallel()
	principals := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	principal, err := principals.getOrCreatePrincipal(context.Background(), "github:42")
	require.NoError(t, err)
	principal, err = principals.bindPrincipalToApplicationUser(context.Background(), "github:42", principal, "alice")
	require.NoError(t, err)
	require.Equal(t, "alice", applicationUserID(principal))

	reloaded, err := principals.loadPrincipal(context.Background(), "github:42")
	require.NoError(t, err)
	require.Equal(t, "alice", applicationUserID(reloaded))

	googleSessionUser := entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice@example.com")
	resolved, err := principals.loadPrincipalForUser(context.Background(), googleSessionUser)
	require.NoError(t, err)
	require.Equal(t, principal.ID, resolved.ID)
}

func TestGoogleConnectionLoginCreatesLinkedIdentity(t *testing.T) {
	t.Parallel()
	client := fake.NewSimpleClientset()
	principals := NewGitHubConnectionsController(client, "test", "https://service.example.com")
	controller := NewGoogleConnectionsController(client, "test", "https://service.example.com", true, principals)
	connection := googleConnection{ID: "workspace", Name: "Google Workspace", AllowUserCreation: true}
	claims := &googleClaims{
		Subject:       "subject-1",
		Email:         "alice@example.com",
		EmailVerified: true,
		Name:          "Alice",
		Picture:       "https://example.com/alice.png",
		HostedDomain:  "example.com",
	}

	principal, err := controller.resolveLoginPrincipal(context.Background(), googleLoginFixture(t, controller, connection, *claims))
	require.NoError(t, err)

	var identity googleIdentity
	_, err = principals.loadObject(context.Background(), googleIdentitySecretName(connection.ID, claims.Subject), &identity)
	require.NoError(t, err)
	require.Equal(t, principal.ID, identity.PrincipalID)
	require.Equal(t, connection.ID, identity.ConnectionID)
	require.Equal(t, claims.Email, identity.Email)
}

func TestCannotUnlinkGoogleConnectionUsedByCurrentLogin(t *testing.T) {
	t.Parallel()
	client := fake.NewSimpleClientset()
	principals := NewGitHubConnectionsController(client, "test", "https://service.example.com")
	controller := NewGoogleConnectionsController(client, "test", "https://service.example.com", true, principals)
	connection := googleConnection{ID: "workspace", Name: "Google Workspace", AllowUserCreation: true}
	claims := &googleClaims{Subject: "subject-1", Email: "alice@example.com", EmailVerified: true}
	principal, err := controller.resolveLoginPrincipal(context.Background(), googleLoginFixture(t, controller, connection, *claims))
	require.NoError(t, err)

	var identity googleIdentity
	_, err = principals.loadObject(context.Background(), googleIdentitySecretName(connection.ID, claims.Subject), &identity)
	require.NoError(t, err)

	e := echo.New()
	req := httptest.NewRequest(http.MethodDelete, "/users/me/google-identities/"+identity.ID, nil)
	ctx := e.NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("identity_id")
	ctx.SetParamValues(identity.ID)
	user := entities.NewUser(entities.UserID(principal.ID), entities.UserTypeRegular, claims.Email)
	user.SetPermissions([]entities.Permission{entities.PermissionGoogleIdentityUnlink})
	authenticateSecretRequest(t, ctx, user)
	auth.SetCredentialContext(ctx, &auth.CredentialContext{Kind: auth.CredentialKindAPIKey, Provider: "google", ConnectionID: connection.ID})

	err = controller.Unlink(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusConflict, httpErr.Code)
}

func TestApplicationUserIDFallsBackForExistingPrincipalRecords(t *testing.T) {
	t.Parallel()
	require.Equal(t, "local-user", applicationUserID(githubPrincipal{ID: "principal-id", InternalUserID: "internal:local-user"}))
	require.Equal(t, "principal-id", applicationUserID(githubPrincipal{ID: "principal-id", InternalUserID: "github:42"}))
}

func TestLoadPrincipalForUserBackfillsApplicationUserID(t *testing.T) {
	t.Parallel()
	principals := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	principal, err := principals.getOrCreatePrincipal(context.Background(), "internal:legacy-user")
	require.NoError(t, err)
	require.Empty(t, principal.ApplicationUserID)

	user := entities.NewUser(entities.UserID("legacy-user"), entities.UserTypeRegular, "legacy-user")
	loaded, err := principals.loadPrincipalForUser(context.Background(), user)
	require.NoError(t, err)
	require.Equal(t, "legacy-user", loaded.ApplicationUserID)
}

func googleLoginFixture(t *testing.T, c *GoogleConnectionsController, connection googleConnection, claims googleClaims) googleOAuthGrant {
	t.Helper()
	ctx := context.Background()
	connection.Enabled = true
	connection.AllowLogin = true
	connection.CreatedAt = time.Now().UTC()
	connection.UpdatedAt = connection.CreatedAt
	require.NoError(t, c.principals.createObject(ctx, googleConnectionSecretName(connection.ID), googleConnectionLabel, connection, nil))
	connection, _, _, err := c.loadConnection(ctx, connection.ID)
	require.NoError(t, err)
	state, err := c.createState(ctx, connection, "login", "", "", c.callbackURL, "")
	require.NoError(t, err)
	claims.Nonce = state.Nonce
	return googleOAuthGrant{request: ctx, state: state, connection: connection, claims: claims}
}

func TestGoogleOAuthGrantFences(t *testing.T) {
	client := fake.NewSimpleClientset()
	c := NewGoogleConnectionsController(client, "test", "https://fixture.example", true, NewGitHubConnectionsController(client, "test", ""))
	grant := googleLoginFixture(t, c, googleConnection{ID: "fixture", AllowUserCreation: true}, googleClaims{EmailVerified: true, Subject: "fixture-subject", Email: "user@example.invalid"})
	ctx := grant.request
	require.True(t, grant.matches(ctx, "login"))
	require.False(t, grant.matches(ctx, "link"))
	require.False(t, grant.matches(t.Context(), "login"))
	for i := range 5 {
		changed := grant
		switch i {
		case 0:
			changed.connection.ID = "other"
		case 1:
			changed.connection.UpdatedAt = changed.connection.UpdatedAt.Add(time.Second)
		case 2:
			changed.connection.Enabled = false
		case 3:
			changed.state.PrincipalID = "other"
		case 4:
			changed.state.ExpiresAt = time.Now().Add(-time.Minute)
		}
		_, err := c.resolveLoginPrincipal(ctx, changed)
		require.Error(t, err)
	}
	_, err := c.linkIdentity(ctx, grant, googleIdentity{ConnectionID: "foreign", PrincipalID: "other", Subject: grant.claims.Subject})
	require.Error(t, err)
	_, err = c.completeAuthorization(ctx, grant.state.ID, "fixture", "link")
	require.Error(t, err)
	require.NoError(t, client.CoreV1().Secrets("test").Delete(ctx, googleConnectionSecretName(grant.connection.ID), metav1.DeleteOptions{}))
	_, err = c.completeAuthorization(ctx, grant.state.ID, "fixture", "login")
	require.Error(t, err)
	_, err = c.OAuthStateMode(ctx, grant.state.ID)
	require.Error(t, err)
	_, err = c.resolveLoginPrincipal(ctx, grant)
	require.Error(t, err)
}

type googleFixtureExchange struct{ calls atomic.Int32 }

func (f *googleFixtureExchange) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls.Add(1)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"access_token":"fixture","id_token":"fixture"}`))}, nil
}

func TestGoogleOAuthConsumeBeforeExchange(t *testing.T) {
	ctx := t.Context()
	ring, err := kvstore.NewLocalKeyring("fixture", map[string]string{"fixture": base64.StdEncoding.EncodeToString(make([]byte, 32))})
	require.NoError(t, err)
	store, err := kvstore.NewEncryptedStore(newGitHubStateMachineStore(t), ring)
	require.NoError(t, err)
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	c := NewGoogleConnectionsController(client, "test", "https://fixture.invalid", true, NewGitHubConnectionsController(client, "test", ""))
	const env = "GOOGLE_OAUTH_FIXTURE_CLIENT_SECRET"
	t.Setenv(env, "fixture")
	transport := &googleFixtureExchange{}
	c.httpClient = &http.Client{Transport: transport}
	grant := googleLoginFixture(t, c, googleConnection{ID: "fixture", OAuthClientID: "fixture", SecretSource: "environment", SecretEnvironment: env}, googleClaims{Subject: "fixture", EmailVerified: true, Email: "user@example.invalid"})
	c.validateIDToken = func(context.Context, string, string) (*googleClaims, error) { return &grant.claims, nil }
	_, err = c.exchangeSecret(ctx, googleExchangeGrant{}, grant.connection)
	require.Error(t, err)
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := c.completeAuthorization(ctx, grant.state.ID, "fixture", "login"); results <- err }()
	}
	first, second := <-results, <-results
	require.NotEqual(t, first == nil, second == nil)
	require.EqualValues(t, 1, transport.calls.Load())
}

func TestGoogleUserCannotUnlinkForeignIdentity(t *testing.T) {
	client := fake.NewSimpleClientset()
	principals := NewGitHubConnectionsController(client, "test", "")
	c := NewGoogleConnectionsController(client, "test", "https://fixture.invalid", true, principals)
	grant := googleLoginFixture(t, c, googleConnection{ID: "fixture", AllowUserCreation: true}, googleClaims{Subject: "fixture", Email: "fixture@example.invalid", EmailVerified: true})
	_, err := c.resolveLoginPrincipal(grant.request, grant)
	require.NoError(t, err)
	foreign := entities.NewUser("other", entities.UserTypeRegular, "other@example.invalid")
	foreign.SetPermissions([]entities.Permission{entities.PermissionGoogleIdentityUnlink})
	_, err = principals.getOrCreatePrincipalForUser(t.Context(), foreign)
	require.NoError(t, err)
	identities, err := c.listIdentities(t.Context())
	require.NoError(t, err)
	require.Len(t, identities, 1)
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodDelete, "/", nil), httptest.NewRecorder())
	ctx.SetParamNames("identity_id")
	ctx.SetParamValues(identities[0].ID)
	authenticateSecretRequest(t, ctx, foreign)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, c.Unlink(ctx), &httpErr)
	require.Equal(t, http.StatusNotFound, httpErr.Code)
	after, err := c.listIdentities(t.Context())
	require.NoError(t, err)
	require.Equal(t, identities, after)
}
