package controllers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type contextTemplateTunnel struct {
	managerID string
	request   *http.Request
	response  *http.Response
}

func (*contextTemplateTunnel) IsConnected(context.Context, string) bool { return true }
func (t *contextTemplateTunnel) Do(_ context.Context, managerID, _, _ string, req *http.Request) (*http.Response, error) {
	t.managerID = managerID
	t.request = req
	if t.response != nil {
		return t.response, nil
	}
	return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(http.NoBody)}, nil
}

func TestCheckpointTunneledRuntimeTargetsDirectRuntimeConnection(t *testing.T) {
	tunnel := &contextTemplateTunnel{}
	c := &SessionController{esmControlTunnel: tunnel}
	route := &repositories.SessionRoute{ManagerID: "manager-1", SessionID: "public-1", RemoteSessionID: "runtime-1", Transport: repositories.SessionRouteTransportDirectRuntime}
	if err := c.manageTunneledContextSnapshot(context.Background(), route, "tpl_snapshot", http.MethodPost); err != nil {
		t.Fatal(err)
	}
	if tunnel.managerID != "public-1" {
		t.Fatalf("manager ID=%q", tunnel.managerID)
	}
	if got := tunnel.request.URL.Query().Get("snapshot_id"); got != "tpl_snapshot" {
		t.Fatalf("snapshot ID=%q", got)
	}
}

func TestCheckpointTunneledRuntimePreservesFailureDetail(t *testing.T) {
	tunnel := &contextTemplateTunnel{response: &http.Response{
		StatusCode: http.StatusFailedDependency,
		Status:     "424 Failed Dependency",
		Body:       io.NopCloser(strings.NewReader("session setup failed")),
	}}
	c := &SessionController{esmControlTunnel: tunnel}
	route := &repositories.SessionRoute{SessionID: "public-1", RemoteSessionID: "runtime-1", Transport: repositories.SessionRouteTransportDirectRuntime}
	err := c.manageTunneledContextSnapshot(context.Background(), route, "tpl_snapshot", http.MethodPost)
	if err == nil || !strings.Contains(err.Error(), "session setup failed") {
		t.Fatalf("error=%v", err)
	}
}

type contextTemplateStateRepo struct {
	templates []*entities.SessionContextTemplate
	updateErr error
}

func (r *contextTemplateStateRepo) Create(context.Context, *entities.SessionContextTemplate) error {
	return nil
}
func (r *contextTemplateStateRepo) Get(_ context.Context, id string) (*entities.SessionContextTemplate, error) {
	for _, item := range r.templates {
		if item.ID == id {
			return item, nil
		}
	}
	return nil, nil
}
func (r *contextTemplateStateRepo) List(context.Context, repositories.SessionContextTemplateFilter) ([]*entities.SessionContextTemplate, error) {
	return r.templates, nil
}
func (r *contextTemplateStateRepo) Update(_ context.Context, item *entities.SessionContextTemplate) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	return nil
}
func (r *contextTemplateStateRepo) Delete(context.Context, *entities.SessionContextTemplate) error {
	return nil
}

type contextTemplateRouteRepo struct {
	repositories.SessionRouteRepository
	route *repositories.SessionRoute
}

func (r contextTemplateRouteRepo) Get(context.Context, string) (*repositories.SessionRoute, error) {
	return r.route, nil
}

type workspaceSnapshotManager struct {
	repositories.SessionManager
	source         entities.Session
	saved, deleted string
}

func (m *workspaceSnapshotManager) GetSessionManager() repositories.SessionManager { return m }
func (m *workspaceSnapshotManager) GetSession(string) entities.Session             { return m.source }
func (m *workspaceSnapshotManager) CreateSessionContextSnapshot(_ context.Context, _, id string) error {
	m.saved = id
	return nil
}
func (m *workspaceSnapshotManager) DeleteSessionContextSnapshot(_ context.Context, id string) error {
	m.deleted = id
	return nil
}

func TestSaveWorkspaceKeepsSourceOnFinalizeFailure(t *testing.T) {
	manager := &workspaceSnapshotManager{source: entities.NewProxySessionWithStatus("session-one", "alice", entities.ScopeUser, "", nil, time.Now(), "active")}
	repo := &contextTemplateStateRepo{updateErr: errors.New("update failed")}
	controller := &SessionController{sessionManagerProvider: manager, contextTemplateRepo: repo}
	ctx, _ := workspaceSaveRequest(t)
	var httpErr *echo.HTTPError
	if err := controller.SaveSessionAsWorkspace(ctx); !errors.As(err, &httpErr) || httpErr.Code != http.StatusInternalServerError {
		t.Fatalf("expected finalization failure, got %v", err)
	}
	if !strings.HasPrefix(manager.saved, "tpl_") || manager.deleted != manager.saved || manager.source.Status() != "active" {
		t.Fatalf("saved=%q deleted=%q source=%q", manager.saved, manager.deleted, manager.source.Status())
	}
}

