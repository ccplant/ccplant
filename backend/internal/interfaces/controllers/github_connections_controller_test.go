package controllers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestCreateConnectionRequiresEncryptedKVForStoredSecret(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	body := map[string]any{
		"name": "corp", "base_url": "https://github.example.com", "api_url": "https://github.example.com/api/v3", "oauth_client_id": "client",
		"oauth_client_secret": map[string]any{"source": "encrypted", "value": "secret"},
	}
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/admin/github-connections", bytes.NewReader(payload))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	err = controller.Create(githubTestRoute(t, e.NewContext(req, recorder), entities.PermissionGitHubCreate, ""))
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code)
}

func TestCreateConnectionStoresSecretWithKubernetesBackend(t *testing.T) {
	t.Parallel()
	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "", true)
	body := map[string]any{
		"name": "corp", "base_url": "https://github.example.com", "api_url": "https://github.example.com/api/v3", "oauth_client_id": "client",
		"oauth_client_secret": map[string]any{"source": "encrypted", "value": "super-sensitive-value"},
	}
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/admin/github-connections", bytes.NewReader(payload))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	require.NoError(t, controller.Create(githubTestRoute(t, e.NewContext(req, recorder), entities.PermissionGitHubCreate, "")))
	require.Equal(t, http.StatusCreated, recorder.Code)

	connections, err := client.CoreV1().Secrets("test").List(context.Background(), metav1.ListOptions{LabelSelector: githubConnectionLabel + "=true"})
	require.NoError(t, err)
	require.Len(t, connections.Items, 1)
	require.Equal(t, "super-sensitive-value", string(connections.Items[0].Data["client_secret"]))
	require.NotContains(t, string(connections.Items[0].Data["record.json"]), "super-sensitive-value")
}

func TestCreateGitHubAppUserConnectionUsesOfflineAccessWithoutReturningSecrets(t *testing.T) {
	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "", true)
	body := map[string]any{
		"name": "personal PRs", "auth_type": githubAuthTypeGitHubAppUser,
		"base_url": "https://github.com", "api_url": "https://api.github.com", "oauth_client_id": "client",
		"oauth_scope": "repo read:org", "oauth_client_secret": map[string]any{"source": "encrypted", "value": "client-secret"},
	}
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/admin/github-connections", bytes.NewReader(payload))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	require.NoError(t, controller.Create(githubTestRoute(t, e.NewContext(req, recorder), entities.PermissionGitHubCreate, "")))
	require.Equal(t, http.StatusCreated, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"auth_type":"github_app_user"`)
	require.Contains(t, recorder.Body.String(), `"oauth_scope":"offline_access"`)
	require.NotContains(t, recorder.Body.String(), "client-secret")

	connections, err := client.CoreV1().Secrets("test").List(context.Background(), metav1.ListOptions{LabelSelector: githubConnectionLabel + "=true"})
	require.NoError(t, err)
	require.Len(t, connections.Items, 1)
	var stored githubConnection
	require.NoError(t, json.Unmarshal(connections.Items[0].Data["record.json"], &stored))
	require.Equal(t, githubAuthTypeGitHubAppUser, stored.AuthType)
	require.Equal(t, "offline_access", stored.OAuthScope)
}

func TestGitHubAppUserLoginAuthorizationRequestsOfflineAccess(t *testing.T) {
	t.Setenv("OAUTH_ALLOWED_REDIRECT_URIS", "https://ui.example.test/api/v1/auth/github-connections/callback")
	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "", true)
	connection := githubConnection{
		ID: "app-user", Name: "Personal PRs", AuthType: githubAuthTypeGitHubAppUser,
		BaseURL: "https://github.com", APIURL: "https://api.github.com", OAuthClientID: "client",
		OAuthScope: "repo", SecretSource: "encrypted", Enabled: true,
	}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "client-secret", ""))

	payload := []byte(`{"connection_id":"app-user","callback_url":"https://ui.example.test/api/v1/auth/github-connections/callback"}`)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/github-connections/login", bytes.NewReader(payload))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	require.NoError(t, controller.StartLogin(e.NewContext(req, recorder)))
	require.Equal(t, http.StatusOK, recorder.Code)
	var response map[string]string
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	authorizationURL, err := url.Parse(response["auth_url"])
	require.NoError(t, err)
	require.Equal(t, "offline_access", authorizationURL.Query().Get("scope"))
	require.NotContains(t, authorizationURL.Query().Get("scope"), "repo")
}

func TestGitHubConnectionTestMode(t *testing.T) {
	var logs bytes.Buffer
	output := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(output) })
	for _, baseURL := range []string{"https://github.com", "https://ghes.example.com"} {
		t.Run(baseURL, func(t *testing.T) {
			logs.Reset()
			controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
			apiURL := baseURL + "/api/v3"
			if baseURL == "https://github.com" {
				apiURL = "https://api.github.com"
			}
			connection := githubConnection{ID: "fixture", BaseURL: baseURL, APIURL: apiURL, Enabled: true, TestMode: true, Organizations: []string{"example-org"}}
			require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))

			e := echo.New()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"connection_id":"fixture"}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			recorder := httptest.NewRecorder()
			ctx := e.NewContext(req, recorder)
			require.ErrorContains(t, controller.StartLink(ctx), "authentication required")
			user := entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice")
			ctx.Set("internal_user", user)
			require.NoError(t, controller.StartLink(githubTestRoute(t, ctx, entities.PermissionGitHubIdentityLink, "")))
			require.JSONEq(t, `{"test_mode":true}`, recorder.Body.String())
			loginReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"connection_id":"fixture"}`))
			loginReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			loginResponse := httptest.NewRecorder()
			require.NoError(t, controller.StartLogin(e.NewContext(loginReq, loginResponse)))
			require.JSONEq(t, `{"test_mode":true}`, loginResponse.Body.String())
			require.Empty(t, loginResponse.Header().Values(echo.HeaderSetCookie))

			token, err := controller.ResolveAccessToken(githubTestUse(t, user), user, connection.ID)
			require.NoError(t, err)
			base, api, sessionToken, err := controller.ResolveSessionConnection(githubTestUse(t, user), connection.ID, token)
			require.NoError(t, err)
			require.Equal(t, baseURL, base)
			require.Equal(t, apiURL, api)
			require.Equal(t, githubConnectionTestToken, sessionToken)

			lease, _, matched, err := controller.IssueBrokerLeaseForRepositories(githubTestUse(t, nil), "fixture-session", connection.ID, "example-org", "example-org/repo", nil, user)
			require.NoError(t, err)
			require.True(t, matched)
			credentialRequest := httptest.NewRequest(http.MethodGet, "/", nil)
			credentialRequest.Header.Set(echo.HeaderAuthorization, "Bearer "+lease)
			credentialResponse := httptest.NewRecorder()
			broker := e.NewContext(credentialRequest, credentialResponse)
			broker.SetParamNames("sessionId")
			broker.SetParamValues("fixture-session")
			require.NoError(t, controller.BrokerCredentials(broker))
			require.JSONEq(t, `{"username":"x-access-token","token":"ccplant-e2e-dummy-token"}`, credentialResponse.Body.String())

			connection.TestMode = false
			secrets := controller.client.CoreV1().Secrets(controller.namespace)
			stored, err := secrets.Get(context.Background(), connectionSecretName(connection.ID), metav1.GetOptions{})
			require.NoError(t, err)
			stored.ResourceVersion = "1"
			_, err = secrets.Update(context.Background(), stored, metav1.UpdateOptions{})
			require.NoError(t, err)
			require.NoError(t, controller.saveConnection(context.Background(), connection, "", stored.ResourceVersion))
			var brokerError *echo.HTTPError
			require.ErrorAs(t, controller.BrokerCredentials(broker), &brokerError)
			require.Equal(t, http.StatusForbidden, brokerError.Code)
			require.Contains(t, logs.String(), "[GITHUB_CONNECTION_TEST] Simulated GitHub authentication succeeded")
			require.Contains(t, logs.String(), "[GITHUB_CONNECTION_TEST] Dummy repository token selected")
			require.NotContains(t, logs.String(), githubConnectionTestToken)

		})
	}
}

