package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

type importedWorkspaceRepo struct {
	created *entities.SessionContextTemplate
}

func (r *importedWorkspaceRepo) Create(_ context.Context, value *entities.SessionContextTemplate) error {
	copy := *value
	r.created = &copy
	return nil
}
func (r *importedWorkspaceRepo) Get(context.Context, string) (*entities.SessionContextTemplate, error) {
	return r.created, nil
}
func (*importedWorkspaceRepo) List(context.Context, repositories.SessionContextTemplateFilter) ([]*entities.SessionContextTemplate, error) {
	return nil, nil
}
func (*importedWorkspaceRepo) Update(context.Context, *entities.SessionContextTemplate) error {
	return nil
}
func (r *importedWorkspaceRepo) Delete(context.Context, *entities.SessionContextTemplate) error {
	r.created = nil
	return nil
}

type importedWorkspaceStore struct{ values map[string][]byte }

func (s *importedWorkspaceStore) Save(_ context.Context, id string, body io.Reader) error {
	data, err := io.ReadAll(body)
	if err == nil {
		s.values[id] = data
	}
	return err
}
func (s *importedWorkspaceStore) Load(_ context.Context, id string) (io.ReadCloser, error) {
	value, ok := s.values[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(value)), nil
}
func (s *importedWorkspaceStore) Delete(_ context.Context, id string) error {
	delete(s.values, id)
	return nil
}

func claudeImportContext(t *testing.T, transcript string, fields map[string]string) (echo.Context, *httptest.ResponseRecorder) {
	return claudeImportContextWithFilename(t, transcript, "conversation.jsonl", fields)
}

func claudeImportContextWithFilename(t *testing.T, transcript, filename string, fields map[string]string) (echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("transcript", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, transcript); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/workspaces/imports/claude", &body)
	req.Header.Set(echo.HeaderContentType, writer.FormDataContentType())
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, recorder)
	authenticateWorkspaceTestRequest(t, ctx, nil)
	return ctx, recorder
}

func TestImportClaudeWorkspaceInfersSessionIDFromFilename(t *testing.T) {
	const id = "claude-session-from-filename"
	ctx, recorder := claudeImportContextWithFilename(t, "{\"type\":\"summary\"}\n", id+".jsonl", nil)
	repo := &importedWorkspaceRepo{}
	store := &importedWorkspaceStore{values: map[string][]byte{}}
	controller := &SessionController{contextTemplateRepo: repo, sessionStateStore: store}
	if err := controller.ImportClaudeWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if repo.created == nil || repo.created.Name != "Claude session "+id {
		t.Fatalf("workspace=%+v", repo.created)
	}
	archive := store.values[repo.created.SnapshotID]
	home, cwd := t.TempDir(), t.TempDir()
	if err := sessionstate.Unpack(bytes.NewReader(archive), home, cwd); err != nil {
		t.Fatal(err)
	}
	assertImportedFile(t, filepath.Join(cwd, ".acp-session-id"), id)
	assertImportedFile(t, filepath.Join(home, sessionstate.ImportedClaudeTranscriptMarker), id)
	assertImportedFile(t, filepath.Join(home, ".claude", "projects", "-ccplant-import", id+".jsonl"), "{\"type\":\"summary\"}\n")
}

func TestImportClaudeWorkspaceCreatesAuthorizedMinimalSnapshot(t *testing.T) {
	id := "11111111-1111-1111-1111-111111111111"
	transcript := "{\"type\":\"user\",\"sessionId\":\"" + id + "\"}\n" +
		"{\"type\":\"assistant\",\"sessionId\":\"" + id + "\"}\n"
	ctx, recorder := claudeImportContext(t, transcript, map[string]string{"name": "Imported work"})
	repo := &importedWorkspaceRepo{}
	store := &importedWorkspaceStore{values: map[string][]byte{}}
	controller := &SessionController{contextTemplateRepo: repo, sessionStateStore: store}
	if err := controller.ImportClaudeWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if repo.created == nil || repo.created.AgentType != "claude-acp" || repo.created.OwnerUserID != "alice" || repo.created.Status != entities.SessionContextTemplateReady {
		t.Fatalf("workspace=%+v", repo.created)
	}
	archive := store.values[repo.created.SnapshotID]
	if len(archive) == 0 {
		t.Fatal("snapshot was not stored")
	}
	home, cwd := t.TempDir(), t.TempDir()
	if err := sessionstate.Unpack(bytes.NewReader(archive), home, cwd); err != nil {
		t.Fatal(err)
	}
	assertImportedFile(t, filepath.Join(cwd, ".acp-session-id"), id)
	assertImportedFile(t, filepath.Join(home, sessionstate.ImportedClaudeTranscriptMarker), id)
	assertImportedFile(t, filepath.Join(home, ".claude", "projects", "-ccplant-import", id+".jsonl"), transcript)
	var response entities.SessionContextTemplate
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || response.ID != repo.created.ID {
		t.Fatalf("response=%+v err=%v", response, err)
	}
}