func workspaceSaveRequest(t *testing.T) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/sessions/session-one/workspace", strings.NewReader(`{"name":"saved"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, rec)
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("session-one")
	authenticateWorkspaceTestRequest(t, ctx, nil)
	return ctx, rec
}

func TestSaveWorkspaceKeepsSource(t *testing.T) {
	route := &repositories.SessionRoute{SessionID: "session-one", UserID: "alice", Scope: "user", Status: "active", ManagerID: "manager", RemoteSessionID: "runtime"}
	pending := &entities.SessionContextTemplate{ID: "tpl_pending", SourceSessionID: route.SessionID, OwnerUserID: route.UserID, Status: entities.SessionContextTemplatePreparing}
	tunnel := &contextTemplateTunnel{}
	controller := &SessionController{
		sessionManagerProvider: sessionTTLDefaultManager{},
		contextTemplateRepo:    &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{pending}},
		sessionRouteRepo:       contextTemplateRouteRepo{route: route},
		esmControlTunnel:       tunnel,
	}
	ctx, rec := workspaceSaveRequest(t)
	if err := controller.SaveSessionAsWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusCreated || tunnel.request == nil || tunnel.request.Method != http.MethodPost || pending.Status != entities.SessionContextTemplatePreparing {
		t.Fatalf("expected a fresh snapshot, got %d %s", rec.Code, rec.Body)
	}
	if route.Status != "active" || route.ContextTemplateID != "" {
		t.Fatalf("source changed: %+v", route)
	}
}

func TestRecoverPendingContextTemplateForLegacyTombstone(t *testing.T) {
	template := &entities.SessionContextTemplate{ID: "tpl_one", SourceSessionID: "session-one", OwnerUserID: "alice", Status: entities.SessionContextTemplatePreparing}
	controller := &SessionController{contextTemplateRepo: &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{template}}}
	route := &repositories.SessionRoute{SessionID: template.SourceSessionID, UserID: "alice", Status: "templated", ContextTemplateID: template.ID}
	recovered, err := controller.recoverPendingContextTemplate(workspaceRecoveryTestContext(t), route.SessionID, route)
	if err != nil || recovered == nil || recovered.Status != entities.SessionContextTemplateReady {
		t.Fatalf("recovered=%+v err=%v", recovered, err)
	}
}

