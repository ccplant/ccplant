package controllers

import (
	"context"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type scopedProvisionerManagerStub struct{}

func (scopedProvisionerManagerStub) ValidateProvisionerToken(token string) bool {
	return token == "global-token"
}

func (scopedProvisionerManagerStub) ValidateSessionControlToken(sessionID, token string) bool {
	return sessionID == "session-a" && token == "session-a-token"
}

func (scopedProvisionerManagerStub) ConnectProvisioner(context.Context, services.ProvisionerConnectRequest) error {
	return nil
}

func (scopedProvisionerManagerStub) ClaimProvisionRequest(context.Context, string, string) (*services.ProvisionRequest, bool, error) {
	return nil, false, nil
}

func (scopedProvisionerManagerStub) UpdateProvisionRequestStatus(context.Context, string, string, services.ProvisionRequestStatusUpdate) error {
	return nil
}

type routedProvisionerManagerStub struct{ scopedProvisionerManagerStub }

func (routedProvisionerManagerStub) CurrentSessionSettings(context.Context, string) (*sessionsettings.SessionSettings, error) {
	return &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ResumeFrom: "tpl_snapshot_1"}, ParentRuntime: &sessionsettings.ParentRuntimeConfig{
		Enabled: true, SessionID: "public-session",
	}}, nil
}

type recordingSessionStateStore struct {
	savedID  string
	loadedID string
}

func (s *recordingSessionStateStore) Save(_ context.Context, id string, _ io.Reader) error {
	s.savedID = id
	return nil
}

func (s *recordingSessionStateStore) Load(_ context.Context, id string) (io.ReadCloser, error) {
	s.loadedID = id
	return io.NopCloser(strings.NewReader("")), nil
}

type terminatingProvisionerManagerStub struct {
	scopedProvisionerManagerStub
	suspendedID string
}

func (m *terminatingProvisionerManagerStub) SuspendSessionOnTermination(_ context.Context, id string) error {
	m.suspendedID = id
	return nil
}

type routedSessionRepositoryStub struct{}

func (routedSessionRepositoryStub) Save(context.Context, *repositories.SessionRoute) error {
	return nil
}
func (routedSessionRepositoryStub) Get(context.Context, string) (*repositories.SessionRoute, error) {
	return nil, nil
}
func (routedSessionRepositoryStub) List(context.Context, string) ([]*repositories.SessionRoute, error) {
	return []*repositories.SessionRoute{{SessionID: "public-session", RemoteSessionID: "session-a"}}, nil
}
func (routedSessionRepositoryStub) Delete(context.Context, string) error { return nil }