func TestImportClaudeWorkspaceRejectsMixedSessionIDs(t *testing.T) {
	ctx, _ := claudeImportContext(t, "{\"sessionId\":\"one\"}\n{\"sessionId\":\"two\"}\n", nil)
	store := &importedWorkspaceStore{values: map[string][]byte{}}
	controller := &SessionController{contextTemplateRepo: &importedWorkspaceRepo{}, sessionStateStore: store}
	err := controller.ImportClaudeWorkspace(ctx)
	httpErr, ok := err.(*echo.HTTPError)
	if !ok || httpErr.Code != http.StatusBadRequest {
		t.Fatalf("error=%v", err)
	}
	if len(store.values) != 0 {
		t.Fatal("rejected transcript was persisted")
	}
}

func TestDeleteImportedClaudeWorkspaceUsesCentralSnapshotStore(t *testing.T) {
	workspace := &entities.SessionContextTemplate{
		ID: "tpl_imported", SourceSessionID: "import:tpl_imported", SnapshotID: "tpl_imported",
		OwnerUserID: "alice", Scope: entities.ScopeUser, AgentType: "claude-acp", Status: entities.SessionContextTemplateReady,
	}
	repo := &importedWorkspaceRepo{created: workspace}
	store := &importedWorkspaceStore{values: map[string][]byte{"tpl_imported": []byte("snapshot")}}
	controller := &SessionController{
		sessionManagerProvider: sessionTTLDefaultManager{}, contextTemplateRepo: repo, sessionStateStore: store,
	}
	req := httptest.NewRequest(http.MethodDelete, "/workspaces/tpl_imported", nil)
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, recorder)
	ctx.SetPath("/workspaces/:workspaceId")
	ctx.SetParamNames("workspaceId")
	ctx.SetParamValues("tpl_imported")
	authenticateWorkspaceTestRequest(t, ctx, nil)
	if err := controller.DeleteWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if repo.created != nil || len(store.values) != 0 {
		t.Fatalf("workspace metadata or snapshot remained: repo=%+v store=%v", repo.created, store.values)
	}
}

type directTemplateRoutes struct {
	repositories.SessionRouteRepository
	route *repositories.SessionRoute
}

func (r *directTemplateRoutes) Get(context.Context, string) (*repositories.SessionRoute, error) {
	return r.route, nil
}

func TestDeleteDirectTemplateUsesCentralSnapshotStore(t *testing.T) {
	workspace := &entities.SessionContextTemplate{
		ID: "tpl_direct", SourceSessionID: "session", SnapshotID: "tpl_direct",
		OwnerUserID: "alice", Scope: entities.ScopeUser, AgentType: "claude-acp", Status: entities.SessionContextTemplateReady,
	}
	repo := &importedWorkspaceRepo{created: workspace}
	store := &importedWorkspaceStore{values: map[string][]byte{"tpl_direct": []byte("snapshot")}}
	tunnel := &contextTemplateTunnel{}
	controller := &SessionController{
		esmControlTunnel:       tunnel,
		sessionRouteRepo:       &directTemplateRoutes{route: &repositories.SessionRoute{SessionID: "session", ManagerID: "manager-a", RemoteSessionID: "runner", Transport: repositories.SessionRouteTransportDirectRuntime}},
		sessionManagerProvider: sessionTTLDefaultManager{}, contextTemplateRepo: repo, sessionStateStore: store,
	}
	req := httptest.NewRequest(http.MethodDelete, "/workspaces/tpl_direct", nil)
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, recorder)
	ctx.SetPath("/workspaces/:workspaceId")
	ctx.SetParamNames("workspaceId")
	ctx.SetParamValues("tpl_direct")
	authenticateWorkspaceTestRequest(t, ctx, nil)
	if err := controller.DeleteWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if tunnel.request != nil {
		t.Fatal("forwarded snapshot deletion to manager")
	}
	if repo.created != nil || len(store.values) != 0 {
		t.Fatal("workspace metadata or snapshot remained")
	}
}

func assertImportedFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("%s=%q want %q", path, data, want)
	}
}