func TestNormalizeGitHubURL(t *testing.T) {
	t.Parallel()

	got, err := normalizeGitHubURL(" https://github.example.com/api/v3/ ")
	require.NoError(t, err)
	require.Equal(t, "https://github.example.com/api/v3", got)

	for _, raw := range []string{"http://github.example.com", "https://user@example.com", "https://example.com?q=x", "//example.com"} {
		_, err := normalizeGitHubURL(raw)
		require.Error(t, err, raw)
	}
}

func TestValidateGitHubSecret(t *testing.T) {
	t.Parallel()
	require.NoError(t, validateGitHubSecret("encrypted", "secret", ""))
	require.NoError(t, validateGitHubSecret("environment", "", "GITHUB_OAUTH_CORP_CLIENT_SECRET"))
	require.Error(t, validateGitHubSecret("encrypted", "", ""))
	require.Error(t, validateGitHubSecret("environment", "", "DATABASE_PASSWORD"))
}

func TestGitHubAppPrivateKeyAndBrokerRefresh(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pemValue := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})

	var installationCalls, tokenCalls int
	githubAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/payments/installation":
			installationCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 99})
		case "/api/v3/repos/acme/shared/installation":
			installationCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 99})
		case "/api/v3/repos/acme/generated-one/installation":
			installationCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 99})
		case "/api/v3/app/installations/99/access_tokens":
			tokenCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "installation-token", "expires_at": time.Now().UTC().Add(time.Hour)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer githubAPI.Close()

	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "", true)
	connection := githubConnection{ID: "connection-1", Name: "GitHub", BaseURL: githubAPI.URL, APIURL: githubAPI.URL, Enabled: true, Organizations: []string{"acme"}, GitHubApp: &githubAppConfiguration{AppID: 123}}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))
	_, _, resourceVersion, err := controller.loadConnection(context.Background(), connection.ID)
	require.NoError(t, err)
	require.NoError(t, controller.saveGitHubAppPrivateKey(context.Background(), connection, pemValue, resourceVersion))

	lease, connectionID, matched, err := controller.IssueBrokerLeaseForRepositories(githubTestUse(t, nil), "session-1", "", "acme", "acme/payments", []string{"acme/shared", "acme/generated-[a-z]+"}, nil)
	require.NoError(t, err)
	require.True(t, matched)
	require.Equal(t, connection.ID, connectionID)
	require.NotEmpty(t, lease)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-1/github-credentials", nil)
	req.Header.Set("Authorization", "Bearer "+lease)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(req, recorder)
	ctx.SetPath("/internal/sessions/:sessionId/github-credentials")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-1")
	require.NoError(t, controller.BrokerCredentials(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), "installation-token")
	require.Equal(t, 1, installationCalls)
	require.Equal(t, 1, tokenCalls)

	sharedReq := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-1/github-credentials?repository=acme%2Fshared", nil)
	sharedReq.Header.Set("Authorization", "Bearer "+lease)
	sharedRecorder := httptest.NewRecorder()
	sharedCtx := e.NewContext(sharedReq, sharedRecorder)
	sharedCtx.SetPath("/internal/sessions/:sessionId/github-credentials")
	sharedCtx.SetParamNames("sessionId")
	sharedCtx.SetParamValues("session-1")
	require.NoError(t, controller.BrokerCredentials(sharedCtx))
	require.Equal(t, http.StatusOK, sharedRecorder.Code)

	regexReq := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-1/github-credentials?repository=acme%2Fgenerated-one", nil)
	regexReq.Header.Set("Authorization", "Bearer "+lease)
	regexRecorder := httptest.NewRecorder()
	regexCtx := e.NewContext(regexReq, regexRecorder)
	regexCtx.SetPath("/internal/sessions/:sessionId/github-credentials")
	regexCtx.SetParamNames("sessionId")
	regexCtx.SetParamValues("session-1")
	require.NoError(t, controller.BrokerCredentials(regexCtx))
	require.Equal(t, http.StatusOK, regexRecorder.Code)
	require.Equal(t, 3, installationCalls)
	require.Equal(t, 3, tokenCalls)

	dynamicLease, connectionID, matched, err := controller.IssueBrokerLeaseForRepositories(githubTestUse(t, nil), "session-dynamic", "", "", "", []string{"acme/shared"}, nil)
	require.NoError(t, err)
	require.True(t, matched)
	require.Empty(t, connectionID)
	require.NotEmpty(t, dynamicLease)

	dynamicReq := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-dynamic/github-credentials?repository=acme%2Fshared", nil)
	dynamicReq.Header.Set("Authorization", "Bearer "+dynamicLease)
	dynamicRecorder := httptest.NewRecorder()
	dynamicCtx := e.NewContext(dynamicReq, dynamicRecorder)
	dynamicCtx.SetPath("/internal/sessions/:sessionId/github-credentials")
	dynamicCtx.SetParamNames("sessionId")
	dynamicCtx.SetParamValues("session-dynamic")
	require.NoError(t, controller.BrokerCredentials(dynamicCtx))
	require.Equal(t, http.StatusOK, dynamicRecorder.Code)

	boundLease, connectionID, matched, err := controller.IssueBrokerLeaseForRepositories(githubTestUse(t, nil), "session-bound", connection.ID, "", "", []string{"acme/shared"}, nil)
	require.NoError(t, err)
	require.True(t, matched)
	require.Equal(t, connection.ID, connectionID)
	require.NotEmpty(t, boundLease)

	boundReq := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-bound/github-credentials?repository=acme%2Fshared", nil)
	boundReq.Header.Set("Authorization", "Bearer "+boundLease)
	boundRecorder := httptest.NewRecorder()
	boundCtx := e.NewContext(boundReq, boundRecorder)
	boundCtx.SetPath("/internal/sessions/:sessionId/github-credentials")
	boundCtx.SetParamNames("sessionId")
	boundCtx.SetParamValues("session-bound")
	require.NoError(t, controller.BrokerCredentials(boundCtx))
	require.Equal(t, http.StatusOK, boundRecorder.Code)

	boundPrimaryLease, connectionID, matched, err := controller.IssueBrokerLeaseForRepositories(githubTestUse(t, nil), "session-bound-primary", connection.ID, "acme", "acme/payments", nil, nil)
	require.NoError(t, err)
	require.True(t, matched)
	require.Equal(t, connection.ID, connectionID)
	require.NotEmpty(t, boundPrimaryLease)

	dynamicDeniedReq := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-dynamic/github-credentials?repository=acme%2Fsecret", nil)
	dynamicDeniedReq.Header.Set("Authorization", "Bearer "+dynamicLease)
	dynamicDeniedCtx := e.NewContext(dynamicDeniedReq, httptest.NewRecorder())
	dynamicDeniedCtx.SetPath("/internal/sessions/:sessionId/github-credentials")
	dynamicDeniedCtx.SetParamNames("sessionId")
	dynamicDeniedCtx.SetParamValues("session-dynamic")
	err = controller.BrokerCredentials(dynamicDeniedCtx)
	var deniedHTTPError *echo.HTTPError
	require.ErrorAs(t, err, &deniedHTTPError)
	require.Equal(t, http.StatusForbidden, deniedHTTPError.Code)

	deniedReq := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-1/github-credentials?repository=acme%2Fsecret", nil)
	deniedReq.Header.Set("Authorization", "Bearer "+lease)
	deniedCtx := e.NewContext(deniedReq, httptest.NewRecorder())
	deniedCtx.SetPath("/internal/sessions/:sessionId/github-credentials")
	deniedCtx.SetParamNames("sessionId")
	deniedCtx.SetParamValues("session-1")
	err = controller.BrokerCredentials(deniedCtx)
	require.ErrorAs(t, err, &deniedHTTPError)
	require.Equal(t, http.StatusForbidden, deniedHTTPError.Code)

	broadLease, _, matched, err := controller.IssueBrokerLeaseForRepositories(githubTestUse(t, nil), "session-2", "", "acme", "acme/payments", []string{".*"}, nil)
	require.NoError(t, err)
	require.True(t, matched)
	otherOrgReq := httptest.NewRequest(http.MethodGet, "/internal/sessions/session-2/github-credentials?repository=other%2Fsecret", nil)
	otherOrgReq.Header.Set("Authorization", "Bearer "+broadLease)
	otherOrgCtx := e.NewContext(otherOrgReq, httptest.NewRecorder())
	otherOrgCtx.SetPath("/internal/sessions/:sessionId/github-credentials")
	otherOrgCtx.SetParamNames("sessionId")
	otherOrgCtx.SetParamValues("session-2")
	err = controller.BrokerCredentials(otherOrgCtx)
	require.ErrorAs(t, err, &deniedHTTPError)
	require.Equal(t, http.StatusForbidden, deniedHTTPError.Code)

	leaseSecret, err := client.CoreV1().Secrets("test").Get(context.Background(), brokerLeaseSecretName(lease), metav1.GetOptions{})
	require.NoError(t, err)
	_, err = client.CoreV1().Secrets("test").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "delivery-record", Labels: map[string]string{
			"agentapi.proxy/webhook-delivery":     "true",
			"agentapi.ccplant.io/session-id-hash": shortHash("session-1"),
		}},
		Data: leaseSecret.Data,
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	client.ClearActions()
	require.NoError(t, controller.RevokeBrokerLeases(&githubRevocation{context.Background(), "session-1"}, "session-1"))
	require.NotEmpty(t, client.Actions())
	query, ok := client.Actions()[0].(k8stesting.ListAction)
	require.True(t, ok)
	require.Equal(t, "agentapi.ccplant.io/github-broker-lease=true,agentapi.ccplant.io/session-id-hash="+shortHash("session-1"), query.GetListRestrictions().Labels.String())
	_, err = client.CoreV1().Secrets("test").Get(context.Background(), "delivery-record", metav1.GetOptions{})
	require.NoError(t, err)
	_, err = client.CoreV1().Secrets("test").Get(context.Background(), brokerLeaseSecretName(broadLease), metav1.GetOptions{})
	require.NoError(t, err)
	recorder = httptest.NewRecorder()
	ctx = e.NewContext(req, recorder)
	ctx.SetPath("/internal/sessions/:sessionId/github-credentials")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-1")
	err = controller.BrokerCredentials(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusUnauthorized, httpErr.Code)

	stored, err := client.CoreV1().Secrets("test").Get(context.Background(), connectionSecretName(connection.ID), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, pemValue, stored.Data[githubAppPrivateKeyKey])
	require.NotContains(t, string(stored.Data["record.json"]), string(pemValue))
}

