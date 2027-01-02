package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type oneTimeSecretManagerStub struct {
	session entities.Session
	token   string
}

func (m oneTimeSecretManagerStub) GetSession(id string) entities.Session {
	if m.session != nil && m.session.ID() == id {
		return m.session
	}
	return nil
}

func (m oneTimeSecretManagerStub) ValidateSessionControlToken(id, token string) bool {
	return m.session != nil && id == m.session.ID() && token == m.token
}

type oneTimeSecretRouteRepo struct{ route *portrepos.SessionRoute }

type secretSettingsRepoStub struct{ byName map[string]*entities.Settings }

func (r secretSettingsRepoStub) Save(context.Context, *entities.Settings) error { return nil }
func (r secretSettingsRepoStub) FindByName(_ context.Context, name string) (*entities.Settings, error) {
	settings, ok := r.byName[name]
	if !ok {
		return nil, fmt.Errorf("not found")
	}
	return settings, nil
}
func (r secretSettingsRepoStub) Delete(context.Context, string) error               { return nil }
func (r secretSettingsRepoStub) Exists(context.Context, string) (bool, error)       { return false, nil }
func (r secretSettingsRepoStub) List(context.Context) ([]*entities.Settings, error) { return nil, nil }

func (r oneTimeSecretRouteRepo) Save(context.Context, *portrepos.SessionRoute) error { return nil }
func (r oneTimeSecretRouteRepo) Get(_ context.Context, id string) (*portrepos.SessionRoute, error) {
	if r.route != nil && r.route.SessionID == id {
		return r.route, nil
	}
	return nil, nil
}
func (r oneTimeSecretRouteRepo) List(context.Context, string) ([]*portrepos.SessionRoute, error) {
	return nil, nil
}
func (r oneTimeSecretRouteRepo) Delete(context.Context, string) error { return nil }

func TestSessionSecretCreateAndConsumeOnce(t *testing.T) {
	client := fake.NewSimpleClientset()
	session := entities.NewProxySession("session-1", "user-1", entities.ScopeUser, "", nil, time.Now())
	controller := NewSessionSecretController(client, "default", oneTimeSecretManagerStub{session: session, token: "session-token"}, nil)
	fixedNow := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	controller.now = func() time.Time { return fixedNow }

	e := echo.New()
	createReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":"very-secret","expires_in_seconds":60}`))
	createReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	createRec := httptest.NewRecorder()
	createCtx := e.NewContext(createReq, createRec)
	createCtx.SetParamNames("sessionId")
	createCtx.SetParamValues("session-1")
	authenticateSecret(t, createCtx, "user-1", nil, entities.OneTimeSecretPermissions()...)
	require.NoError(t, controller.Create(createCtx))
	require.Equal(t, http.StatusCreated, createRec.Code)
	var created struct {
		SecretID string `json:"secret_id"`
		LocalURL string `json:"local_url"`
	}
	require.NoError(t, json.Unmarshal(createRec.Body.Bytes(), &created))
	require.NotEmpty(t, created.SecretID)
	require.Equal(t, "http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock/one-time-secrets/"+created.SecretID, created.LocalURL)
	require.NotContains(t, createRec.Body.String(), "very-secret")

	consume := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("sessionId", "secretId")
		ctx.SetParamValues("session-1", created.SecretID)
		require.NoError(t, controller.Consume(ctx))
		return rec
	}
	require.Equal(t, http.StatusUnauthorized, consume("wrong").Code)
	first := consume("session-token")
	require.Equal(t, http.StatusOK, first.Code)
	require.JSONEq(t, `{"value":"very-secret"}`, first.Body.String())
	require.Equal(t, "no-store", first.Header().Get("Cache-Control"))
	require.Equal(t, http.StatusNotFound, consume("session-token").Code)

	listReq := httptest.NewRequest(http.MethodGet, "/", nil)
	listRec := httptest.NewRecorder()
	listCtx := e.NewContext(listReq, listRec)
	listCtx.SetParamNames("sessionId")
	listCtx.SetParamValues("session-1")
	authenticateSecret(t, listCtx, "user-1", nil, entities.OneTimeSecretPermissions()...)
	require.NoError(t, controller.List(listCtx))
	query, ok := client.Actions()[len(client.Actions())-1].(k8stesting.ListAction)
	require.True(t, ok)
	require.Equal(t, "agentapi.proxy/one-time-secret=true,agentapi.proxy/session-hash="+oneTimeSecretSessionLabel("session-1"), query.GetListRestrictions().Labels.String())
	require.Equal(t, http.StatusOK, listRec.Code)
	require.Equal(t, "no-store", listRec.Header().Get("Cache-Control"))
	require.NotContains(t, listRec.Body.String(), "very-secret")
	var listed struct {
		Secrets []struct {
			SecretID string `json:"secret_id"`
			Status   string `json:"status"`
		} `json:"secrets"`
	}
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listed))
	require.Equal(t, created.SecretID, listed.Secrets[0].SecretID)
	require.Equal(t, "consumed", listed.Secrets[0].Status)

	reauthorizeReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expires_in_seconds":120}`))
	reauthorizeReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	reauthorizeRec := httptest.NewRecorder()
	reauthorizeCtx := e.NewContext(reauthorizeReq, reauthorizeRec)
	reauthorizeCtx.SetParamNames("sessionId", "secretId")
	reauthorizeCtx.SetParamValues("session-1", created.SecretID)
	authenticateSecret(t, reauthorizeCtx, "user-1", nil, entities.OneTimeSecretPermissions()...)
	require.NoError(t, controller.Reauthorize(reauthorizeCtx))
	require.Equal(t, http.StatusOK, reauthorizeRec.Code)
	require.NotContains(t, reauthorizeRec.Body.String(), "very-secret")

	second := consume("session-token")
	require.Equal(t, http.StatusOK, second.Code)
	require.JSONEq(t, `{"value":"very-secret"}`, second.Body.String())
	require.Equal(t, http.StatusNotFound, consume("session-token").Code)
}