func TestProvisionerSessionAuthorizationIsBoundToSession(t *testing.T) {
	controller := NewProvisionerController(scopedProvisionerManagerStub{}, nil, nil, nil)
	e := echo.New()

	for _, tc := range []struct {
		name, sessionID, token string
		want                   bool
	}{
		{name: "matching session", sessionID: "session-a", token: "session-a-token", want: true},
		{name: "other session", sessionID: "session-b", token: "session-a-token", want: false},
		{name: "global credential", sessionID: "session-a", token: "global-token", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set(echo.HeaderAuthorization, "Bearer "+tc.token)
			ctx := e.NewContext(req, httptest.NewRecorder())
			if got := controller.authorizedSession(ctx, tc.sessionID); got != tc.want {
				t.Fatalf("authorizedSession() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSaveSessionStateAuthenticatesRuntimeIDAndStoresByPublicID(t *testing.T) {
	store := &recordingSessionStateStore{}
	controller := NewProvisionerController(routedProvisionerManagerStub{}, nil, nil, nil, store)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPut, "/internal/session-state/session-a", strings.NewReader("state"))
	req.Header.Set(echo.HeaderAuthorization, "Bearer session-a-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetPath("/internal/session-state/:sessionId")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-a")

	if err := controller.SaveSessionState(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if store.savedID != "public-session" {
		t.Fatalf("saved session ID = %q, want public-session", store.savedID)
	}
}

func TestSaveTemplateSnapshotAuthenticatesRuntimeAndStoresByTemplateID(t *testing.T) {
	store := &recordingSessionStateStore{}
	controller := NewProvisionerController(routedProvisionerManagerStub{}, nil, nil, nil, store)
	controller.templates = &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{{ID: "tpl_snapshot_1", SnapshotID: "tpl_snapshot_1", SourceSessionID: "public-session", Status: entities.SessionContextTemplatePreparing}}}
	e := echo.New()
	req := httptest.NewRequest(http.MethodPut, "/internal/session-state/session-a?snapshot_id=tpl_snapshot_1", strings.NewReader("state"))
	req.Header.Set(echo.HeaderAuthorization, "Bearer session-a-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetPath("/internal/session-state/:sessionId")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-a")

	if err := controller.SaveSessionState(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNoContent || store.savedID != "tpl_snapshot_1" {
		t.Fatalf("status=%d saved ID=%q", rec.Code, store.savedID)
	}
}

type recordingTemplateSnapshotSaver struct {
	runtimeID, snapshotID, body string
}

func (s *recordingTemplateSnapshotSaver) SaveTemplateSnapshot(_ context.Context, runtimeID, snapshotID string, _ http.Header, body io.Reader) error {
	raw, _ := io.ReadAll(body)
	s.runtimeID, s.snapshotID, s.body = runtimeID, snapshotID, string(raw)
	return nil
}

func (s *recordingTemplateSnapshotSaver) LoadTemplateSnapshot(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("state")), nil
}

func TestSaveTemplateSnapshotUsesConfiguredParentSaver(t *testing.T) {
	saver := &recordingTemplateSnapshotSaver{}
	controller := NewProvisionerController(routedProvisionerManagerStub{}, nil, nil, nil, nil).WithTemplateSnapshotSaver(saver)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPut, "/internal/session-state/session-a?snapshot_id=tpl_snapshot_1", strings.NewReader("state"))
	req.Header.Set(echo.HeaderAuthorization, "Bearer session-a-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-a")

	if err := controller.SaveSessionState(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNoContent || saver.runtimeID != "session-a" || saver.snapshotID != "tpl_snapshot_1" || saver.body != "state" {
		t.Fatalf("status=%d saver=%+v", rec.Code, saver)
	}
}

func TestLoadTemplateSnapshotUsesConfiguredParentSaverWithoutLocalStore(t *testing.T) {
	saver := &recordingTemplateSnapshotSaver{}
	controller := NewProvisionerController(routedProvisionerManagerStub{}, nil, nil, nil, nil).WithTemplateSnapshotSaver(saver)
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/session-state/session-a?snapshot_id=tpl_snapshot_1", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer session-a-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetPath("/internal/session-state/:sessionId")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-a")

	if err := controller.LoadSessionState(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "state" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestSaveTemplateSnapshotRejectsInvalidTarget(t *testing.T) {
	store := &recordingSessionStateStore{}
	controller := NewProvisionerController(routedProvisionerManagerStub{}, nil, nil, nil, store)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPut, "/internal/session-state/session-a?snapshot_id=other-session", strings.NewReader("state"))
	req.Header.Set(echo.HeaderAuthorization, "Bearer session-a-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetPath("/internal/session-state/:sessionId")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-a")

	if err := controller.SaveSessionState(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusBadRequest || store.savedID != "" {
		t.Fatalf("status=%d saved ID=%q", rec.Code, store.savedID)
	}
}

func TestLoadTemplateSnapshotAuthenticatesRuntimeAndLoadsTemplateID(t *testing.T) {
	store := &recordingSessionStateStore{}
	controller := NewProvisionerController(routedProvisionerManagerStub{}, nil, nil, nil, store)
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/internal/session-state/session-a?snapshot_id=tpl_snapshot_1", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer session-a-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetPath("/internal/session-state/:sessionId")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-a")

	if err := controller.LoadSessionState(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || store.loadedID != "tpl_snapshot_1" {
		t.Fatalf("status=%d loaded ID=%q", rec.Code, store.loadedID)
	}
}

func TestTerminationSuspendUsesSessionScopedCredential(t *testing.T) {
	manager := &terminatingProvisionerManagerStub{}
	controller := NewProvisionerController(manager, nil, nil, nil, &recordingSessionStateStore{})
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/internal/session-state/session-a/terminate", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer session-a-token")
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetPath("/internal/session-state/:sessionId/terminate")
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-a")

	if err := controller.SuspendSessionOnTermination(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNoContent || manager.suspendedID != "session-a" {
		t.Fatalf("status=%d suspendedID=%q", rec.Code, manager.suspendedID)
	}
}

func TestSaveSessionStateRejectsSharedProvisionerCredential(t *testing.T) {
	for _, tc := range []struct {
		name       string
		manager    ProvisionerManager
		routes     repositories.SessionRouteRepository
		wantStatus int
		wantID     string
	}{
		{name: "mapped private runtime settings", manager: routedProvisionerManagerStub{}, wantStatus: http.StatusUnauthorized},
		{name: "mapped private runtime route", manager: scopedProvisionerManagerStub{}, routes: routedSessionRepositoryStub{}, wantStatus: http.StatusUnauthorized},
		{name: "unmapped public ID", manager: scopedProvisionerManagerStub{}, wantStatus: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingSessionStateStore{}
			controller := NewProvisionerController(tc.manager, nil, nil, tc.routes, store)
			e := echo.New()
			req := httptest.NewRequest(http.MethodPut, "/internal/session-state/session-a", strings.NewReader("state"))
			req.Header.Set(echo.HeaderAuthorization, "Bearer global-token")
			rec := httptest.NewRecorder()
			ctx := e.NewContext(req, rec)
			ctx.SetPath("/internal/session-state/:sessionId")
			ctx.SetParamNames("sessionId")
			ctx.SetParamValues("session-a")

			if err := controller.SaveSessionState(ctx); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if store.savedID != tc.wantID {
				t.Fatalf("saved session ID = %q, want %q", store.savedID, tc.wantID)
			}
		})
	}
}

func TestSessionSecretProvisionGrant(t *testing.T) {
	pc := &ProvisionerController{manager: scopedProvisionerManagerStub{}}
	for _, change := range []string{"", "request", "session", "revision", "pod", "credential"} {
		t.Run(change, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer session-a-token")
			rec := httptest.NewRecorder()
			ctx := echo.New().NewContext(req, rec)
			ctx.SetParamNames("sessionId")
			ctx.SetParamValues("session-a")
			g := provisionSecretGrant{req, "session-a", "v1", "pod"}
			p := &services.ProvisionRequest{SessionID: "session-a", RequestID: "v1", ClaimedBy: "pod", Status: "claimed"}
			switch change {
			case "request":
				ctx.SetRequest(req.Clone(req.Context()))
			case "session":
				p.SessionID = "other"
			case "revision":
				p.RequestID = "v2"
			case "pod":
				p.ClaimedBy = "other"
			case "credential":
				req.Header.Del("Authorization")
			}
			if err := pc.deliverProvisionSettings(ctx, g, p); err != nil {
				t.Fatal(err)
			}
			if change == "" {
				if rec.Code != http.StatusOK {
					t.Fatalf("valid grant status %d", rec.Code)
				}
			} else if rec.Code != http.StatusUnauthorized || rec.Body.Len() != 0 {
				t.Fatalf("reused grant status %d", rec.Code)
			}
		})
	}
}

func (scopedProvisionerManagerStub) CurrentProvisionClaim(context.Context, string, string, string) (*services.ProvisionRequest, bool) {
	return &services.ProvisionRequest{SessionID: "session-a", RequestID: "v1", ClaimedBy: "pod", Status: "claimed"}, true
}