func TestNormalizeRepositoryPatterns(t *testing.T) {
	t.Parallel()

	got, err := normalizeRepositoryPatterns([]string{"acme/exact", " ^acme/service-[a-z]+$ "})
	require.NoError(t, err)
	require.Equal(t, []string{"acme/exact", "^acme/service-[a-z]+$"}, got)
	lease := githubBrokerLease{Repositories: prefixedRepositoryPatterns(got)}
	require.True(t, repositoryAllowedByLease("ACME/service-api", lease))
	require.False(t, repositoryAllowedByLease("acme/service-123", lease))

	for _, rule := range []string{"[", "(invalid"} {
		_, err := normalizeRepositoryPatterns([]string{rule})
		require.Error(t, err, rule)
	}
}

func TestBrokerCredentialsPreferAutomaticallySelectedLinkedPersonalConnectionToken(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "", true)
	connection := githubConnection{ID: "personal-connection", Name: "Personal connection", Enabled: true, BaseURL: "https://github.example.com", APIURL: "https://api.github.example.com", Organizations: []string{"acme"}}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))

	user := entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "internal:alice")
	require.NoError(t, err)
	_, err = controller.linkIdentity(context.Background(), githubIdentity{ID: "identity-personal", PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: 42, Login: "alice"}, "personal-token", nil)
	require.NoError(t, err)

	lease, connectionID, matched, err := controller.IssueBrokerLeaseForRepositories(githubTestUse(t, nil), "personal-session", "", "acme", "acme/repo", nil, user)
	require.NoError(t, err)
	require.True(t, matched)
	require.Equal(t, connection.ID, connectionID)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/sessions/personal-session/github-credentials", nil)
	req.Header.Set("Authorization", "Bearer "+lease)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(req, recorder)
	ctx.SetPath("/internal/sessions/:sessionId/github-credentials")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("personal-session")
	require.NoError(t, controller.BrokerCredentials(ctx))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"username":"x-access-token","token":"personal-token"}`, recorder.Body.String())
}

func TestValidateGitHubAppPrivateKey(t *testing.T) {
	t.Parallel()
	require.Error(t, validateGitHubAppPrivateKey([]byte("not pem")))
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	value := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	require.NoError(t, validateGitHubAppPrivateKey(value))
}

func TestPrincipalIsStableAndRandom(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")

	first, err := controller.getOrCreatePrincipal(context.Background(), "alice")
	require.NoError(t, err)
	second, err := controller.getOrCreatePrincipal(context.Background(), "alice")
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.NotEqual(t, "alice", first.ID)
}

func TestDeletePrincipalDeletesLinkedIdentities(t *testing.T) {
	t.Parallel()
	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "https://service.example.com")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "github-connection:public:42")
	require.NoError(t, err)
	_, err = controller.linkIdentity(context.Background(), githubIdentity{
		ID: "identity-1", PrincipalID: principal.ID, ConnectionID: "public", GitHubUserID: 42, Login: "alice",
	}, "token", nil)
	require.NoError(t, err)

	e := echo.New()
	req := httptest.NewRequest(http.MethodDelete, "/admin/principals/"+principal.ID, nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetPath("/admin/principals/:principalId")
	ctx.SetParamNames("principalId")
	ctx.SetParamValues(principal.ID)
	ctx.Set("internal_user", entities.NewUser(entities.UserID(principal.ID), entities.UserTypeGitHub, "alice"))
	require.NoError(t, controller.DeletePrincipal(githubTestRoute(t, ctx, entities.PermissionGitHubPrincipalDelete, "principalId")))
	require.Equal(t, http.StatusNoContent, rec.Code)

	_, err = controller.loadPrincipal(context.Background(), principal.InternalUserID)
	require.True(t, apierrors.IsNotFound(err))
	var identity githubIdentity
	_, err = controller.loadObject(context.Background(), identitySecretName("public", 42), &identity)
	require.True(t, apierrors.IsNotFound(err))
}

func TestDeletePrincipalReturnsNotFound(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	e := echo.New()
	ctx := e.NewContext(httptest.NewRequest(http.MethodDelete, "/admin/principals/missing", nil), httptest.NewRecorder())
	ctx.SetParamNames("principalId")
	ctx.SetParamValues("missing")
	err := controller.DeletePrincipal(githubTestRoute(t, ctx, entities.PermissionGitHubPrincipalDelete, "principalId"))
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusNotFound, httpErr.Code)
}

func TestDeletePrincipalWithEncryptedLibSQL(t *testing.T) {
	t.Parallel()
	backend, err := kvstore.NewLibSQLStore(context.Background(), "file://"+filepath.Join(t.TempDir(), "principals.db"), "")
	require.NoError(t, err)
	key := make([]byte, 32)
	_, err = rand.Read(key)
	require.NoError(t, err)
	keyring, err := kvstore.NewLocalKeyring("current", map[string]string{"current": base64.StdEncoding.EncodeToString(key)})
	require.NoError(t, err)
	store, err := kvstore.NewEncryptedStore(backend, keyring)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	controller := NewGitHubConnectionsController(client, "test", "https://service.example.com", true)
	principal, err := controller.getOrCreatePrincipal(context.Background(), "github-connection:public:42")
	require.NoError(t, err)
	_, err = controller.linkIdentity(context.Background(), githubIdentity{
		ID: "identity-1", PrincipalID: principal.ID, ConnectionID: "public", GitHubUserID: 42, Login: "alice",
	}, "token", nil)
	require.NoError(t, err)

	e := echo.New()
	ctx := e.NewContext(httptest.NewRequest(http.MethodDelete, "/admin/principals/"+principal.ID, nil), httptest.NewRecorder())
	ctx.SetParamNames("principalId")
	ctx.SetParamValues(principal.ID)
	require.NoError(t, controller.DeletePrincipal(githubTestRoute(t, ctx, entities.PermissionGitHubPrincipalDelete, "principalId")))
	_, err = controller.loadPrincipal(context.Background(), principal.InternalUserID)
	require.True(t, apierrors.IsNotFound(err))
}

func TestRepairPrincipalClearsApplicationUserIDAndAttachesIdentity(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	connection := githubConnection{ID: "public", Name: "GitHub", BaseURL: "https://github.com", APIURL: "https://api.github.com"}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "secret", ""))
	principal, err := controller.getOrCreatePrincipal(context.Background(), "github-connection:public:1")
	require.NoError(t, err)
	principal, err = controller.bindPrincipalToApplicationUser(context.Background(), principal.InternalUserID, principal, "obsolete-user")
	require.NoError(t, err)

	body := `{"clear_application_user_id":true,"identities":[{"connection_id":"public","github_user_id":42,"login":"alice"}]}`
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/admin/principals/"+principal.ID+"/repair", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("principalId")
	ctx.SetParamValues(principal.ID)
	require.NoError(t, controller.RepairPrincipal(githubTestRoute(t, ctx, entities.PermissionGitHubPrincipalRepair, "principalId")))
	require.Equal(t, http.StatusOK, rec.Code)

	repaired, err := controller.loadPrincipal(context.Background(), principal.InternalUserID)
	require.NoError(t, err)
	require.Empty(t, repaired.ApplicationUserID)
	var identity githubIdentity
	_, err = controller.loadObject(context.Background(), identitySecretName("public", 42), &identity)
	require.NoError(t, err)
	require.Equal(t, principal.ID, identity.PrincipalID)
	require.Equal(t, "alice", identity.Login)
}

func TestRepairPrincipalRequiresExplicitIdentityReassignment(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	connection := githubConnection{ID: "public", Name: "GitHub", BaseURL: "https://github.com", APIURL: "https://api.github.com"}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "secret", ""))
	target, err := controller.getOrCreatePrincipal(context.Background(), "github:1")
	require.NoError(t, err)
	source, err := controller.getOrCreatePrincipal(context.Background(), "github:2")
	require.NoError(t, err)
	_, err = controller.linkIdentity(context.Background(), githubIdentity{ID: "identity", PrincipalID: source.ID, ConnectionID: "public", GitHubUserID: 42, Login: "alice"}, "token", nil)
	require.NoError(t, err)

	body := `{"identities":[{"connection_id":"public","github_user_id":42}]}`
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/admin/principals/"+target.ID+"/repair", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx := e.NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("principalId")
	ctx.SetParamValues(target.ID)
	err = controller.RepairPrincipal(githubTestRoute(t, ctx, entities.PermissionGitHubPrincipalRepair, "principalId"))
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusConflict, httpErr.Code)
}

func TestLegacyGitHubLoginResolvesStablePrincipalID(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	first, err := controller.ResolvePrincipalIDForGitHubUser(context.Background(), 42)
	require.NoError(t, err)
	second, err := controller.ResolvePrincipalIDForGitHubUser(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, first, second)
	require.NotEqual(t, "alice", first)
}

func TestConcurrentLegacyGitHubLoginKeepsFirstBinding(t *testing.T) {
	t.Parallel()
	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "")
	principal, err := controller.getOrCreatePrincipal(t.Context(), "github:42")
	require.NoError(t, err)
	updates := 0
	client.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		updates++
		// The concurrent login commits between the read and the update.
		secret := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).DeepCopy()
		principal.ApplicationUserID = "first-login"
		data, err := json.Marshal(principal)
		require.NoError(t, err)
		secret.Data["record.json"] = data
		require.NoError(t, client.Tracker().Update(a.GetResource(), secret, "test"))
		return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), secret.Name, nil)
	})
	got, err := controller.ResolveApplicationUserIDForGitHubUser(t.Context(), 42, "renamed")
	require.NoError(t, err)
	require.Equal(t, "first-login", got)
	require.Equal(t, 1, updates)
}

func TestLegacyGitHubLoginUsesLoginAsApplicationUserID(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")

	first, err := controller.ResolveApplicationUserIDForGitHubUser(context.Background(), 42, "alice")
	require.NoError(t, err)
	second, err := controller.ResolveApplicationUserIDForGitHubUser(context.Background(), 42, "alice-renamed")
	require.NoError(t, err)
	require.Equal(t, "alice", first)
	require.Equal(t, first, second, "the personal resource owner must remain stable after a GitHub login rename")
}

func TestConnectedGitHubLoginUsesLinkedApplicationUserID(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	connection := githubConnection{ID: "public", Name: "GitHub", BaseURL: "https://github.com", APIURL: "https://api.github.com"}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "client-secret", ""))
	principal, err := controller.getOrCreatePrincipal(context.Background(), "github-connection:public:42")
	require.NoError(t, err)
	_, err = controller.linkIdentity(context.Background(), githubIdentity{
		ID: "identity-1", PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: 42, Login: "alice",
	}, "token", nil)
	require.NoError(t, err)

	got, err := controller.ResolveApplicationUserIDForGitHubUser(context.Background(), 42, "alice")
	require.NoError(t, err)
	require.Equal(t, principal.ID, got)
}

func TestGitHubConnectionCredentialIsBoundToConnection(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com", true)
	connection := githubConnection{ID: "ghec", Name: "GHEC", BaseURL: "https://github.com", APIURL: "https://api.github.com", Enabled: true, SecretSource: "encrypted"}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "ghec-client-secret", ""))

	credential, err := controller.IssueGitHubConnectionCredential(context.Background(), connection.ID, "ghec-access-token")
	require.NoError(t, err)
	require.NotContains(t, credential, "ghec-access-token")

	resolved, err := controller.ResolveGitHubConnectionCredential(context.Background(), credential)
	require.NoError(t, err)
	require.Equal(t, connection.ID, resolved.ConnectionID)
	require.Equal(t, connection.APIURL, resolved.APIURL)
	require.Equal(t, "ghec-access-token", resolved.AccessToken)

	tamperedConnection := githubConnection{ID: "ghes", Name: "GHES", BaseURL: "https://ghes.example.com", APIURL: "https://ghes.example.com/api/v3", Enabled: true, SecretSource: "encrypted"}
	require.NoError(t, controller.saveConnection(context.Background(), tamperedConnection, "ghes-client-secret", ""))
	tampered := strings.Replace(credential, "Z2hlYw", "Z2hlcw", 1)
	_, err = controller.ResolveGitHubConnectionCredential(context.Background(), tampered)
	require.Error(t, err)
}

func TestBuiltInTeamRequestsUseConfiguredEnterpriseAPIURL(t *testing.T) {
	t.Parallel()
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.RequestURI())
		require.Equal(t, "Bearer enterprise-token", r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/v3/user/teams":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"slug":         "platform",
				"name":         "Platform",
				"organization": map[string]any{"login": "acme"},
			}})
		case "/api/v3/orgs/acme/teams/platform/members":
			_ = json.NewEncoder(w).Encode([]githubOAuthUser{{ID: 42, Login: "alice"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	controller.httpClient = server.Client()
	controller.SetBuiltInAPIURL(server.URL + "/api/v3/")

	teams, err := controller.FetchBuiltInTeams(context.Background(), "enterprise-token")
	require.NoError(t, err)
	require.Equal(t, []auth.GitHubTeamMembership{{Organization: "acme", TeamSlug: "platform", TeamName: "Platform"}}, teams)

	members, err := controller.FetchExternalTeamMembers(context.Background(), "principal-1", entities.ExternalTeamBinding{Organization: "acme", TeamSlug: "platform"}, "enterprise-token")
	require.NoError(t, err)
	require.Len(t, members, 1)
	require.Equal(t, int64(42), members[0].GitHubUserID)
	require.Equal(t, []string{
		"/api/v3/user/teams?per_page=100&page=1",
		"/api/v3/orgs/acme/teams/platform/members?role=all&per_page=100&page=1",
	}, requested)
}

func TestResolveLoginPrincipalUsesLinkedPrincipalID(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "github:1")
	require.NoError(t, err)
	connection := githubConnection{ID: "enterprise", BaseURL: "https://github.example.com", APIURL: "https://github.example.com/api/v3"}
	identity := githubIdentity{ID: "identity-1", PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: 42, Login: "alice-enterprise"}
	_, err = controller.linkIdentity(context.Background(), identity, "token", nil)
	require.NoError(t, err)

	resolved, err := controller.resolveLoginPrincipal(context.Background(), connection, githubOAuthUser{ID: 42, Login: "alice-enterprise"}, "token", nil)
	require.NoError(t, err)
	require.Equal(t, principal.ID, resolved.ID)
}

func TestConnectionLoginCreatesLinkedIdentity(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	connection := githubConnection{
		ID:                "enterprise",
		Name:              "Enterprise GitHub",
		BaseURL:           "https://github.example.com",
		APIURL:            "https://github.example.com/api/v3",
		AllowUserCreation: true,
	}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))

	principal, created, err := controller.resolveLoginPrincipalWithCreated(
		context.Background(),
		connection,
		githubOAuthUser{ID: 42, Login: "alice", AvatarURL: "https://github.example.com/alice.png"},
		"access-token",
		nil,
	)
	require.NoError(t, err)
	require.True(t, created)

	var identity githubIdentity
	_, err = controller.loadObject(context.Background(), identitySecretName(connection.ID, 42), &identity)
	require.NoError(t, err)
	require.Equal(t, principal.ID, identity.PrincipalID)
	require.Equal(t, connection.ID, identity.ConnectionID)
	require.Equal(t, "alice", identity.Login)
}

func TestCannotUnlinkConnectionUsedByCurrentLogin(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	connection := githubConnection{ID: "enterprise", Name: "Enterprise GitHub", AllowUserCreation: true}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))
	principal, _, err := controller.resolveLoginPrincipalWithCreated(context.Background(), connection, githubOAuthUser{ID: 42, Login: "alice"}, "access-token", nil)
	require.NoError(t, err)

	var identity githubIdentity
	_, err = controller.loadObject(context.Background(), identitySecretName(connection.ID, 42), &identity)
	require.NoError(t, err)

	e := echo.New()
	req := httptest.NewRequest(http.MethodDelete, "/users/me/github-identities/"+identity.ID, nil)
	ctx := e.NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("identity_id")
	ctx.SetParamValues(identity.ID)
	ctx.Set("internal_user", entities.NewUser(entities.UserID(principal.ID), entities.UserTypeRegular, "alice"))
	githubTestRoute(t, ctx, entities.PermissionGitHubIdentityUnlink, "identity_id")
	auth.SetCredentialContext(ctx, &auth.CredentialContext{Kind: auth.CredentialKindGitHub, ConnectionID: connection.ID})

	err = controller.Unlink(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusConflict, httpErr.Code)
}

func TestResolveLoginPrincipalLinksExistingBuiltInGHESPrincipal(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	controller.SetBuiltInAPIURL("https://github.example.com/api/v3")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "github:42")
	require.NoError(t, err)
	connection := githubConnection{ID: "enterprise", BaseURL: "https://github.example.com", APIURL: "https://github.example.com/api/v3"}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))

	resolved, err := controller.resolveLoginPrincipal(context.Background(), connection, githubOAuthUser{ID: 42, Login: "alice"}, "token", nil)
	require.NoError(t, err)
	require.Equal(t, principal.ID, resolved.ID)

	var identity githubIdentity
	_, err = controller.loadObject(context.Background(), identitySecretName(connection.ID, 42), &identity)
	require.NoError(t, err)
	require.Equal(t, principal.ID, identity.PrincipalID)
}

func TestBuiltInGHESLoginUsesMatchingConnectionPrincipal(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	controller.SetBuiltInAPIURL("https://github.example.com/api/v3/")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "github-connection:enterprise:42")
	require.NoError(t, err)
	connection := githubConnection{ID: "enterprise", BaseURL: "https://github.example.com", APIURL: "https://github.example.com/api/v3"}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))
	_, err = controller.linkIdentity(context.Background(), githubIdentity{ID: "identity-1", PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: 42, Login: "alice"}, "token", nil)
	require.NoError(t, err)

	resolved, err := controller.ResolvePrincipalIDForGitHubUser(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, principal.ID, resolved)
}

func TestBuiltInGHESDoesNotUseSameUserIDFromDifferentHost(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	controller.SetBuiltInAPIURL("https://first.example.com/api/v3")
	connectionPrincipal, err := controller.getOrCreatePrincipal(context.Background(), "github-connection:enterprise:42")
	require.NoError(t, err)
	connection := githubConnection{ID: "enterprise", BaseURL: "https://second.example.com", APIURL: "https://second.example.com/api/v3"}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))
	_, err = controller.linkIdentity(context.Background(), githubIdentity{ID: "identity-1", PrincipalID: connectionPrincipal.ID, ConnectionID: connection.ID, GitHubUserID: 42, Login: "alice"}, "token", nil)
	require.NoError(t, err)

	resolved, err := controller.ResolvePrincipalIDForGitHubUser(context.Background(), 42)
	require.NoError(t, err)
	require.NotEqual(t, connectionPrincipal.ID, resolved)
	builtInPrincipal, err := controller.loadPrincipal(context.Background(), "github:42")
	require.NoError(t, err)
	require.Equal(t, builtInPrincipal.ID, resolved)
}

func TestResolveLoginPrincipalRejectsUnlinkedUserWhenCreationDisabled(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	connection := githubConnection{ID: "enterprise", BaseURL: "https://github.example.com"}

	_, err := controller.resolveLoginPrincipal(context.Background(), connection, githubOAuthUser{ID: 42, Login: "alice"}, "token", nil)
	require.ErrorContains(t, err, "user creation is disabled")

	_, principalErr := controller.loadPrincipal(context.Background(), "github-connection:enterprise:42")
	require.Error(t, principalErr)
	var identity githubIdentity
	_, identityErr := controller.loadObject(context.Background(), identitySecretName(connection.ID, 42), &identity)
	require.Error(t, identityErr)
}

func TestResolveLoginPrincipalCreatesUnlinkedUserWhenCreationEnabled(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	connection := githubConnection{ID: "enterprise", BaseURL: "https://github.example.com", AllowUserCreation: true}

	principal, err := controller.resolveLoginPrincipal(context.Background(), connection, githubOAuthUser{ID: 42, Login: "alice"}, "token", nil)
	require.NoError(t, err)
	require.NotEmpty(t, principal.ID)

	var identity githubIdentity
	_, err = controller.loadObject(context.Background(), identitySecretName(connection.ID, 42), &identity)
	require.NoError(t, err)
	require.Equal(t, principal.ID, identity.PrincipalID)
}

func TestResolveLoginPrincipalMigratesLegacyPrincipal(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	legacy := githubPrincipal{ID: "principal-1", InternalUserID: "github:1", CreatedAt: time.Now().UTC()}
	require.NoError(t, controller.createObject(context.Background(), principalSecretName(legacy.InternalUserID), githubPrincipalLabel, legacy, nil))
	publicConnection := githubConnection{ID: "public", Name: "GitHub", BaseURL: "https://github.com", APIURL: "https://api.github.com"}
	enterpriseConnection := githubConnection{ID: "enterprise", Name: "GHEC", BaseURL: "https://github.example.com", APIURL: "https://github.example.com/api/v3"}
	require.NoError(t, controller.saveConnection(context.Background(), publicConnection, "", ""))
	require.NoError(t, controller.saveConnection(context.Background(), enterpriseConnection, "", ""))
	_, err := controller.linkIdentity(context.Background(), githubIdentity{ID: "public-identity", PrincipalID: legacy.ID, ConnectionID: publicConnection.ID, GitHubUserID: 1, Login: "alice"}, "public-token", nil)
	require.NoError(t, err)
	_, err = controller.linkIdentity(context.Background(), githubIdentity{ID: "enterprise-identity", PrincipalID: legacy.ID, ConnectionID: enterpriseConnection.ID, GitHubUserID: 42, Login: "alice-enterprise"}, "enterprise-token", nil)
	require.NoError(t, err)

	resolved, err := controller.resolveLoginPrincipal(context.Background(), enterpriseConnection, githubOAuthUser{ID: 42, Login: "alice-enterprise"}, "enterprise-token", nil)
	require.NoError(t, err)
	require.Equal(t, legacy.ID, resolved.ID)
}

func TestResolveTeamMembershipsMergesLinkedConnections(t *testing.T) {
	t.Parallel()
	teamServer := func(teams []map[string]any) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/user/teams", r.URL.Path)
			require.NotEmpty(t, r.Header.Get("Authorization"))
			_ = json.NewEncoder(w).Encode(teams)
		}))
	}
	first := teamServer([]map[string]any{
		{"slug": "developers", "name": "Developers", "permission": "push", "organization": map[string]any{"login": "Acme"}},
	})
	defer first.Close()
	second := teamServer([]map[string]any{
		{"slug": "developers", "name": "Developers", "permission": "push", "organization": map[string]any{"login": "acme"}},
		{"slug": "platform", "name": "Platform", "permission": "pull", "organization": map[string]any{"login": "Acme"}},
	})
	defer second.Close()

	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "", true)
	controller.httpClient = first.Client()
	connections := []githubConnection{
		{ID: "ghes", Name: "GHES", BaseURL: first.URL, APIURL: first.URL, Enabled: true},
		{ID: "ghec", Name: "GHEC", BaseURL: second.URL, APIURL: second.URL, Enabled: true},
	}
	for i, connection := range connections {
		require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))
		_, err := controller.linkIdentity(context.Background(), githubIdentity{ID: connection.ID + "-identity", PrincipalID: "principal-1", ConnectionID: connection.ID, GitHubUserID: int64(i + 1), Login: "alice"}, connection.ID+"-token", nil)
		require.NoError(t, err)
	}

	memberships, linked, err := controller.ResolveTeamMemberships(context.Background(), "principal-1")
	require.NoError(t, err)
	require.True(t, linked)
	require.Len(t, memberships, 2)
	require.Equal(t, "developers", memberships[0].TeamSlug)
	require.Equal(t, "platform", memberships[1].TeamSlug)
}

func TestLinkIdentityIsIdempotentAndRejectsAnotherPrincipal(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "https://service.example.com")
	identity := githubIdentity{ID: "identity-1", PrincipalID: "principal-1", ConnectionID: "connection-1", GitHubUserID: 42, Login: "alice"}

	created, err := controller.linkIdentity(context.Background(), identity, "token-1", nil)
	require.NoError(t, err)
	require.True(t, created)
	created, err = controller.linkIdentity(context.Background(), identity, "token-2", nil)
	require.NoError(t, err)
	require.False(t, created)
	secret, err := controller.client.CoreV1().Secrets("test").Get(context.Background(), identitySecretName(identity.ConnectionID, identity.GitHubUserID), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "token-2", string(secret.Data[githubAccessTokenKey]))
	require.NotContains(t, string(secret.Data["record.json"]), "token-2")

	identity.PrincipalID = "principal-2"
	_, err = controller.linkIdentity(context.Background(), identity, "token-3", nil)
	require.ErrorIs(t, err, errIdentityConflict)
}

func TestResolveAccessTokenChecksOwnershipAndExpiry(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "", true)
	user := entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "internal:alice")
	require.NoError(t, err)
	identity := githubIdentity{ID: "identity-1", PrincipalID: principal.ID, ConnectionID: "connection-1", GitHubUserID: 42, Login: "alice"}
	expiresAt := time.Now().UTC().Add(time.Hour)
	_, err = controller.linkIdentity(context.Background(), identity, "oauth-token", &expiresAt)
	require.NoError(t, err)
	_, err = controller.ResolveAccessToken(githubTestUse(t, user), user, "connection-1")
	require.ErrorIs(t, err, echo.ErrForbidden)
	for _, id := range []string{"connection-1", "connection-2"} {
		require.NoError(t, controller.saveConnection(t.Context(), githubConnection{ID: id, Enabled: true}, "", ""))
	}
	token, err := controller.ResolveAccessToken(githubTestUse(t, user), user, "connection-1")
	require.NoError(t, err)
	require.Equal(t, "oauth-token", token)

	_, err = controller.ResolveAccessToken(githubTestUse(t, user), user, "connection-2")
	require.ErrorContains(t, err, "not linked")
	expiresAt = time.Now().UTC().Add(-time.Minute)
	_, err = controller.linkIdentity(context.Background(), identity, "expired-token", &expiresAt)
	require.NoError(t, err)
	_, err = controller.ResolveAccessToken(githubTestUse(t, user), user, "connection-1")
	require.ErrorContains(t, err, "expired")
}

func TestResolveAccessTokenRefreshesGitHubAppUserTokenAndRotatesSecrets(t *testing.T) {
	var tokenCalls, userCalls int
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			tokenCalls++
			require.NoError(t, r.ParseForm())
			require.Equal(t, "refresh_token", r.Form.Get("grant_type"))
			require.Equal(t, "old-refresh", r.Form.Get("refresh_token"))
			require.Equal(t, "client", r.Form.Get("client_id"))
			require.Equal(t, "client-secret", r.Form.Get("client_secret"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "new-access", "expires_in": 28800,
				"refresh_token": "new-refresh", "refresh_token_expires_in": 15897600,
			})
		case "/user":
			userCalls++
			require.Equal(t, "Bearer new-access", r.Header.Get("Authorization"))
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "login": "alice"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer github.Close()

	client := fake.NewSimpleClientset()
	controller := NewGitHubConnectionsController(client, "test", "", true)
	controller.httpClient = github.Client()
	connection := githubConnection{
		ID: "connection-1", Name: "Personal PRs", AuthType: githubAuthTypeGitHubAppUser,
		BaseURL: github.URL, APIURL: github.URL, OAuthClientID: "client", SecretSource: "encrypted", Enabled: true,
	}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "client-secret", ""))
	user := entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "internal:alice")
	require.NoError(t, err)
	expired := time.Now().UTC().Add(-time.Minute)
	refreshExpiry := time.Now().UTC().Add(24 * time.Hour)
	identity := githubIdentity{ID: "identity-1", PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: 42, Login: "alice"}
	_, err = controller.linkIdentityOAuthToken(context.Background(), identity, githubOAuthToken{
		AccessToken: "old-access", ExpiresAt: &expired, RefreshToken: "old-refresh", RefreshTokenExpiresAt: &refreshExpiry,
	})
	require.NoError(t, err)

	token, err := controller.ResolveAccessToken(githubTestUse(t, user), user, connection.ID)
	require.NoError(t, err)
	require.Equal(t, "new-access", token)
	require.Equal(t, 1, tokenCalls)
	require.Equal(t, 1, userCalls)

	secret, err := client.CoreV1().Secrets("test").Get(context.Background(), identitySecretName(connection.ID, identity.GitHubUserID), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "new-access", string(secret.Data[githubAccessTokenKey]))
	require.Equal(t, "new-refresh", string(secret.Data[githubRefreshTokenKey]))
	require.NotContains(t, string(secret.Data["record.json"]), "new-access")
	require.NotContains(t, string(secret.Data["record.json"]), "new-refresh")

	token, err = controller.ResolveAccessToken(githubTestUse(t, user), user, connection.ID)
	require.NoError(t, err)
	require.Equal(t, "new-access", token)
	require.Equal(t, 1, tokenCalls)
}

func TestSanitizeReturnTo(t *testing.T) {
	t.Parallel()
	require.Equal(t, "/settings/personal/account-connections?tab=github", sanitizeReturnTo("/settings/personal/account-connections?tab=github"))
	require.Equal(t, "/settings/personal/account-connections", sanitizeReturnTo("https://evil.example.com"))
	require.Equal(t, "/settings/personal/account-connections", sanitizeReturnTo("//evil.example.com"))
}

func TestResolveGitHubConnectionCallbackURLsAcceptAPIV1(t *testing.T) {
	t.Setenv("OAUTH_ALLOWED_REDIRECT_URIS", "https://ui.example.test/api/auth/github/callback")
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/users/me/github-identities/link", nil)
	req.Header.Set("Origin", "https://ui.example.test")
	ctx := e.NewContext(req, httptest.NewRecorder())
	callbackURL := "https://ui.example.test/api/v1/auth/github-connections/callback"

	resolved, err := controller.resolveCallbackURL(ctx, callbackURL)
	require.NoError(t, err)
	require.Equal(t, callbackURL, resolved)

	resolved, err = controller.resolveLoginCallbackURL(ctx, callbackURL)
	require.NoError(t, err)
	require.Equal(t, callbackURL, resolved)
}

func TestResolveGitHubConnectionCallbackURLsRejectDifferentOrigin(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/users/me/github-identities/link", nil)
	req.Header.Set("Origin", "https://ui.example.test")
	ctx := e.NewContext(req, httptest.NewRecorder())
	callbackURL := "https://evil.example.test/api/v1/auth/github-connections/callback"

	_, err := controller.resolveCallbackURL(ctx, callbackURL)
	require.Error(t, err)
	_, err = controller.resolveLoginCallbackURL(ctx, callbackURL)
	require.Error(t, err)
}

func TestNormalizeOAuthScope(t *testing.T) {
	t.Parallel()
	require.Equal(t, "read:user read:org project", normalizeOAuthScope(""))
	require.Equal(t, "read:user repo", normalizeOAuthScope("  read:user   repo  "))
	require.Equal(t, "offline_access", oauthScopeForAuthType(githubAuthTypeGitHubAppUser, "repo read:org"))
	require.Equal(t, "read:user repo", oauthScopeForAuthType(githubAuthTypeOAuthApp, "read:user repo"))
}

func TestShowConnectionOnLoginDefaultsToTrue(t *testing.T) {
	t.Parallel()
	require.True(t, showConnectionOnLogin(githubConnection{}))
	visible := true
	hidden := false
	require.True(t, showConnectionOnLogin(githubConnection{ShowOnLogin: &visible}))
	require.False(t, showConnectionOnLogin(githubConnection{ShowOnLogin: &hidden}))
}

func TestNormalizeOrganizations(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"another-org", "example-org"}, normalizeOrganizations([]string{" Example-Org ", "example-org", "another-org", ""}))
}

func TestOrganizationAssignmentMustBeUnique(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	require.NoError(t, controller.saveConnection(context.Background(), githubConnection{ID: "first", Name: "First", Organizations: []string{"example-org"}}, "", ""))
	require.ErrorContains(t, controller.validateOrganizationAssignments(context.Background(), "second", []string{"EXAMPLE-ORG"}), "already assigned")
	require.NoError(t, controller.validateOrganizationAssignments(context.Background(), "first", []string{"example-org"}))
}

func TestResolveAccessTokenForOrganization(t *testing.T) {
	t.Parallel()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "", true)
	user := entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice")
	principal, err := controller.getOrCreatePrincipal(context.Background(), "internal:alice")
	require.NoError(t, err)
	connection := githubConnection{ID: "corp", Name: "Corp", Enabled: true, BaseURL: "https://github.corp.example", APIURL: "https://github.corp.example/api/v3", Organizations: []string{"example-org"}}
	require.NoError(t, controller.saveConnection(context.Background(), connection, "", ""))
	_, err = controller.linkIdentity(context.Background(), githubIdentity{ID: "identity-1", PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: 42, Login: "alice"}, "corp-token", nil)
	require.NoError(t, err)

	token, connectionID, matched, err := controller.ResolveAccessTokenForOrganization(githubTestUse(t, user), user, "Example-Org")
	require.NoError(t, err)
	require.True(t, matched)
	require.Equal(t, "corp-token", token)
	require.Equal(t, "corp", connectionID)
	baseURL, apiURL, _, err := controller.ResolveSessionConnection(githubTestUse(t, user), connectionID, token)
	require.NoError(t, err)
	require.Equal(t, "https://github.corp.example", baseURL)
	require.Equal(t, "https://github.corp.example/api/v3", apiURL)
	_, connectionID, matched, err = controller.ResolveAccessTokenForOrganization(githubTestUse(t, user), user, "unmapped-org")
	require.NoError(t, err)
	require.False(t, matched)
	require.Empty(t, connectionID)
}

func TestGitHubConnectionOrganizationCatchAll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "", true)
	user := entities.NewUser(entities.UserID("alice"), entities.UserTypeRegular, "alice")
	for _, connection := range []githubConnection{
		{ID: "catch-all", Enabled: true, TestMode: true, Organizations: []string{"*"}},
		{ID: "exact", Enabled: true, TestMode: true, Organizations: []string{"acme"}},
	} {
		require.NoError(t, controller.saveConnection(ctx, connection, "", ""))
	}

	for _, tc := range []struct{ owner, connectionID string }{
		{"Acme", "exact"},
		{"unassigned", "catch-all"},
	} {
		t.Run(tc.owner, func(t *testing.T) {
			token, connectionID, matched, err := controller.ResolveAccessTokenForOrganization(githubTestUse(t, user), user, tc.owner)
			require.NoError(t, err)
			require.True(t, matched)
			require.Equal(t, tc.connectionID, connectionID)
			require.Equal(t, githubConnectionTestToken, token)

			lease, connectionID, matched, err := controller.IssueBrokerLeaseForOrganization(githubTestUse(t, user), "session", tc.owner, tc.owner+"/repo")
			require.NoError(t, err)
			require.True(t, matched)
			require.Equal(t, tc.connectionID, connectionID)

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set(echo.HeaderAuthorization, "Bearer "+lease)
			response := httptest.NewRecorder()
			broker := echo.New().NewContext(req, response)
			broker.SetParamNames("sessionId")
			broker.SetParamValues("session")
			require.NoError(t, controller.BrokerCredentials(broker))
			require.Equal(t, http.StatusOK, response.Code)
		})
	}
}

func TestGitHubOAuthStateIsBoundToModeAndConnectionGeneration(t *testing.T) {
	ctx := context.Background()
	controller := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "", true)
	connection := githubConnection{
		ID: "fixture", Name: "fixture", Enabled: true, SecretSource: "encrypted",
		BaseURL: "https://github.example.com", APIURL: "https://github.example.com/api/v3",
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, controller.saveConnection(ctx, connection, "client-secret", ""))
	state := githubOAuthState{
		ID: "login", Mode: "login", ConnectionID: connection.ID,
		ConnectionCreatedAt: &connection.CreatedAt, ExpiresAt: time.Now().Add(time.Minute),
	}
	require.NoError(t, controller.createObject(ctx, stateSecretName(state.ID), githubOAuthStateLabel, state, nil))

	request := httptest.NewRequest(http.MethodGet, "/auth/github-connections/callback?state=login&code=fixture", nil)
	err := controller.Callback(echo.New().NewContext(request, httptest.NewRecorder()))
	require.ErrorContains(t, err, "OAuth state is invalid or expired")
	mode, err := controller.OAuthStateMode(ctx, state.ID)
	require.NoError(t, err)
	require.Equal(t, "login", mode)

	require.NoError(t, controller.client.CoreV1().Secrets("test").Delete(ctx, connectionSecretName(connection.ID), metav1.DeleteOptions{}))
	connection.CreatedAt = connection.CreatedAt.Add(time.Second)
	require.NoError(t, controller.saveConnection(ctx, connection, "client-secret", ""))
	_, err = controller.CompleteLogin(ctx, state.ID, "fixture")
	require.ErrorContains(t, err, "GitHub connection is unavailable")
	_, err = controller.OAuthStateMode(ctx, state.ID)
	require.Error(t, err)
}

// Seed persisted objects directly, without weakening the production mutation boundary.
func (c *GitHubConnectionsController) saveConnection(ctx context.Context, v githubConnection, secret, version string) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	obj := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.namespace, Name: connectionSecretName(v.ID), ResourceVersion: version, Labels: map[string]string{githubConnectionLabel: "true"}}, Data: map[string][]byte{"record.json": data, "client_secret": []byte(secret)}}
	store := c.client.CoreV1().Secrets(c.namespace)
	if version == "" {
		_, err = store.Create(ctx, obj, metav1.CreateOptions{})
	} else {
		_, err = store.Update(ctx, obj, metav1.UpdateOptions{})
	}
	return err
}
func (c *GitHubConnectionsController) saveGitHubAppPrivateKey(ctx context.Context, v githubConnection, key []byte, version string) error {
	store := c.client.CoreV1().Secrets(c.namespace)
	obj, err := store.Get(ctx, connectionSecretName(v.ID), metav1.GetOptions{})
	if err != nil {
		return err
	}
	obj.ResourceVersion = version
	obj.Data[githubAppPrivateKeyKey] = key
	_, err = store.Update(ctx, obj, metav1.UpdateOptions{})
	return err
}
func githubTestRoute(t *testing.T, c echo.Context, op entities.Permission, param string) echo.Context {
	t.Helper()
	u := auth.GetUserFromContext(c)
	if u == nil {
		u = entities.NewUser("fixture", entities.UserTypeRegular, "fixture")
	}
	if entities.GitHubConnectionLegacyPermission(op) == entities.PermissionAdmin {
		require.NoError(t, u.SetRoles([]entities.Role{entities.RoleAdmin}))
	}
	authenticateShareTest(t, c, u)
	require.NoError(t, auth.RequireGitHubConnectionOperation(op, param)(func(echo.Context) error { return nil })(c))
	return c
}
func githubTestUse(t *testing.T, u *entities.User) context.Context {
	t.Helper()
	if u == nil {
		u = entities.NewUser("alice", entities.UserTypeRegular, "alice")
	}
	c := echo.New().NewContext(httptest.NewRequest("POST", "/", nil), httptest.NewRecorder())
	authenticateShareTest(t, c, u)
	return c.Request().Context()
}