func TestSessionSecretDirectRuntimeAuthAndExpiry(t *testing.T) {
	tokenHash := sha256.Sum256([]byte("runtime-token"))
	routes := oneTimeSecretRouteRepo{route: &portrepos.SessionRoute{
		SessionID: "session-2", UserID: "user-1", Scope: string(entities.ScopeUser),
		Transport: portrepos.SessionRouteTransportDirectRuntime, RuntimeTokenHash: hex.EncodeToString(tokenHash[:]), Generation: 3,
	}}
	client := fake.NewSimpleClientset()
	controller := NewSessionSecretController(client, "default", oneTimeSecretManagerStub{}, routes)
	fixedNow := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	controller.now = func() time.Time { return fixedNow }

	e := echo.New()
	createReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":"expired","expires_in_seconds":1}`))
	createReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	createRec := httptest.NewRecorder()
	createCtx := e.NewContext(createReq, createRec)
	createCtx.SetParamNames("sessionId")
	createCtx.SetParamValues("session-2")
	authenticateSecret(t, createCtx, "user-1", nil, entities.OneTimeSecretPermissions()...)
	require.NoError(t, controller.Create(createCtx))
	var created struct {
		SecretID string `json:"secret_id"`
	}
	require.NoError(t, json.Unmarshal(createRec.Body.Bytes(), &created))

	controller.now = func() time.Time { return fixedNow.Add(2 * time.Second) }
	req := httptest.NewRequest(http.MethodGet, "/?generation=3", nil)
	req.Header.Set("Authorization", "Bearer runtime-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId", "secretId")
	ctx.SetParamValues("session-2", created.SecretID)
	require.NoError(t, controller.Consume(ctx))
	require.Equal(t, http.StatusGone, rec.Code)
}