func TestResolveStartWorkspaceRejectsConflictingSources(t *testing.T) {
	controller := &SessionController{}
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/start", nil), httptest.NewRecorder())

	tests := []struct {
		name string
		req  entities.StartRequest
	}{
		{name: "workspace", req: entities.StartRequest{SrcSessionID: "source", WorkspaceID: "workspace"}},
		{name: "legacy workspace", req: entities.StartRequest{SrcSessionID: "source", ContextTemplateID: "workspace"}},
		{name: "resume", req: entities.StartRequest{SrcSessionID: "source", Params: &entities.SessionParams{ResumeFrom: "snapshot"}}},
		{name: "selector", req: entities.StartRequest{SrcSessionID: "source", WorkspaceSelector: &entities.WorkspaceSelector{Name: "base"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := controller.resolveStartWorkspace(ctx, &test.req, false)
			httpErr, ok := err.(*echo.HTTPError)
			if !ok || httpErr.Code != http.StatusBadRequest {
				t.Fatalf("error=%v, want HTTP 400", err)
			}
		})
	}
}

func TestUpdateWorkspaceReplacesTags(t *testing.T) {
	template := &entities.SessionContextTemplate{
		ID: "workspace-one", Name: "base", OwnerUserID: "alice", Scope: entities.ScopeUser,
		Tags: map[string]string{"old": "tag"}, Status: entities.SessionContextTemplateReady,
	}
	repo := &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{template}}
	controller := &SessionController{contextTemplateRepo: repo}
	req := httptest.NewRequest(http.MethodPatch, "/workspaces/workspace-one", strings.NewReader(`{"tags":{" purpose ":" slackbot ","environment":"production"}}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, recorder)
	ctx.SetPath("/workspaces/:workspaceId")
	ctx.SetParamNames("workspaceId")
	ctx.SetParamValues(template.ID)
	authenticateWorkspaceTestRequest(t, ctx, nil)

	if err := controller.UpdateWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || len(template.Tags) != 2 || template.Tags["purpose"] != "slackbot" || template.Tags["environment"] != "production" {
		t.Fatalf("status=%d tags=%v body=%s", recorder.Code, template.Tags, recorder.Body.String())
	}
}

func TestUpdateWorkspaceRejectsEmptyTagWithoutMutation(t *testing.T) {
	template := &entities.SessionContextTemplate{
		ID: "workspace-one", Name: "base", OwnerUserID: "alice", Scope: entities.ScopeUser,
		Tags: map[string]string{"purpose": "slackbot"}, Status: entities.SessionContextTemplateReady,
	}
	controller := &SessionController{contextTemplateRepo: &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{template}}}
	req := httptest.NewRequest(http.MethodPatch, "/workspaces/workspace-one", strings.NewReader(`{"tags":{"purpose":" "}}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	ctx.SetPath("/workspaces/:workspaceId")
	ctx.SetParamNames("workspaceId")
	ctx.SetParamValues(template.ID)
	authenticateWorkspaceTestRequest(t, ctx, nil)

	err := controller.UpdateWorkspace(ctx)
	httpErr, ok := err.(*echo.HTTPError)
	if !ok || httpErr.Code != http.StatusBadRequest {
		t.Fatalf("error=%v, want HTTP 400", err)
	}
	if len(template.Tags) != 1 || template.Tags["purpose"] != "slackbot" {
		t.Fatalf("rejected update mutated tags=%v", template.Tags)
	}
}

func TestResolveStartWorkspaceSelectorFollowsReplacement(t *testing.T) {
	repo := &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{{
		ID: "workspace-old", SnapshotID: "snapshot-old", Name: "slackbot-base", OwnerUserID: "alice",
		Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady, Tags: map[string]string{"purpose": "slackbot"},
	}}}
	controller := &SessionController{contextTemplateRepo: repo}
	newContext := func() echo.Context {
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/start", nil), httptest.NewRecorder())
		authenticateWorkspaceTestRequest(t, ctx, nil)
		return ctx
	}
	selector := &entities.WorkspaceSelector{Name: "slackbot-base", Tags: map[string]string{"purpose": "slackbot"}}
	first := entities.StartRequest{Scope: entities.ScopeUser, WorkspaceSelector: selector}
	workspace, err := controller.resolveStartWorkspace(newContext(), &first, false)
	if err != nil || workspace.ID != "workspace-old" || first.Params.ResumeFrom != "snapshot-old" {
		t.Fatalf("first resolution workspace=%+v request=%+v err=%v", workspace, first, err)
	}

	repo.templates = []*entities.SessionContextTemplate{{
		ID: "workspace-new", SnapshotID: "snapshot-new", Name: "slackbot-base", OwnerUserID: "alice",
		Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady, Tags: map[string]string{"purpose": "slackbot"},
	}}
	second := entities.StartRequest{Scope: entities.ScopeUser, WorkspaceSelector: selector}
	workspace, err = controller.resolveStartWorkspace(newContext(), &second, false)
	if err != nil || workspace.ID != "workspace-new" || second.Params.ResumeFrom != "snapshot-new" {
		t.Fatalf("replacement resolution workspace=%+v request=%+v err=%v", workspace, second, err)
	}
}

func TestResolveStartWorkspaceSelectorRejectsAmbiguousMatch(t *testing.T) {
	repo := &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{
		{ID: "one", Name: "base", OwnerUserID: "alice", Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady},
		{ID: "two", Name: "base", OwnerUserID: "alice", Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady},
	}}
	controller := &SessionController{contextTemplateRepo: repo}
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/start", nil), httptest.NewRecorder())
	authenticateWorkspaceTestRequest(t, ctx, nil)
	req := entities.StartRequest{Scope: entities.ScopeUser, WorkspaceSelector: &entities.WorkspaceSelector{Name: "base"}}
	_, err := controller.resolveStartWorkspace(ctx, &req, false)
	httpErr, ok := err.(*echo.HTTPError)
	if !ok || httpErr.Code != http.StatusConflict {
		t.Fatalf("error=%v, want HTTP 409", err)
	}
}

