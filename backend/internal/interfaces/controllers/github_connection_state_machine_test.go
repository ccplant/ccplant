package controllers

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
)

func newGitHubStateMachineStore(t *testing.T) kvstore.Store {
	t.Helper()
	store, err := kvstore.NewLibSQLStore(t.Context(), "file://"+filepath.Join(t.TempDir(), "github.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return store
}

// Hold both deletes after the adapter has read the same state version.
type concurrentOAuthStateDeletes struct {
	kvstore.Store
	stateKey string
	arrived  atomic.Int32
	ready    chan struct{}
}

func (s *concurrentOAuthStateDeletes) Delete(ctx context.Context, kind kvstore.Kind, namespace, key string, version int64) error {
	if key == s.stateKey {
		if s.arrived.Add(1) == 2 {
			close(s.ready)
		}
		select {
		case <-s.ready:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Store.Delete(ctx, kind, namespace, key, version)
}

func TestGitHubOAuthStateConsumedBeforeProviderExchange(t *testing.T) {
	for _, mode := range []string{"login", "link"} {
		t.Run(mode, func(t *testing.T) {
			state := githubOAuthState{ID: "state", Mode: mode, ConnectionID: "fixture", PrincipalID: "principal", ExpiresAt: time.Now().Add(time.Minute)}
			if mode == "login" {
				state.PrincipalID = ""
			} else {
				state.InternalUserID = "fixture"
			}
			store := &concurrentOAuthStateDeletes{
				Store: newGitHubStateMachineStore(t), stateKey: stateSecretName(state.ID), ready: make(chan struct{}),
			}
			controller := NewGitHubConnectionsController(kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store), "test", "", true)
			requestContext, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var exchanges atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				exchanges.Add(1)
				http.Error(w, "fixture rejection", http.StatusBadRequest)
			}))
			defer provider.Close()
			controller.httpClient = provider.Client()
			connection := githubConnection{ID: state.ConnectionID, BaseURL: provider.URL, APIURL: provider.URL, Enabled: true, SecretSource: "encrypted"}
			require.NoError(t, controller.saveConnection(t.Context(), connection, "fixture-secret", ""))
			require.NoError(t, controller.createObject(t.Context(), store.stateKey, githubOAuthStateLabel, state, nil))

			invoke := func() error {
				if mode == "login" {
					_, err := controller.CompleteLogin(requestContext, state.ID, "code")
					return err
				}
				req := httptest.NewRequestWithContext(requestContext, http.MethodGet, "/auth/github-connections/callback?state=state&code=code", nil)
				return controller.Callback(echo.New().NewContext(req, httptest.NewRecorder()))
			}
			finished := make(chan error, 2)
			go func() { finished <- invoke() }()
			go func() { finished <- invoke() }()

			var conflicts int
			for range 2 {
				var httpErr *echo.HTTPError
				if err := <-finished; errors.As(err, &httpErr) && httpErr.Code == http.StatusConflict {
					conflicts++
				}
			}
			require.EqualValues(t, 2, store.arrived.Load())
			require.Equal(t, 1, conflicts)
			require.EqualValues(t, 1, exchanges.Load())
		})
	}
}

func TestGitHubBrokerRejectsLeaseRevokedDuringTokenRequest(t *testing.T) {
	controller := NewGitHubConnectionsController(kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), newGitHubStateMachineStore(t)), "test", "", true)
	const token = "fixture-lease"
	const session = "fixture-session"
	const repository = "acme/repo"

	revocation := make(chan error, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/repos/acme/repo/installation":
			_, _ = io.WriteString(w, `{"id": 1}`)
		case "/api/v3/app/installations/1/access_tokens":
			revocation <- controller.RevokeBrokerLeases(&githubRevocation{r.Context(), session}, session)
			_, _ = io.WriteString(w, `{"token":"fixture-provider-token","expires_at":"2099-01-01T00:00:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	connection := githubConnection{ID: "fixture", BaseURL: provider.URL, APIURL: provider.URL, Enabled: true, Organizations: []string{"acme"}, GitHubApp: &githubAppConfiguration{AppID: 1}}
	require.NoError(t, controller.saveConnection(t.Context(), connection, "", ""))
	_, _, version, err := controller.loadConnection(t.Context(), connection.ID)
	require.NoError(t, err)
	require.NoError(t, controller.saveGitHubAppPrivateKey(t.Context(), connection, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), version))
	lease := githubBrokerLease{SessionID: session, ConnectionID: connection.ID, Repository: repository, TokenHash: brokerLeaseTokenHash(token), ExpiresAt: time.Now().Add(24 * time.Hour)}
	require.NoError(t, controller.createObject(t.Context(), brokerLeaseSecretName(token), githubBrokerLeaseLabel, lease,
		map[string]string{"agentapi.ccplant.io/session-id-hash": shortHash(session)}))

	requestContext, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(requestContext, http.MethodGet, "/internal/sessions/"+session+"/github-credentials", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, recorder)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues(session)
	err = controller.BrokerCredentials(ctx)
	select {
	case revokeErr := <-revocation:
		require.NoError(t, revokeErr)
	default:
		t.Fatalf("provider did not attempt revocation: %v", err)
	}
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusUnauthorized, httpErr.Code)
	require.NotContains(t, recorder.Body.String(), "fixture-provider-token")
}