func TestSessionSecretConsumeNextWithoutID(t *testing.T) {
	client := fake.NewSimpleClientset()
	session := entities.NewProxySession("session-next", "user-1", entities.ScopeUser, "", nil, time.Now())
	controller := NewSessionSecretController(client, "default", oneTimeSecretManagerStub{session: session, token: "session-token"}, nil)
	fixedNow := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	controller.now = func() time.Time { return fixedNow }

	e := echo.New()
	createReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":"next-secret"}`))
	createReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	createCtx := e.NewContext(createReq, httptest.NewRecorder())
	createCtx.SetParamNames("sessionId")
	createCtx.SetParamValues("session-next")
	authenticateSecret(t, createCtx, "user-1", nil, entities.OneTimeSecretPermissions()...)
	require.NoError(t, controller.Create(createCtx))

	consume := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer session-token")
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("sessionId")
		ctx.SetParamValues("session-next")
		require.NoError(t, controller.ConsumeNext(ctx))
		return rec
	}
	client.ClearActions()
	first := consume()
	require.NotEmpty(t, client.Actions())
	query, ok := client.Actions()[0].(k8stesting.ListAction)
	require.True(t, ok)
	require.Equal(t, "agentapi.proxy/one-time-secret=true,agentapi.proxy/session-hash="+oneTimeSecretSessionLabel("session-next"), query.GetListRestrictions().Labels.String())
	require.Equal(t, http.StatusOK, first.Code)
	require.JSONEq(t, `{"value":"next-secret"}`, first.Body.String())
	require.Equal(t, "no-store", first.Header().Get("Cache-Control"))
	require.Equal(t, http.StatusNotFound, consume().Code)
}

func TestSessionSettingsSecretRequiresPersistedCapability(t *testing.T) {
	tokenHash := sha256.Sum256([]byte("runtime-token"))
	route := &portrepos.SessionRoute{
		SessionID: "session-settings", Transport: portrepos.SessionRouteTransportDirectRuntime,
		RuntimeTokenHash: hex.EncodeToString(tokenHash[:]), Generation: 4,
		Status:       "active",
		SettingsName: "team-a", AuthorizedSecretIDs: []string{"sec_allowed"},
	}
	settings := entities.NewSettings("team-a")
	settings.SetSecretSettings([]entities.SecretSetting{
		{ID: "sec_allowed", Name: "Allowed", Values: map[string]string{"TOKEN": "allowed-value", "USER": "octocat"}},
		{ID: "sec_other", Name: "Hidden", Values: map[string]string{"TOKEN": "other-value"}},
	})
	controller := NewSessionSecretController(fake.NewSimpleClientset(), "default", oneTimeSecretManagerStub{}, oneTimeSecretRouteRepo{route: route}, secretSettingsRepoStub{byName: map[string]*entities.Settings{"team-a": settings}})
	e := echo.New()

	request := func(token string, generation int, secretID, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/?generation=%d&key=%s", generation, url.QueryEscape(key)), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("sessionId", "secretId")
		ctx.SetParamValues("session-settings", secretID)
		require.NoError(t, controller.GetAuthorized(ctx))
		return rec
	}

	allowed := request("runtime-token", 4, "sec_allowed", "TOKEN")
	require.Equal(t, http.StatusOK, allowed.Code)
	require.JSONEq(t, `{"value":"allowed-value"}`, allowed.Body.String())
	require.Equal(t, "no-store", allowed.Header().Get("Cache-Control"))
	require.Equal(t, http.StatusUnauthorized, request("wrong", 4, "sec_allowed", "TOKEN").Code)
	require.Equal(t, http.StatusUnauthorized, request("runtime-token", 3, "sec_allowed", "TOKEN").Code)
	require.Equal(t, http.StatusNotFound, request("runtime-token", 4, "sec_other", "TOKEN").Code)
	require.Equal(t, http.StatusNotFound, request("runtime-token", 4, "sec_allowed", "MISSING").Code)

	listReq := httptest.NewRequest(http.MethodGet, "/?generation=4", nil)
	listReq.Header.Set("Authorization", "Bearer runtime-token")
	listRec := httptest.NewRecorder()
	listCtx := e.NewContext(listReq, listRec)
	listCtx.SetParamNames("sessionId")
	listCtx.SetParamValues("session-settings")
	require.NoError(t, controller.ListAuthorized(listCtx))
	require.Equal(t, http.StatusOK, listRec.Code)
	require.JSONEq(t, `{"secrets":[{"id":"sec_allowed","name":"Allowed","keys":["TOKEN","USER"]}]}`, listRec.Body.String())
	require.NotContains(t, listRec.Body.String(), "allowed-value")
	require.NotContains(t, listRec.Body.String(), "sec_other")
}