func TestResolveTeamWorkspaceForPersonalSession(t *testing.T) {
	template := &entities.SessionContextTemplate{
		ID: "workspace-team", SnapshotID: "tpl_team", SessionProfileID: "team-profile",
		Scope: entities.ScopeTeam, TeamID: "org/team", Status: entities.SessionContextTemplateReady,
	}
	controller := &SessionController{contextTemplateRepo: &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{template}}}
	for _, tt := range []struct {
		name       string
		teams      []string
		allow      bool
		wantStatus int
	}{
		{name: "disabled", teams: []string{"org/team"}, wantStatus: http.StatusBadRequest},
		{name: "non-member", allow: true, wantStatus: http.StatusForbidden},
		{name: "member", teams: []string{"org/team"}, allow: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			template.AllowPersonalUse = tt.allow
			ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/start", nil), httptest.NewRecorder())
			authenticateWorkspaceTestRequest(t, ctx, tt.teams)
			req := entities.StartRequest{Scope: entities.ScopeUser, WorkspaceID: template.ID}
			_, err := controller.resolveStartWorkspace(ctx, &req, false)
			if tt.wantStatus != 0 {
				if httpErr, ok := err.(*echo.HTTPError); !ok || httpErr.Code != tt.wantStatus {
					t.Fatalf("error=%v, want HTTP %d", err, tt.wantStatus)
				}
				return
			}
			if err != nil || req.Params == nil || req.Params.ResumeFrom != template.SnapshotID || req.SessionProfileID != "" {
				t.Fatalf("personal launch: request=%+v err=%v", req, err)
			}
		})
	}
}

func authenticateWorkspaceTestRequest(t *testing.T, ctx echo.Context, teams []string) {
	t.Helper()
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetResolvedTeamIDs(teams)
	ctx.Request().Header.Set("X-API-Key", "workspace-test")
	service := &MockAuthService{validateAPIKey: func(context.Context, string) (*entities.User, error) {
		return user, nil
	}}
	if err := auth.AuthMiddleware(&config.Config{}, service)(func(echo.Context) error { return nil })(ctx); err != nil {
		t.Fatal(err)
	}
}

func workspaceRecoveryTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/sessions/session-one/templateize", nil), httptest.NewRecorder())
	authenticateWorkspaceTestRequest(t, ctx, nil)
	return ctx.Request().Context()
}

type changedTemplateRepo struct{ *contextTemplateStateRepo }

func (r changedTemplateRepo) Get(ctx context.Context, id string) (*entities.SessionContextTemplate, error) {
	item, err := r.contextTemplateStateRepo.Get(ctx, id)
	if err != nil || item == nil {
		return nil, err
	}
	changed := *item
	changed.ResourceVersion = "2"
	return &changed, nil
}

func TestWorkspaceSelectorRejectsChangedVersion(t *testing.T) {
	repo := changedTemplateRepo{&contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{{
		ID: "tpl_selected", SnapshotID: "tpl_selected", Name: "base", OwnerUserID: "alice", Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady, ResourceVersion: "1",
	}}}}
	controller := &SessionController{contextTemplateRepo: repo}
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/start", nil), httptest.NewRecorder())
	authenticateWorkspaceTestRequest(t, ctx, nil)
	req := entities.StartRequest{Scope: entities.ScopeUser, WorkspaceSelector: &entities.WorkspaceSelector{Name: "base"}}
	_, err := controller.resolveStartWorkspace(ctx, &req, true)
	var httpErr *echo.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Code != http.StatusConflict || req.Params != nil {
		t.Fatalf("changed selection was not rejected before restore: %v", err)
	}
}

func TestManagerSnapshotGrantBinding(t *testing.T) {
	newRequest := func() echo.Context {
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
		ctx.SetParamNames("id", "sessionId", "snapshotId")
		ctx.SetParamValues("manager", "runtime", "tpl_one")
		return ctx
	}
	ctx := newRequest()
	grant := managerSnapshotGrant[snapshotDownload]{request: ctx.Request(), requestedManagerID: "manager", runtimeID: "runtime", snapshotID: "tpl_one"}
	if !grant.matches(ctx) || grant.matches(newRequest()) || (managerSnapshotGrant[snapshotDownload]{}).matches(ctx) {
		t.Fatal("invalid request binding")
	}
	for _, params := range [][]string{{"other", "runtime", "tpl_one"}, {"manager", "other", "tpl_one"}, {"manager", "runtime", "tpl_two"}} {
		ctx.SetParamValues(params...)
		if grant.matches(ctx) {
			t.Fatal("snapshot grant accepted different route")
		}
	}
}

func TestWorkspaceSnapshotFailureStatus(t *testing.T) {
	for _, transport := range []string{"", repositories.SessionRouteTransportDirectRuntime} {
		for status, want := range map[int]int{501: 422, 500: 503, 503: 503} {
			tunnel := &contextTemplateTunnel{response: &http.Response{StatusCode: status, Status: http.StatusText(status), Body: http.NoBody}}
			c := &SessionController{esmControlTunnel: tunnel}
			err := c.manageTunneledContextSnapshot(context.Background(), &repositories.SessionRoute{Transport: transport}, "tpl_snapshot", http.MethodPost)
			got := workspaceSnapshotError(err).(*echo.HTTPError)
			if got.Code != want || (want == 422 && got.Message != "template_unsupported") {
				t.Errorf("transport=%q upstream=%d: %v", transport, status, got)
			}
		}
	}
}
