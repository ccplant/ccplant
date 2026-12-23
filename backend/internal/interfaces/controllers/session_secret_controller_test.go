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
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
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
	createCtx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("user-1", entities.UserTypeRegular, "user-1"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true, CanCreate: true},
	})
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
	listCtx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("user-1", entities.UserTypeRegular, "user-1"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true, CanCreate: true},
	})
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
	reauthorizeCtx.Set("authz_context", &auth.AuthorizationContext{
		User:          entities.NewUser("user-1", entities.UserTypeRegular, "user-1"),
		PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true, CanCreate: true},
	})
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
	createCtx.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser("user-1", entities.UserTypeRegular, "user-1"), PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true, CanCreate: true}})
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
	createCtx.Set("authz_context", &auth.AuthorizationContext{User: entities.NewUser("user-1", entities.UserTypeRegular, "user-1"), PersonalScope: auth.PersonalScopeAuth{UserID: "user-1", CanRead: true, CanCreate: true}})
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
			{SettingsName: "alice", SecretID: "personal-secret"},
		},
	}
	teamSettings := entities.NewSettings("acme/platform")
	teamSettings.SetSecretSettings([]entities.SecretSetting{{ID: "team-secret", Name: "Team", Values: map[string]string{"TOKEN": "team-value"}}})
	personalSettings := entities.NewSettings("alice")
	personalSettings.SetSecretSettings([]entities.SecretSetting{{ID: "personal-secret", Name: "Personal", Values: map[string]string{"TOKEN": "personal-value"}}})
	controller := NewSessionSecretController(fake.NewSimpleClientset(), "default", oneTimeSecretManagerStub{}, oneTimeSecretRouteRepo{route: route}, secretSettingsRepoStub{byName: map[string]*entities.Settings{
		"acme/platform": teamSettings, "alice": personalSettings,
	}})
	e := echo.New()
	request := func(secretID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/?generation=2&key=TOKEN", nil)
		req.Header.Set("Authorization", "Bearer runtime-token")
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("sessionId", "secretId")
		ctx.SetParamValues(route.SessionID, secretID)
		require.NoError(t, controller.GetAuthorized(ctx))
		return rec
	}
	require.JSONEq(t, `{"value":"team-value"}`, request("team-secret").Body.String())
	require.JSONEq(t, `{"value":"personal-value"}`, request("personal-secret").Body.String())
	require.Equal(t, http.StatusNotFound, request("not-selected").Code)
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