func TestSessionSettingsSecretSupportsScopeBoundParentAndChildCapabilities(t *testing.T) {
	tokenHash := sha256.Sum256([]byte("runtime-token"))
	route := &portrepos.SessionRoute{
		SessionID: "session-inherited-settings", Transport: portrepos.SessionRouteTransportDirectRuntime,
		RuntimeTokenHash: hex.EncodeToString(tokenHash[:]), Generation: 2, Status: "active",
		AuthorizedSecretReferences: []entities.ProfileSecretReference{
			{SettingsName: "acme/platform", SecretID: "team-secret"},
			{SettingsName: "alice", SecretID: "personal-secret", Key: "TOKEN"},
		},
	}
	teamSettings := entities.NewSettings("acme/platform")
	teamSettings.SetSecretSettings([]entities.SecretSetting{{ID: "team-secret", Name: "Team", Values: map[string]string{"TOKEN": "team-value"}}})
	personalSettings := entities.NewSettings("alice")
	personalSettings.SetSecretSettings([]entities.SecretSetting{{ID: "personal-secret", Name: "Personal", Values: map[string]string{"TOKEN": "personal-value", "OTHER": "excluded"}}})
	controller := NewSessionSecretController(fake.NewSimpleClientset(), "default", oneTimeSecretManagerStub{}, oneTimeSecretRouteRepo{route: route}, secretSettingsRepoStub{byName: map[string]*entities.Settings{
		"acme/platform": teamSettings, "alice": personalSettings,
	}})
	e := echo.New()
	request := func(secretID, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/?generation=2&key="+key, nil)
		req.Header.Set("Authorization", "Bearer runtime-token")
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("sessionId", "secretId")
		ctx.SetParamValues(route.SessionID, secretID)
		require.NoError(t, controller.GetAuthorized(ctx))
		return rec
	}
	require.JSONEq(t, `{"value":"team-value"}`, request("team-secret", "TOKEN").Body.String())
	require.JSONEq(t, `{"value":"personal-value"}`, request("personal-secret", "TOKEN").Body.String())
	require.Equal(t, http.StatusNotFound, request("not-selected", "TOKEN").Code)
	require.Equal(t, http.StatusNotFound, request("personal-secret", "OTHER").Code)
	req := httptest.NewRequest(http.MethodGet, "/?generation=2", nil)
	req.Header.Set("Authorization", "Bearer runtime-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues(route.SessionID)
	require.NoError(t, controller.ListAuthorized(ctx))
	require.JSONEq(t, `{"secrets":[{"id":"personal-secret","name":"Personal","keys":["TOKEN"]},{"id":"team-secret","name":"Team","keys":["TOKEN"]}]}`, rec.Body.String())
}

func TestSessionSettingsSecretRejectsInactiveAndStaleRouteCapabilities(t *testing.T) {
	tokenHash := sha256.Sum256([]byte("runtime-token"))
	route := &portrepos.SessionRoute{
		SessionID: "session-settings", Transport: portrepos.SessionRouteTransportDirectRuntime,
		RuntimeTokenHash: hex.EncodeToString(tokenHash[:]), Generation: 4, Status: "active",
		SettingsName: "team-a", AuthorizedSecretIDs: []string{"sec_allowed"},
	}
	settings := entities.NewSettings("team-a")
	settings.SetSecretSettings([]entities.SecretSetting{{
		ID: "sec_allowed", Name: "Allowed", Values: map[string]string{"TOKEN": "allowed-value"},
	}})
	controller := NewSessionSecretController(fake.NewSimpleClientset(), "default", oneTimeSecretManagerStub{}, oneTimeSecretRouteRepo{route: route}, secretSettingsRepoStub{byName: map[string]*entities.Settings{"team-a": settings}})
	e := echo.New()

	request := func(token string, generation int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/?generation=%d&key=TOKEN", generation), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("sessionId", "secretId")
		ctx.SetParamValues(route.SessionID, "sec_allowed")
		require.NoError(t, controller.GetAuthorized(ctx))
		return rec
	}

	require.Equal(t, http.StatusOK, request("runtime-token", 4).Code)
	for _, status := range []string{"suspending", "suspended", "terminating", "terminated", "stopped", "error", "timeout"} {
		route.Status = status
		require.Equal(t, http.StatusUnauthorized, request("runtime-token", 4).Code, status)
	}

	// A replacement rotates both generation and token. Neither half of the old
	// capability may authorize the replacement route.
	route.Status = "starting"
	route.Generation = 5
	replacementHash := sha256.Sum256([]byte("replacement-token"))
	route.RuntimeTokenHash = hex.EncodeToString(replacementHash[:])
	require.Equal(t, http.StatusUnauthorized, request("runtime-token", 4).Code)
	require.Equal(t, http.StatusUnauthorized, request("runtime-token", 5).Code)
	require.Equal(t, http.StatusUnauthorized, request("replacement-token", 4).Code)
	require.Equal(t, http.StatusOK, request("replacement-token", 5).Code)

	// Route deletion removes the authorization owner even if a caller retains
	// the last token and generation.
	controller.routes = oneTimeSecretRouteRepo{}
	require.Equal(t, http.StatusUnauthorized, request("replacement-token", 5).Code)
}

func authenticateSecret(t *testing.T, ctx echo.Context, id string, teams []string, perms ...entities.Permission) {
	t.Helper()
	user := entities.NewUser(entities.UserID(id), entities.UserTypeRegular, id)
	user.SetResolvedTeamIDs(teams)
	user.SetPermissions(perms)
	user.MarkNamedAPIToken()
	ctx.Request().Header.Set("X-API-Key", "test")
	service := &MockAuthService{validateAPIKey: func(context.Context, string) (*entities.User, error) { return user, nil }}
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, service)(func(echo.Context) error { return nil })(ctx))
}

func TestSessionSecretRequestScopeAndGeneration(t *testing.T) {
	route := &portrepos.SessionRoute{SessionID: "session", UserID: "alice", Generation: 1}
	c := NewSessionSecretController(fake.NewSimpleClientset(), "test", nil, oneTimeSecretRouteRepo{route})
	newCtx := func(id string, teams []string, perms ...entities.Permission) echo.Context {
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
		ctx.SetParamNames("sessionId")
		ctx.SetParamValues("session")
		authenticateSecret(t, ctx, id, teams, perms...)
		return ctx
	}
	list := entities.PermissionOneTimeSecretList
	ctx := newCtx("alice", nil, list)
	g, err := issueHuman[listSecrets](c, ctx)
	require.NoError(t, err)
	require.True(t, humanCurrent(c, ctx, g))
	require.False(t, humanCurrent(c, newCtx("alice", nil, list), g))
	_, err = issueHuman[reauthorizeSecret](c, ctx)
	require.Error(t, err)
	require.Error(t, c.List(newCtx("alice", nil, entities.PermissionSessionRead)))
	require.Error(t, c.List(newCtx("bob", nil, list)))
	route.Generation++
	require.False(t, humanCurrent(c, ctx, g))
	route.Generation--
	route.Scope, route.TeamID = "team", "org/dev"
	require.False(t, humanCurrent(c, ctx, g))
	require.Error(t, c.List(ctx))
	require.NoError(t, c.List(newCtx("bob", []string{"org/dev"}, list)))
	require.Error(t, c.List(newCtx("bob", []string{"org/other"}, list)))
}

func TestSessionSecretReplacementDuringConsume(t *testing.T) {
	hash := sha256.Sum256([]byte("runtime"))
	route := &portrepos.SessionRoute{SessionID: "s", UserID: "alice", Generation: 1, Transport: portrepos.SessionRouteTransportDirectRuntime, RuntimeTokenHash: hex.EncodeToString(hash[:])}
	client := fake.NewSimpleClientset()
	c := NewSessionSecretController(client, "test", nil, oneTimeSecretRouteRepo{route})
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":"fixture"}`)), httptest.NewRecorder())
	ctx.Request().Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("s")
	authenticateSecret(t, ctx, "alice", nil, entities.PermissionOneTimeSecretCreate)
	require.NoError(t, c.Create(ctx))
	client.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		route.Generation = 2
		return false, nil, nil
	})
	for i, want := range []int{http.StatusUnauthorized, http.StatusNotFound} {
		gen := i + 1
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/?generation=%d", gen), nil)
		req.Header.Set("Authorization", "Bearer runtime")
		rec := httptest.NewRecorder()
		ctx := echo.New().NewContext(req, rec)
		ctx.SetParamNames("sessionId")
		ctx.SetParamValues("s")
		require.NoError(t, c.ConsumeNext(ctx))
		require.Equal(t, want, rec.Code)
		require.Empty(t, rec.Body.String())
	}
}

func TestSessionSecretRunnerGrant(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	now := time.Now()
	g := runnerSecretGrant{request: req, id: "a", session: "s", runner: "r", manager: "m", pool: "p", lease: "l", generation: 1}
	a := core.Allocation{AllocationID: "a", SessionID: "s", RunnerID: "r", ManagerID: "m", Pool: "p", LeaseID: "l", Generation: 1, LeaseExpiresAt: now.Add(time.Minute), Status: core.AllocationLeased}
	require.True(t, g.allows(req, &a, now))
	require.False(t, g.allows(req.Clone(req.Context()), &a, now))
	require.False(t, g.allows(req, &a, a.LeaseExpiresAt))
	for _, change := range []func(*core.Allocation){
		func(a *core.Allocation) { a.SessionID = "other" }, func(a *core.Allocation) { a.Generation++ }, func(a *core.Allocation) { a.RunnerID = "other" }, func(a *core.Allocation) { a.ManagerID = "other" }, func(a *core.Allocation) { a.LeaseID = "other" }, func(a *core.Allocation) { a.Status = core.AllocationFailed },
	} {
		b := a
		change(&b)
		require.False(t, g.allows(req, &b, now))
	}
}

func TestSessionSecretExpiryDuringCommit(t *testing.T) {
	for _, next := range []bool{false, true} {
		t.Run(fmt.Sprintf("next=%v", next), func(t *testing.T) {
			client := fake.NewSimpleClientset()
			now := time.Now().UTC()
			session := entities.NewProxySession("session", "owner", entities.ScopeUser, "", nil, now)
			controller := NewSessionSecretController(client, "test", oneTimeSecretManagerStub{session: session, token: "runtime"}, nil)
			controller.now = func() time.Time { return now }
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":"fixture","expires_in_seconds":1}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			ctx := echo.New().NewContext(req, rec)
			ctx.SetParamNames("sessionId")
			ctx.SetParamValues("session")
			authenticateSecret(t, ctx, "owner", nil, entities.PermissionSessionSecretCreate)
			require.Error(t, controller.Create(ctx))
			authenticateSecret(t, ctx, "owner", nil, entities.PermissionOneTimeSecretCreate)
			require.NoError(t, controller.Create(ctx))
			var created struct {
				ID string `json:"secret_id"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
			require.NotEmpty(t, created.ID)
			client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				now = now.Add(time.Second)
				return false, nil, nil
			})
			req = httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer runtime")
			rec = httptest.NewRecorder()
			ctx = echo.New().NewContext(req, rec)
			if next {
				ctx.SetParamNames("sessionId")
				ctx.SetParamValues("session")
				require.NoError(t, controller.ConsumeNext(ctx))
				require.Equal(t, http.StatusNotFound, rec.Code)
			} else {
				ctx.SetParamNames("sessionId", "secretId")
				ctx.SetParamValues("session", created.ID)
				require.NoError(t, controller.Consume(ctx))
				require.Equal(t, http.StatusGone, rec.Code)
			}
			require.Empty(t, rec.Body.Bytes())
		})
	}
}

func TestSessionSecretSelectionCannotMove(t *testing.T) {
	now := time.Now().UTC()
	session := entities.NewProxySession("session", "owner", entities.ScopeUser, "", nil, now)
	c := NewSessionSecretController(fake.NewSimpleClientset(), "test", oneTimeSecretManagerStub{session: session, token: "runtime"}, nil)
	newCtx := func() echo.Context {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer runtime")
		ctx := echo.New().NewContext(req, httptest.NewRecorder())
		ctx.SetParamNames("sessionId")
		ctx.SetParamValues("session")
		return ctx
	}
	ctx := newCtx()
	grant, ok := issueRuntime[consumeNextSecret](c, ctx)
	require.True(t, ok)
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: oneTimeSecretName("session", "a"), UID: "uid", ResourceVersion: "1",
		Labels:      map[string]string{oneTimeSecretResourceLabel: "true", oneTimeSecretSessionHash: oneTimeSecretSessionLabel("session")},
		Annotations: map[string]string{oneTimeSecretSessionID: "session", oneTimeSecretID: "a", oneTimeBinding: grant.target.binding(), oneTimeSecretExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano)}},
		Data: map[string][]byte{oneTimeSecretValueKey: []byte("fixture")}}
	use, ok := selectOneTime(grant, s)
	require.True(t, ok)
	_, status := use.consume(c, newCtx(), s)
	require.Equal(t, http.StatusUnauthorized, status)
	for _, change := range []func(*corev1.Secret){
		func(x *corev1.Secret) { x.UID = "replacement" },
		func(x *corev1.Secret) { x.ResourceVersion = "2" },
		func(x *corev1.Secret) {
			x.Annotations[oneTimeSecretExpiresAt] = now.Add(time.Hour).Format(time.RFC3339Nano)
		},
		func(x *corev1.Secret) {
			x.Name = oneTimeSecretName("session", "b")
			x.Annotations[oneTimeSecretID] = "b"
		},
		func(x *corev1.Secret) { x.Labels[oneTimeSecretResourceLabel] = "false" },
	} {
		other := s.DeepCopy()
		change(other)
		value, status := use.consume(c, ctx, other)
		require.Equal(t, http.StatusNotFound, status)
		require.Empty(t, value)
	}
	require.Empty(t, c.client.(*fake.Clientset).Actions())
}

type runtimeAllocationStore struct {
	core.Store
	current core.Allocation
}

func (s *runtimeAllocationStore) GetAllocation(context.Context, string) (*core.Allocation, error) {
	return &s.current, nil
}

func TestSessionSecretAllocationRevokedBeforeRouteRefresh(t *testing.T) {
	hash := sha256.Sum256([]byte("runtime"))
	route := &portrepos.SessionRoute{SessionID: "s", UserID: "alice", Pool: "pool", ManagerID: "manager", RemoteSessionID: "runner", Generation: 1, Transport: portrepos.SessionRouteTransportDirectRuntime, RuntimeTokenHash: hex.EncodeToString(hash[:]), Status: "active"}
	a := core.Allocation{AllocationID: "id", SessionID: "s", Pool: "pool", RunnerID: "runner", ManagerID: "manager", Generation: 1, Status: core.AllocationRunning, RuntimeTokenHash: route.RuntimeTokenHash}
	a.RunnerRegistration = core.RegistrationDigest(&core.Runner{TokenHash: "test"})
	store := &runtimeAllocationStore{current: a}
	c := NewSessionSecretController(fake.NewSimpleClientset(), "test", nil, oneTimeSecretRouteRepo{route}).WithRunnerStore(store)
	req := httptest.NewRequest(http.MethodGet, "/?generation=1", nil)
	req.Header.Set("Authorization", "Bearer runtime")
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("s")
	grant, ok := issueRuntime[consumeNextSecret](c, ctx)
	require.True(t, ok)
	runtime := &SessionRuntimeController{routes: oneTimeSecretRouteRepo{route}, runners: store}
	commands, ok := runtime.runtimeGrant(ctx, route, readCommands)
	require.True(t, ok)
	require.True(t, commands.current(runtime, ctx, readCommands))
	require.False(t, commands.current(runtime, ctx, postFrames))
	for _, change := range []func(*core.Allocation){
		func(a *core.Allocation) { a.Generation++ },
		func(a *core.Allocation) { a.RunnerRegistration = "changed" },
		func(a *core.Allocation) { a.AllocationID = "replacement" },
		func(a *core.Allocation) { a.Status = core.AllocationPending },
		func(a *core.Allocation) { a.RunnerID = "other" },
		func(a *core.Allocation) { a.Pool = "other" },
		func(a *core.Allocation) { a.ManagerID = "other" },
		func(a *core.Allocation) { a.RuntimeTokenHash = "rotated" },
		func(a *core.Allocation) { a.Status = core.AllocationLeased; a.LeaseExpiresAt = c.now() },
	} {
		store.current = a
		change(&store.current)
		require.False(t, runtimeCurrent(c, ctx, grant))
		require.False(t, commands.current(runtime, ctx, readCommands))
	}
}

func (s *runtimeAllocationStore) GetManager(context.Context, string) (*core.Manager, error) {
	return &core.Manager{ID: "manager", Enabled: true}, nil
}
func (s *runtimeAllocationStore) GetRunner(context.Context, string) (*core.Runner, error) {
	return &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool", Status: core.RunnerRunning, TokenHash: "test"}, nil
}
