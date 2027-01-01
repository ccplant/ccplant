package controllers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	sessionallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"k8s.io/client-go/kubernetes/fake"
)

type statusTestTunnel struct {
	beforeResponse func() error
	connected      map[string]bool
	mu             sync.Mutex
	requests       []string
}

type runnerInventoryTunnel struct {
	statusTestTunnel
}

type staticExternalRuntimeProfile struct {
	profile *sessionsettings.RuntimeProfile
}

func (p staticExternalRuntimeProfile) ExternalRuntimeProfile() *sessionsettings.RuntimeProfile {
	copy := *p.profile
	return &copy
}

func (t *runnerInventoryTunnel) Do(_ context.Context, _, _, _ string, req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests = append(t.requests, req.URL.String())
	t.mu.Unlock()
	body := `{"running_runner_ids":["session-a","direct-session"],"used_runner_ids":["session-a","direct-session"]}`
	status := http.StatusOK
	if strings.Contains(req.URL.Path, "/logs") {
		body = `{"lines":["hello"],"source":"direct-session"}`
	} else if req.Method == http.MethodDelete {
		body = ""
		status = http.StatusNoContent
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
}

func (t *statusTestTunnel) IsConnected(_ context.Context, id string) bool { return t.connected[id] }
func (t *statusTestTunnel) Do(_ context.Context, id, _, _ string, req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests = append(t.requests, req.URL.String())
	t.mu.Unlock()
	if t.beforeResponse != nil {
		if err := t.beforeResponse(); err != nil {
			return nil, err
		}
	}
	body := `{"version":"v1.2.3","running_runners":2,"used_runners":1}`
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
}

func TestManagerRuntimeProfileAndVersionAuthentication(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	manager := &core.Manager{
		ID: "manager-a", Name: "Manager A", Scope: core.ManagerScopeUser, OwnerID: "alice",
		Enabled: true, ConnectionTokenHash: tokenHash,
	}
	requireNoError(t, store.CreateManager(context.Background(), manager))
	provider := staticExternalRuntimeProfile{profile: &sessionsettings.RuntimeProfile{Version: 1}}
	controller := NewSessionPoolController(store, nil, provider)
	profileResult := callSessionPoolHandler(t, controller.GetManagerRuntimeProfile, http.MethodGet,
		"/internal/session-managers/manager-a/runtime-profile", nil,
		map[string]string{"id": "manager-a"}, map[string]string{"Authorization": "Bearer " + token})
	if profileResult.Code != http.StatusOK {
		t.Fatalf("runtime profile status=%d body=%s", profileResult.Code, profileResult.Body.String())
	}
	var snapshot sessionallocation.RuntimeProfileSnapshot
	decodeRecorder(t, profileResult, &snapshot)
	if snapshot.Revision == "" {
		t.Fatalf("runtime profile=%+v", snapshot)
	}
	versionResult := callSessionPoolHandler(t, controller.GetManagerVersion, http.MethodGet,
		"/internal/session-managers/manager-a/version", nil,
		map[string]string{"id": "manager-a"}, map[string]string{"Authorization": "Bearer " + token})
	if versionResult.Code != http.StatusOK || !strings.Contains(versionResult.Body.String(), `"version":`) {
		t.Fatalf("version status=%d body=%s", versionResult.Code, versionResult.Body.String())
	}
	unauthorizedVersion := callSessionPoolHandler(t, controller.GetManagerVersion, http.MethodGet,
		"/internal/session-managers/manager-a/version", nil,
		map[string]string{"id": "manager-a"}, map[string]string{"Authorization": "Bearer invalid"})
	if unauthorizedVersion.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized version status=%d body=%s", unauthorizedVersion.Code, unauthorizedVersion.Body.String())
	}

}

func TestSaveManagerManagedFilesPersistsInParentStore(t *testing.T) {
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	token, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	requireNoError(t, store.CreateManager(context.Background(), &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}))
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	assign := newPersistenceFixture(store)
	assign.add(t, routes, &portrepos.SessionRoute{SessionID: "session-a", RemoteSessionID: "runtime-a", ManagerID: "manager-a", UserID: "alice"})
	denied := callSessionPoolHandler(t, NewSessionPoolController(assign, routes).SaveManagerManagedFiles, http.MethodPut, "/?generation=1", nil, map[string]string{"id": "manager-a", "sessionId": "session-a"}, map[string]string{"Authorization": "Bearer " + token})
	if denied.Code != http.StatusUnauthorized {
		t.Fatal(denied.Code)
	}
	files := &managedFilesStoreStub{}
	controller := NewSessionPoolController(assign, routes).WithManagedFileStore(files)

	result := callSessionPoolHandler(t, controller.SaveManagerManagedFiles, http.MethodPut,
		"/internal/session-managers/manager-a/sessions/runtime-a/managed-files",
		map[string]any{"owner": "alice", "files": []map[string]any{{"path": "/home/agentapi/.codex/auth.json", "content": "updated"}}},
		map[string]string{"id": "manager-a", "sessionId": "session-a"},
		map[string]string{"Authorization": "Bearer fixture-runtime"})
	if result.Code != http.StatusNoContent {
		t.Fatalf("managed files status=%d body=%s", result.Code, result.Body.String())
	}
	if files.owner != "alice" || len(files.files) != 1 {
		t.Fatalf("persisted owner=%q files=%d", files.owner, len(files.files))
	}
}

func TestManagerTemplateSnapshotBindsWorkspaceToSessionRoute(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	_, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	manager := &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}
	requireNoError(t, store.CreateManager(ctx, manager))
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	assign := newPersistenceFixture(store)
	for _, route := range []*portrepos.SessionRoute{
		{SessionID: "source-session", RemoteSessionID: "source-runtime", ManagerID: manager.ID, UserID: "alice", Scope: string(entities.ScopeUser)},
		{SessionID: "restore-session", RemoteSessionID: "restore-runtime", ManagerID: manager.ID, UserID: "alice", Scope: string(entities.ScopeUser), ContextTemplateID: "tpl_ready"},
		{SessionID: "foreign-session", RemoteSessionID: "foreign-runtime", ManagerID: manager.ID, UserID: "alice", Scope: string(entities.ScopeUser), ContextTemplateID: "tpl_foreign"},
		{SessionID: "personal-session", RemoteSessionID: "personal-runtime", ManagerID: manager.ID, UserID: "alice", Scope: string(entities.ScopeUser), ContextTemplateID: "tpl_team"},
		{SessionID: "unbound-session", RemoteSessionID: "unbound-runtime", ManagerID: manager.ID, UserID: "alice", Scope: string(entities.ScopeUser)},
	} {
		assign.add(t, routes, route)
	}
	teamWorkspace := &entities.SessionContextTemplate{ID: "tpl_team", SnapshotID: "tpl_team", Scope: entities.ScopeTeam, TeamID: "org/team", Status: entities.SessionContextTemplateReady}
	templates := &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{
		teamWorkspace,
		{ID: "tpl_saving", SnapshotID: "tpl_saving", SourceSessionID: "source-session", OwnerUserID: "alice", Scope: entities.ScopeUser, Status: entities.SessionContextTemplatePreparing},
		{ID: "tpl_foreign_saving", SnapshotID: "tpl_foreign_saving", SourceSessionID: "other-session", OwnerUserID: "mallory", Scope: entities.ScopeUser, Status: entities.SessionContextTemplatePreparing},
		{ID: "tpl_ready", SnapshotID: "tpl_ready", SourceSessionID: "source-session", OwnerUserID: "alice", Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady},
		{ID: "tpl_other", SnapshotID: "tpl_other", SourceSessionID: "other-session", OwnerUserID: "mallory", Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady},
		{ID: "tpl_foreign", SnapshotID: "tpl_foreign", SourceSessionID: "foreign-source", OwnerUserID: "mallory", Scope: entities.ScopeUser, Status: entities.SessionContextTemplateReady},
	}}
	snapshots := &importedWorkspaceStore{values: map[string][]byte{
		"tpl_team": []byte("shared"), "tpl_ready": []byte("owned"), "tpl_other": []byte("other"), "tpl_foreign": []byte("foreign"),
	}}
	controller := NewSessionPoolController(assign, routes).
		WithSessionStateStore(snapshots).
		WithSessionContextTemplates(templates)
	headers := map[string]string{"Authorization": "Bearer fixture-runtime"}
	params := func(runtimeID, snapshotID string) map[string]string {
		return map[string]string{"id": manager.ID, "sessionId": strings.Replace(runtimeID, "-runtime", "-session", 1), "snapshotId": snapshotID}
	}

	ownedSave := callSessionPoolHandler(t, controller.SaveManagerTemplateSnapshot, http.MethodPut,
		"/internal/session-managers/manager-a/sessions/source-runtime/template-snapshots/tpl_saving",
		map[string]string{"snapshot": "owned"}, params("source-runtime", "tpl_saving"), headers)
	if ownedSave.Code != http.StatusNoContent {
		t.Fatalf("owned save status=%d body=%s", ownedSave.Code, ownedSave.Body.String())
	}
	if len(snapshots.values["tpl_saving"]) == 0 {
		t.Fatal("authorized snapshot was not saved")
	}
	foreignSave := callSessionPoolHandler(t, controller.SaveManagerTemplateSnapshot, http.MethodPut,
		"/internal/session-managers/manager-a/sessions/source-runtime/template-snapshots/tpl_foreign_saving",
		map[string]string{"snapshot": "foreign"}, params("source-runtime", "tpl_foreign_saving"), headers)
	if foreignSave.Code != http.StatusNotFound || len(snapshots.values["tpl_foreign_saving"]) != 0 {
		t.Fatalf("foreign save status=%d snapshot=%q", foreignSave.Code, snapshots.values["tpl_foreign_saving"])
	}

	readyOverwrite := callSessionPoolHandler(t, controller.SaveManagerTemplateSnapshot, http.MethodPut,
		"/internal/session-managers/manager-a/sessions/source-runtime/template-snapshots/tpl_ready",
		map[string]string{"snapshot": "replacement"}, params("source-runtime", "tpl_ready"), headers)
	if readyOverwrite.Code != http.StatusNotFound || string(snapshots.values["tpl_ready"]) != "owned" {
		t.Fatalf("ready overwrite status=%d snapshot=%q", readyOverwrite.Code, snapshots.values["tpl_ready"])
	}

	ownedLoad := callSessionPoolHandler(t, controller.LoadManagerTemplateSnapshot, http.MethodGet,
		"/internal/session-managers/manager-a/sessions/restore-runtime/template-snapshots/tpl_ready",
		nil, params("restore-runtime", "tpl_ready"), headers)
	if ownedLoad.Code != http.StatusOK || ownedLoad.Body.String() != "owned" {
		t.Fatalf("owned load status=%d body=%q", ownedLoad.Code, ownedLoad.Body.String())
	}

	for _, tc := range []struct {
		allow  bool
		status int
	}{
		{false, http.StatusNotFound},
		{true, http.StatusOK},
		{false, http.StatusNotFound},
	} {
		teamWorkspace.AllowPersonalUse = tc.allow
		result := callSessionPoolHandler(t, controller.LoadManagerTemplateSnapshot, http.MethodGet,
			"/internal/session-managers/manager-a/sessions/personal-runtime/template-snapshots/tpl_team",
			nil, params("personal-runtime", "tpl_team"), headers)
		if result.Code != tc.status {
			t.Fatalf("opt-in=%v: status=%d, want %d", tc.allow, result.Code, tc.status)
		}
	}

	for name, ids := range map[string][2]string{
		"known foreign snapshot": {"restore-runtime", "tpl_other"},
		"foreign user scope":     {"foreign-runtime", "tpl_foreign"},
		"unbound route":          {"unbound-runtime", "tpl_ready"},
	} {
		t.Run(name, func(t *testing.T) {
			runtimeID, snapshotID := ids[0], ids[1]
			result := callSessionPoolHandler(t, controller.LoadManagerTemplateSnapshot, http.MethodGet,
				"/internal/session-managers/manager-a/sessions/"+runtimeID+"/template-snapshots/"+snapshotID,
				nil, params(runtimeID, snapshotID), headers)
			if result.Code != http.StatusNotFound {
				t.Fatalf("cross-workspace load status=%d body=%s", result.Code, result.Body.String())
			}
		})
	}
}

func TestTemplateMatchesRouteScope(t *testing.T) {
	tests := []struct {
		name     string
		template *entities.SessionContextTemplate
		route    *portrepos.SessionRoute
		want     bool
	}{
		{"personal owner", &entities.SessionContextTemplate{Scope: entities.ScopeUser, OwnerUserID: "alice"}, &portrepos.SessionRoute{Scope: string(entities.ScopeUser), UserID: "alice"}, true},
		{"different personal owner", &entities.SessionContextTemplate{Scope: entities.ScopeUser, OwnerUserID: "mallory"}, &portrepos.SessionRoute{Scope: string(entities.ScopeUser), UserID: "alice"}, false},
		{"same team different actor", &entities.SessionContextTemplate{Scope: entities.ScopeTeam, TeamID: "org/team"}, &portrepos.SessionRoute{Scope: string(entities.ScopeTeam), TeamID: "org/team", UserID: "bob"}, true},
		{"different team", &entities.SessionContextTemplate{Scope: entities.ScopeTeam, TeamID: "org/other"}, &portrepos.SessionRoute{Scope: string(entities.ScopeTeam), TeamID: "org/team"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := templateMatchesRouteScope(tt.template, tt.route); got != tt.want {
				t.Fatalf("templateMatchesRouteScope()=%t, want %t", got, tt.want)
			}
		})
	}
}

func TestManagerAndRunnerLogsUseSeparateEndpoints(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	requestCtx := context.Background()
	requireNoError(t, store.CreateLogicalPool(requestCtx, &core.LogicalPool{Name: "managed", Enabled: true}))
	requireNoError(t, store.CreateManager(requestCtx, &core.Manager{ID: "manager-a", Enabled: true}))
	requireNoError(t, store.CreatePoolSupplier(requestCtx, &core.PoolSupplier{Pool: "managed", ManagerID: "manager-a", Enabled: true}))
	requireNoError(t, store.CreateBinding(requestCtx, &core.Binding{Pool: "managed", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleManage, Enabled: true}))
	requireNoError(t, store.CreateRunner(requestCtx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "managed", Status: core.RunnerRunning}))
	requireNoError(t, store.Enqueue(requestCtx, &core.Allocation{SessionID: "session-a", Pool: "managed", ManagerID: "manager-a", RunnerID: "runner-a", Status: core.AllocationRunning}))
	tunnel := &statusTestTunnel{connected: map[string]bool{"manager-a": true}}
	controller := NewSessionPoolController(store, nil).WithManagerTunnel(tunnel)
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")

	managerLogs := callSessionPoolHandlerAs(t, controller.GetManagerLogs, http.MethodGet, "/session-managers/manager-a/logs?tail=10", nil, map[string]string{"id": "manager-a"}, nil, user)
	if managerLogs.Code != http.StatusOK {
		t.Fatalf("manager logs status=%d body=%s", managerLogs.Code, managerLogs.Body.String())
	}
	runnerLogs := callSessionPoolHandlerAs(t, runnerTestUser(user, controller.GetRunnerLogs), http.MethodGet, "/session-runners/runner-a/logs?tail=20", nil, map[string]string{"id": "runner-a"}, nil, user)
	if runnerLogs.Code != http.StatusOK {
		t.Fatalf("runner logs status=%d body=%s", runnerLogs.Code, runnerLogs.Body.String())
	}

	tunnel.mu.Lock()
	defer tunnel.mu.Unlock()
	if len(tunnel.requests) != 2 || tunnel.requests[0] != "http://manager/internal/esm-management/logs?tail=10" || tunnel.requests[1] != "http://manager/internal/esm-management/logs?runner_id=runner-a&session_id=session-a&tail=20" {
		t.Fatalf("requests=%v", tunnel.requests)
	}
}

func TestManageBindingCanRestartAndUpgradeManager(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	requestCtx := context.Background()
	requireNoError(t, store.CreateLogicalPool(requestCtx, &core.LogicalPool{Name: "managed", Enabled: true}))
	requireNoError(t, store.CreateManager(requestCtx, &core.Manager{ID: "manager-a", Enabled: true}))
	requireNoError(t, store.CreatePoolSupplier(requestCtx, &core.PoolSupplier{Pool: "managed", ManagerID: "manager-a", Enabled: true}))
	requireNoError(t, store.CreateBinding(requestCtx, &core.Binding{Pool: "managed", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleManage, Enabled: true}))
	tunnel := &statusTestTunnel{connected: map[string]bool{"manager-a": true}}
	controller := NewSessionPoolController(store, nil).WithManagerTunnel(tunnel)
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")

	restart := callSessionPoolHandlerAs(t, controller.RestartManager, http.MethodPost, "/session-managers/manager-a/restart", nil, map[string]string{"id": "manager-a"}, nil, user)
	if restart.Code != http.StatusOK {
		t.Fatalf("restart status=%d body=%s", restart.Code, restart.Body.String())
	}
	upgrade := callSessionPoolHandlerAs(t, controller.UpgradeManager, http.MethodPost, "/session-managers/manager-a/upgrade", map[string]string{"version": "v0.3.516"}, map[string]string{"id": "manager-a"}, nil, user)
	if upgrade.Code != http.StatusOK {
		t.Fatalf("upgrade status=%d body=%s", upgrade.Code, upgrade.Body.String())
	}

	tunnel.mu.Lock()
	defer tunnel.mu.Unlock()
	if len(tunnel.requests) != 2 || tunnel.requests[0] != "http://manager/internal/esm-management/restart" || tunnel.requests[1] != "http://manager/internal/esm-management/upgrade" {
		t.Fatalf("requests=%v", tunnel.requests)
	}
}

func TestUseBindingCannotOperateManager(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	requestCtx := context.Background()
	requireNoError(t, store.CreateLogicalPool(requestCtx, &core.LogicalPool{Name: "managed", Enabled: true}))
	requireNoError(t, store.CreateManager(requestCtx, &core.Manager{ID: "manager-a", Enabled: true}))
	requireNoError(t, store.CreatePoolSupplier(requestCtx, &core.PoolSupplier{Pool: "managed", ManagerID: "manager-a", Enabled: true}))
	requireNoError(t, store.CreateBinding(requestCtx, &core.Binding{Pool: "managed", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleUse, Enabled: true}))
	controller := NewSessionPoolController(store, nil).WithManagerTunnel(&statusTestTunnel{connected: map[string]bool{"manager-a": true}})
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")

	result := callSessionPoolHandlerAs(t, controller.RestartManager, http.MethodPost, "/session-managers/manager-a/restart", nil, map[string]string{"id": "manager-a"}, nil, user)
	if result.Code != http.StatusNotFound {
		t.Fatalf("restart status=%d body=%s", result.Code, result.Body.String())
	}
}

func TestAdminManagerAndSessionLogs(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	requestCtx := context.Background()
	requireNoError(t, store.CreateManager(requestCtx, &core.Manager{Scope: core.ManagerScopeSystem, ID: "manager-a", Enabled: true}))
	tunnel := &statusTestTunnel{connected: map[string]bool{"manager-a": true}}
	controller := NewSessionPoolController(store, nil).WithManagerTunnel(tunnel)

	managerLogs := callSessionPoolHandler(t, controller.GetAdminManagerLogs, http.MethodGet, "/admin/session-managers/manager-a/logs?tail=11", nil, map[string]string{"id": "manager-a"}, nil)
	if managerLogs.Code != http.StatusOK {
		t.Fatalf("manager logs status=%d body=%s", managerLogs.Code, managerLogs.Body.String())
	}
	requireNoError(t, store.CreateRunner(requestCtx, &core.Runner{ID: "runner-a", Pool: "managed", ManagerID: "manager-a"}))
	requireNoError(t, store.Enqueue(requestCtx, &core.Allocation{SessionID: "session-a", RunnerID: "runner-a", Pool: "managed", ManagerID: "manager-a"}))
	sessionLogs := callSessionPoolHandler(t, runnerTestAdmin(t, controller.GetAdminRunnerLogs), http.MethodGet, "/admin/session-runners/runner-a/logs?manager_id=manager-a&session_id=session-a&tail=12", nil, map[string]string{"id": "runner-a"}, nil)
	if sessionLogs.Code != http.StatusOK {
		t.Fatalf("session logs status=%d body=%s", sessionLogs.Code, sessionLogs.Body.String())
	}

	tunnel.mu.Lock()
	defer tunnel.mu.Unlock()
	if len(tunnel.requests) != 2 || tunnel.requests[0] != "http://manager/internal/esm-management/logs?tail=11" || tunnel.requests[1] != "http://manager/internal/esm-management/logs?runner_id=runner-a&session_id=session-a&tail=12" {
		t.Fatalf("requests=%v", tunnel.requests)
	}
}

func TestListManageablePoolStatusFiltersPoolsAndFetchesLiveManagerStatus(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	ctx := context.Background()
	for _, pool := range []string{"managed", "use-only"} {
		requireNoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: pool, Enabled: true}))
	}
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "A", Enabled: true}))
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-b", Name: "B", Enabled: true}))
	requireNoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "managed", ManagerID: "manager-a", Enabled: true}))
	requireNoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "use-only", ManagerID: "manager-b", Enabled: true}))
	requireNoError(t, store.CreateBinding(ctx, &core.Binding{Pool: "managed", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleManage, Enabled: true}))
	requireNoError(t, store.CreateBinding(ctx, &core.Binding{Pool: "use-only", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleUse, Enabled: true}))
	controller := NewSessionPoolController(store, nil).WithManagerTunnel(&statusTestTunnel{connected: map[string]bool{"manager-a": true}})
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	rec := callSessionPoolHandlerAs(t, controller.ListManageablePoolStatus, http.MethodGet, "/session-pools/status", nil, nil, nil, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var result struct {
		Pools    []core.LogicalPool `json:"session_pools"`
		Managers []struct {
			Manager core.Manager           `json:"manager"`
			Online  bool                   `json:"online"`
			Status  map[string]interface{} `json:"status"`
		} `json:"session_managers"`
	}
	decodeRecorder(t, rec, &result)
	if len(result.Pools) != 1 || result.Pools[0].Name != "managed" {
		t.Fatalf("pools=%+v", result.Pools)
	}
	if len(result.Managers) != 1 || result.Managers[0].Manager.ID != "manager-a" || !result.Managers[0].Online || result.Managers[0].Status["version"] != "v1.2.3" {
		t.Fatalf("managers=%+v", result.Managers)
	}
	bindings, err := store.ListBindings(ctx, "managed")
	requireNoError(t, err)
	controller.WithManagerTunnel(&statusTestTunnel{connected: map[string]bool{"manager-a": true}, beforeResponse: func() error {
		return store.DeleteBinding(ctx, bindings[0].ID)
	}})
	rec = callSessionPoolHandlerAs(t, controller.ListManageablePoolStatus, http.MethodGet, "/session-pools/status", nil, nil, nil, user)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "v1.2.3") {
		t.Fatal("capacity returned after revocation")
	}

}

func TestCanManagePoolFromBindingsFailsClosedAtAuthorizationBoundary(t *testing.T) {
	member := entities.NewUser(entities.UserID("alice"), entities.UserTypeGitHub, "alice")
	member.SetGitHubInfo(entities.NewGitHubUserInfo(1, "alice", "", "", "", "", ""), []entities.GitHubTeamMembership{{Organization: "org", TeamSlug: "platform"}})
	tests := []struct {
		name     string
		bindings []*core.Binding
		want     bool
	}{
		{name: "exact user grant", bindings: []*core.Binding{{Pool: "target", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleManage, Enabled: true}}, want: true},
		{name: "authenticated team grant", bindings: []*core.Binding{{Pool: "target", SubjectType: core.SubjectTeam, SubjectID: "org/platform", Role: core.BindingRoleManage, Enabled: true}}, want: true},
		{name: "other pool cannot grant", bindings: []*core.Binding{{Pool: "other", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleManage, Enabled: true}}},
		{name: "unproven team cannot grant", bindings: []*core.Binding{{Pool: "target", SubjectType: core.SubjectTeam, SubjectID: "org/security", Role: core.BindingRoleManage, Enabled: true}}},
		{name: "use role cannot grant manage", bindings: []*core.Binding{{Pool: "target", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleUse, Enabled: true}}},
		{name: "disabled grant cannot authorize", bindings: []*core.Binding{{Pool: "target", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleManage, Enabled: false}}},
		{name: "all subject cannot manufacture manage", bindings: []*core.Binding{{Pool: "target", SubjectType: core.SubjectAll, Role: core.BindingRoleManage, Enabled: true}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := canManagePoolFromBindings(member, "target", test.bindings); got != test.want {
				t.Fatalf("canManagePoolFromBindings() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestCanManagePoolFromBindingsExhaustiveGrantPredicate(t *testing.T) {
	member := entities.NewUser(entities.UserID("alice"), entities.UserTypeGitHub, "alice")
	member.SetGitHubInfo(entities.NewGitHubUserInfo(1, "alice", "", "", "", "", ""), []entities.GitHubTeamMembership{{Organization: "org", TeamSlug: "platform"}})
	for _, pool := range []string{"target", "other"} {
		for _, subjectType := range []core.SubjectType{core.SubjectUser, core.SubjectTeam, core.SubjectAll} {
			for _, subjectID := range []string{"alice", "bob", "org/platform", "org/security", ""} {
				for _, role := range []core.BindingRole{core.BindingRoleUse, core.BindingRoleManage, core.BindingRoleManageAndUse, ""} {
					for _, enabled := range []bool{false, true} {
						binding := &core.Binding{Pool: pool, SubjectType: subjectType, SubjectID: subjectID, Role: role, Enabled: enabled}
						identityMatches := subjectType == core.SubjectUser && subjectID == "alice" || subjectType == core.SubjectTeam && subjectID == "org/platform"
						want := pool == "target" && enabled && role.GrantsManage() && identityMatches
						if got := canManagePoolFromBindings(member, "target", []*core.Binding{binding}); got != want {
							t.Fatalf("pool=%q subject=%q/%q role=%q enabled=%v: got %v, want %v", pool, subjectType, subjectID, role, enabled, got, want)
						}
					}
				}
			}
		}
	}
}

func TestAdminRunnerInventoryIncludesPooledAndDirectRunners(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	ctx := context.Background()
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux", Status: core.RunnerRunning}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "retired-runner", ManagerID: "manager-a", Pool: "linux", Status: core.RunnerDraining}))
	requireNoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux", ManagerID: "manager-a", RunnerID: "runner-a"}))
	tunnel := &runnerInventoryTunnel{statusTestTunnel: statusTestTunnel{connected: map[string]bool{"manager-a": true}}}
	controller := NewSessionPoolController(store, nil).WithManagerTunnel(tunnel).WithManagerLiveness(&testManagerLiveness{
		connected: map[string]bool{"manager-a": true, "session-a": true, "direct-session": true},
	})

	rec := callSessionPoolHandler(t, runnerTestAdmin(t, controller.ListAdminRunners), http.MethodGet, "/admin/session-runners", nil, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var result struct {
		Runners []adminRunnerInventoryItem `json:"session_runners"`
	}
	decodeRecorder(t, rec, &result)
	if len(result.Runners) != 2 {
		t.Fatalf("runners=%+v", result.Runners)
	}
	byID := map[string]adminRunnerInventoryItem{}
	for _, runner := range result.Runners {
		byID[runner.ID] = runner
	}
	if pooled := byID["runner-a"]; !pooled.FromPool || pooled.Pool != "linux" || pooled.SessionID != "session-a" || !pooled.Online || pooled.Connectivity.Source != "direct_runtime" || pooled.WorkloadState != workloadPresent || !pooled.ManagerOnline || pooled.ManagerConnectivity != runnerConnectivityOnline {
		t.Fatalf("pooled=%+v", pooled)
	}
	if direct := byID["direct-session"]; direct.FromPool || direct.SessionID != "direct-session" || direct.Status != core.RunnerRunning || !direct.Online {
		t.Fatalf("direct=%+v", direct)
	}

	logs := callSessionPoolHandler(t, runnerTestAdmin(t, controller.GetAdminRunnerLogs), http.MethodGet, "/admin/session-runners/direct-session/logs?manager_id=manager-a", nil, map[string]string{"id": "direct-session"}, nil)
	if logs.Code != http.StatusOK || !strings.Contains(logs.Body.String(), "hello") {
		t.Fatalf("logs status=%d body=%s", logs.Code, logs.Body.String())
	}
}

func TestAdminRunnerInventoryUsesDirectRuntimeWhenManagerIsUnconfirmed(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	ctx := context.Background()
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux", Status: core.RunnerRunning}))
	requireNoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux", ManagerID: "manager-a", RunnerID: "runner-a"}))
	controller := NewSessionPoolController(store, nil).WithManagerTunnel(&runnerInventoryTunnel{
		statusTestTunnel: statusTestTunnel{connected: map[string]bool{"manager-a": false}},
	}).WithManagerLiveness(&testManagerLiveness{connected: map[string]bool{"session-a": true}})

	rec := callSessionPoolHandler(t, runnerTestAdmin(t, controller.ListAdminRunners), http.MethodGet, "/admin/session-runners", nil, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var result struct {
		Runners []adminRunnerInventoryItem `json:"session_runners"`
	}
	decodeRecorder(t, rec, &result)
	if len(result.Runners) != 1 {
		t.Fatalf("runners=%+v", result.Runners)
	}
	runner := result.Runners[0]
	if !runner.Online || runner.Status != core.RunnerRunning || runner.Connectivity.State != runnerConnectivityOnline || runner.Connectivity.Source != "direct_runtime" || runner.ManagerOnline || runner.WorkloadState != workloadUnknown {
		t.Fatalf("runner=%+v", runner)
	}
}

func TestAdminRunnerInventoryUsesRunnerAPILivenessForIdleRunner(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	ctx := context.Background()
	now := time.Now().UTC()
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux", Status: core.RunnerIdle}))
	controller := NewSessionPoolController(store, nil)
	controller.now = func() time.Time { return now }

	rec := callSessionPoolHandler(t, runnerTestAdmin(t, controller.ListAdminRunners), http.MethodGet, "/admin/session-runners", nil, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var result struct {
		Runners []adminRunnerInventoryItem `json:"session_runners"`
	}
	decodeRecorder(t, rec, &result)
	if len(result.Runners) != 1 || !result.Runners[0].Online || result.Runners[0].Connectivity.Source != "runner_api" || result.Runners[0].ManagerOnline {
		t.Fatalf("runners=%+v", result.Runners)
	}
}

func TestAdminRunnerInventorySystemScopeExcludesUserAndTeamManagers(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	ctx := context.Background()
	for _, manager := range []*core.Manager{
		{ID: "system-manager", Scope: core.ManagerScopeSystem, Enabled: true},
		{ID: "user-manager", Scope: core.ManagerScopeUser, OwnerID: "alice", Enabled: true},
		{ID: "team-manager", Scope: core.ManagerScopeTeam, OwnerID: "team-a", Enabled: true},
	} {
		requireNoError(t, store.CreateManager(ctx, manager))
		requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: manager.ID + "-runner", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerIdle}))
	}
	controller := NewSessionPoolController(store, nil)
	rec := callSessionPoolHandler(t, runnerTestAdmin(t, controller.ListAdminRunners), http.MethodGet, "/admin/session-runners?scope=system", nil, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var result struct {
		Runners []adminRunnerInventoryItem `json:"session_runners"`
	}
	decodeRecorder(t, rec, &result)
	if len(result.Runners) != 1 || result.Runners[0].ManagerID != "system-manager" {
		t.Fatalf("runners=%+v", result.Runners)
	}

	logs := callSessionPoolHandler(t, controller.GetAdminManagerLogs, http.MethodGet, "/admin/session-managers/user-manager/logs", nil, map[string]string{"id": "user-manager"}, nil)
	if logs.Code != http.StatusNotFound {
		t.Fatalf("user manager logs status=%d body=%s", logs.Code, logs.Body.String())
	}
}

func TestSessionManagerHeartbeatCollectsExpiredDrainingRunners(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	requireNoError(t, store.CreateManager(ctx, manager))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "expired", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerDraining}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "local", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerDraining}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "allocated", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerDraining}))
	requireNoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux", ManagerID: manager.ID, RunnerID: "allocated"}))

	controller := NewSessionPoolController(store, nil)
	controller.now = func() time.Time { return time.Now().UTC().Add(sessionRunnerDrainingRetention + time.Minute) }
	localIDs := []string{"local"}
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"local_runner_ids": localIDs}, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	if _, err := store.GetRunner(ctx, "expired"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("expired draining runner was not collected: %v", err)
	}
	for _, id := range []string{"local", "allocated"} {
		if _, err := store.GetRunner(ctx, id); err != nil {
			t.Fatalf("protected draining runner %s was removed: %v", id, err)
		}
	}
}

func TestDeleteAdminRunnerDeletesManagerWorkloadAndParentRecords(t *testing.T) {
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux", Status: core.RunnerRunning}))
	requireNoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux", ManagerID: "manager-a", RunnerID: "runner-a"}))
	requireNoError(t, routes.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a", RemoteSessionID: "runner-a", ManagerID: "manager-a"}))
	tunnel := &runnerInventoryTunnel{statusTestTunnel: statusTestTunnel{connected: map[string]bool{"manager-a": true}}}
	controller := NewSessionPoolController(store, routes).WithManagerTunnel(tunnel)

	rec := callSessionPoolHandler(t, runnerTestAdmin(t, controller.DeleteAdminRunner), http.MethodDelete, "/admin/session-runners/runner-a?manager_id=manager-a", nil, map[string]string{"id": "runner-a"}, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := store.GetRunner(ctx, "runner-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("runner still exists: %v", err)
	}
	if _, err := store.GetAllocation(ctx, "session-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("allocation still exists: %v", err)
	}
	if route, err := routes.Get(ctx, "session-a"); err != nil || route != nil {
		t.Fatalf("route still exists: route=%+v err=%v", route, err)
	}
	tunnel.mu.Lock()
	defer tunnel.mu.Unlock()
	if len(tunnel.requests) != 1 || tunnel.requests[0] != "http://manager/internal/esm-management/runners/runner-a" {
		t.Fatalf("requests=%v", tunnel.requests)
	}
}

func TestDeleteAdminRunnerForceCleansOfflineManagerRecords(t *testing.T) {
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux", Status: core.RunnerRunning}))
	requireNoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux", ManagerID: "manager-a", RunnerID: "runner-a"}))
	requireNoError(t, routes.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a", RemoteSessionID: "runner-a", ManagerID: "manager-a"}))
	tunnel := &runnerInventoryTunnel{statusTestTunnel: statusTestTunnel{connected: map[string]bool{"manager-a": false}}}
	controller := NewSessionPoolController(store, routes).WithManagerTunnel(tunnel)

	refused := callSessionPoolHandler(t, runnerTestAdmin(t, controller.DeleteAdminRunner), http.MethodDelete, "/admin/session-runners/runner-a?manager_id=manager-a", nil, map[string]string{"id": "runner-a"}, nil)
	if refused.Code != http.StatusServiceUnavailable {
		t.Fatalf("non-force status=%d body=%s", refused.Code, refused.Body.String())
	}
	forced := callSessionPoolHandler(t, runnerTestAdmin(t, controller.DeleteAdminRunner), http.MethodDelete, "/admin/session-runners/runner-a?manager_id=manager-a&force=true", nil, map[string]string{"id": "runner-a"}, nil)
	if forced.Code != http.StatusNoContent {
		t.Fatalf("force status=%d body=%s", forced.Code, forced.Body.String())
	}
	if _, err := store.GetRunner(ctx, "runner-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("runner still exists: %v", err)
	}
	if _, err := store.GetAllocation(ctx, "session-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("allocation still exists: %v", err)
	}
	if route, err := routes.Get(ctx, "session-a"); err != nil || route != nil {
		t.Fatalf("route still exists: route=%+v err=%v", route, err)
	}
	tunnel.mu.Lock()
	defer tunnel.mu.Unlock()
	if len(tunnel.requests) != 0 {
		t.Fatalf("offline manager was contacted: requests=%v", tunnel.requests)
	}
}

// A retry after a partial delete finds no runner record. The allocation must
// still identify the session so its route and configuration are removed instead
// of surviving as an undeletable stale session.
func TestDeleteAdminRunnerCleansSessionWhenRunnerRecordIsAlreadyGone(t *testing.T) {
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true}))
	requireNoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux", ManagerID: "manager-a", RunnerID: "runner-a"}))
	requireNoError(t, store.Enqueue(ctx, &core.Allocation{SessionID: "other-manager", Pool: "linux", ManagerID: "manager-b", RunnerID: "runner-a"}))
	requireNoError(t, store.CreateConfiguration(ctx, &core.Configuration{SessionID: "session-a", Input: []byte(`{}`)}))
	requireNoError(t, routes.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a", RemoteSessionID: "remote-session", ManagerID: "manager-a"}))
	tunnel := &runnerInventoryTunnel{statusTestTunnel: statusTestTunnel{connected: map[string]bool{"manager-a": false}}}
	controller := NewSessionPoolController(store, routes).WithManagerTunnel(tunnel)

	rec := callSessionPoolHandler(t, runnerTestAdmin(t, controller.DeleteAdminRunner), http.MethodDelete, "/admin/session-runners/runner-a?manager_id=manager-a&force=true", nil, map[string]string{"id": "runner-a"}, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := store.GetAllocation(ctx, "session-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("allocation still exists: %v", err)
	}
	if _, err := store.GetAllocation(ctx, "other-manager"); err != nil {
		t.Fatalf("allocation owned by another manager was removed: %v", err)
	}
	if route, err := routes.Get(ctx, "session-a"); err != nil || route != nil {
		t.Fatalf("route still exists: route=%+v err=%v", route, err)
	}
	if _, err := store.GetConfiguration(ctx, "session-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("configuration still exists: %v", err)
	}
}

type testManagerLiveness struct {
	connected map[string]bool
}

type countingRunnerStore struct {
	core.Store
	claimCalls atomic.Int32
}

type managerAuthCountingStore struct {
	core.Store
	getManagerCalls atomic.Int32
}

func (s *managerAuthCountingStore) GetManager(ctx context.Context, id string) (*core.Manager, error) {
	s.getManagerCalls.Add(1)
	return s.Store.GetManager(ctx, id)
}

func TestManagerAuthenticationRechecksVerifiedCredential(t *testing.T) {
	base := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	requireNoError(t, base.CreateManager(context.Background(), &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}))
	store := &managerAuthCountingStore{Store: base}
	controller := NewSessionPoolController(store, nil)
	for range 2 {
		result := callSessionPoolHandler(t, controller.GetManagerVersion, http.MethodGet,
			"/internal/session-managers/manager-a/version", nil, map[string]string{"id": "manager-a"},
			map[string]string{"Authorization": "Bearer " + token})
		if result.Code != http.StatusOK {
			t.Fatalf("version status=%d body=%s", result.Code, result.Body.String())
		}
	}
	if calls := store.getManagerCalls.Load(); calls != 2 {
		t.Fatalf("GetManager calls=%d, want 2", calls)
	}
}

type concurrentHeartbeatLoadStore struct {
	core.Store
	started atomic.Int32
	release chan struct{}
}

func (s *concurrentHeartbeatLoadStore) wait() {
	s.started.Add(1)
	<-s.release
}

func (s *concurrentHeartbeatLoadStore) ListRunners(ctx context.Context, managerID string) ([]*core.Runner, error) {
	s.wait()
	return s.Store.ListRunners(ctx, managerID)
}

func (s *concurrentHeartbeatLoadStore) ListAllocations(ctx context.Context, managerID string) ([]*core.Allocation, error) {
	s.wait()
	return s.Store.ListAllocations(ctx, managerID)
}

func (s *concurrentHeartbeatLoadStore) ListPendingAllocations(context.Context) ([]*core.Allocation, error) {
	s.wait()
	return nil, nil
}

func (s *concurrentHeartbeatLoadStore) ListPoolSuppliers(ctx context.Context) ([]*core.PoolSupplier, error) {
	s.wait()
	return s.Store.ListPoolSuppliers(ctx)
}

func (s *concurrentHeartbeatLoadStore) ListLogicalPools(ctx context.Context) ([]*core.LogicalPool, error) {
	s.wait()
	return s.Store.ListLogicalPools(ctx)
}

func TestManagerHeartbeatLoadsIndependentStateConcurrently(t *testing.T) {
	base := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	requireNoError(t, base.CreateManager(context.Background(), &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}))
	store := &concurrentHeartbeatLoadStore{Store: base, release: make(chan struct{})}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- callSessionPoolHandler(t, NewSessionPoolController(store, nil).HeartbeatManager, http.MethodPost,
			"/internal/session-managers/manager-a/heartbeat", nil, map[string]string{"id": "manager-a"},
			map[string]string{"Authorization": "Bearer " + token})
	}()
	deadline := time.Now().Add(time.Second)
	for store.started.Load() < 5 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if started := store.started.Load(); started != 5 {
		close(store.release)
		t.Fatalf("concurrent loads started=%d, want 5", started)
	}
	close(store.release)
	if rec := <-result; rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func (s *countingRunnerStore) ClaimNext(ctx context.Context, pool, runnerID string, lease time.Duration) (*core.Allocation, bool, error) {
	s.claimCalls.Add(1)
	return s.Store.ClaimNext(ctx, pool, runnerID, lease)
}

func TestRunnerLongPollClaimsOnlyAfterPoolNotification(t *testing.T) {
	baseStore := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	store := &countingRunnerStore{Store: baseStore}
	notifier := infra.NewLocalAllocationNotifier()
	controller := NewSessionPoolController(store, nil).WithAllocationNotifier(notifier)
	now := time.Now().UTC()
	_, managerTokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	runnerToken, runnerTokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateManager(context.Background(), &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: managerTokenHash, LastHeartbeatAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunner(context.Background(), &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "managed", TokenHash: runnerTokenHash, Status: core.RunnerIdle}); err != nil {
		t.Fatal(err)
	}

	requireNoError(t, store.CreateLogicalPool(context.Background(), &core.LogicalPool{Name: "managed", Enabled: true}))
	requireNoError(t, store.CreatePoolSupplier(context.Background(), &core.PoolSupplier{Pool: "managed", ManagerID: "manager-a", Enabled: true}))
	resultCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		resultCh <- callSessionPoolHandler(t, controller.ClaimRunnerAllocation, http.MethodGet, "/internal/session-runners/allocations/next?wait=2s", nil, nil,
			map[string]string{"Authorization": "Bearer " + runnerToken, "X-Session-Runner-ID": "runner-a"})
	}()

	deadline := time.Now().Add(time.Second)
	for store.claimCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := store.claimCalls.Load(); got != 1 {
		t.Fatalf("claim calls before notification = %d, want 1", got)
	}
	time.Sleep(50 * time.Millisecond)
	if got := store.claimCalls.Load(); got != 1 {
		t.Fatalf("long poll queried the store without a notification: calls=%d", got)
	}
	if err := notifier.Notify(context.Background(), "other-pool"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	if got := store.claimCalls.Load(); got != 1 {
		t.Fatalf("notification for another pool triggered a claim: calls=%d", got)
	}
	if err := store.Enqueue(context.Background(), &core.Allocation{SessionID: "session-a", Pool: "managed"}); err != nil {
		t.Fatal(err)
	}
	if err := notifier.Notify(context.Background(), "managed"); err != nil {
		t.Fatal(err)
	}

	select {
	case result := <-resultCh:
		if result.Code != http.StatusOK {
			t.Fatalf("claim status=%d body=%s", result.Code, result.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("runner did not wake after allocation notification")
	}
	if got := store.claimCalls.Load(); got != 2 {
		t.Fatalf("claim calls after notification = %d, want 2", got)
	}
}

func TestSystemManagerRegistrationDoesNotConfigurePools(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	admin := entities.NewUser("admin-1", entities.UserTypeAdmin, "admin")
	requireNoError(t, admin.SetRoles([]entities.Role{entities.RoleAdmin}))

	issued := callSessionPoolHandlerAs(t, controller.IssueManagerRegistrationToken, http.MethodPost, "/session-managers/registration-tokens",
		map[string]any{"name": "kubernetes-dev", "scope": "system", "pool": "default", "default": true}, nil, nil, admin)
	if issued.Code != http.StatusCreated {
		t.Fatalf("issue status=%d body=%s", issued.Code, issued.Body.String())
	}
	var registration struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		Token string `json:"registration_token"`
	}
	decodeRecorder(t, issued, &registration)
	if registration.Manager.ID == "" || registration.Token == "" {
		t.Fatalf("invalid registration response: %s", issued.Body.String())
	}

	enrolled := callSessionPoolHandler(t, controller.EnrollManager, http.MethodPost, "/session-managers/enroll",
		map[string]any{"registration_token": registration.Token, "instance_id": "dev/session-manager", "name": "Native build host"}, nil, nil)
	if enrolled.Code != http.StatusOK {
		t.Fatalf("enroll status=%d body=%s", enrolled.Code, enrolled.Body.String())
	}
	var credentials struct {
		ID              string `json:"id"`
		ConnectionToken string `json:"connection_token"`
	}
	decodeRecorder(t, enrolled, &credentials)
	if credentials.ID != registration.Manager.ID || credentials.ConnectionToken == "" {
		t.Fatalf("invalid enrollment response: %s", enrolled.Body.String())
	}
	manager, err := store.GetManager(context.Background(), credentials.ID)
	if err != nil || manager.Name != "Native build host" {
		t.Fatalf("enrollment name = %q, err=%v", manager.Name, err)
	}
	if _, err := store.GetLogicalPool(context.Background(), "default"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("registration unexpectedly created a logical pool: %v", err)
	}
	if _, err := store.GetPoolSupplier(context.Background(), credentials.ID, "default"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("registration unexpectedly created a pool supplier: %v", err)
	}
	bindings, err := store.ListBindings(context.Background(), "default")
	if err != nil || len(bindings) != 0 {
		t.Fatalf("registration unexpectedly created pool bindings: bindings=%+v err=%v", bindings, err)
	}

	reused := callSessionPoolHandler(t, controller.EnrollManager, http.MethodPost, "/session-managers/enroll",
		map[string]any{"registration_token": registration.Token, "instance_id": "dev/session-manager"}, nil, nil)
	if reused.Code != http.StatusUnauthorized {
		t.Fatalf("registration token reuse status=%d body=%s", reused.Code, reused.Body.String())
	}
}

func TestCreatePoolSupplierRequiresManagerAuthorization(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	requireNoError(t, store.CreateManager(ctx, &core.Manager{
		ID: "manager-a", Name: "Manager A", Scope: core.ManagerScopeUser, OwnerID: "alice", Enabled: true,
	}))
	requireNoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}))
	requireNoError(t, store.CreateBinding(ctx, &core.Binding{
		Pool: "linux", SubjectType: core.SubjectUser, SubjectID: "bob", Role: core.BindingRoleManage, Enabled: true,
	}))
	bob := entities.NewUser(entities.UserID("bob"), entities.UserTypeAPIKey, "bob")

	result := callSessionPoolHandlerAs(t, controller.CreatePoolSupplier, http.MethodPost, "/session-pools/linux/suppliers/manager-a",
		map[string]any{"pool": "linux"}, map[string]string{"pool": "linux", "id": "manager-a"}, nil, bob)

	if result.Code != http.StatusNotFound {
		t.Fatalf("create supplier status=%d body=%s", result.Code, result.Body.String())
	}
	if _, err := store.GetPoolSupplier(ctx, "manager-a", "linux"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("supplier unexpectedly created: %v", err)
	}
}

func TestPoolSupplierMutationRequiresManagerAuthorization(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	requireNoError(t, store.CreateManager(ctx, &core.Manager{
		ID: "manager-a", Name: "Manager A", Scope: core.ManagerScopeTeam, OwnerID: "org/team", Enabled: true,
	}))
	requireNoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}))
	requireNoError(t, store.CreateBinding(ctx, &core.Binding{
		Pool: "linux", SubjectType: core.SubjectUser, SubjectID: "bob", Role: core.BindingRoleManage, Enabled: true,
	}))
	requireNoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{
		Pool: "linux", ManagerID: "manager-a", Weight: 1, Enabled: true,
	}))
	bob := entities.NewUser("bob", entities.UserTypeAPIKey, "bob")
	path := "/session-pools/linux/suppliers/manager-a"
	params := map[string]string{"pool": "linux", "id": "manager-a"}

	patched := callSessionPoolHandlerAs(t, controller.PatchPoolSupplier, http.MethodPatch, path,
		map[string]any{"weight": 7}, params, nil, bob)
	deleted := callSessionPoolHandlerAs(t, controller.DeletePoolSupplier, http.MethodDelete, path,
		nil, params, nil, bob)
	if patched.Code != http.StatusNotFound || deleted.Code != http.StatusNotFound {
		t.Fatalf("unauthorized supplier patch=%d delete=%d", patched.Code, deleted.Code)
	}
	supplier, err := store.GetPoolSupplier(ctx, "manager-a", "linux")
	requireNoError(t, err)
	if supplier.Weight != 1 || !supplier.Enabled {
		t.Fatalf("supplier changed: %+v", supplier)
	}
}

func TestPoolSupplierWeightCreatePatchAndValidation(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, Scope: core.ManagerScopeSystem}))
	requireNoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}))

	created := callSessionPoolHandler(t, controller.CreatePoolSupplier, http.MethodPost, "/session-pools/linux/suppliers/manager-a",
		map[string]any{"weight": 9}, map[string]string{"pool": "linux", "id": "manager-a"}, nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create weighted supplier status=%d body=%s", created.Code, created.Body.String())
	}
	var supplier core.PoolSupplier
	decodeRecorder(t, created, &supplier)
	if supplier.Weight != 9 {
		t.Fatalf("created supplier weight=%d, want 9", supplier.Weight)
	}

	invalid := callSessionPoolHandler(t, controller.PatchPoolSupplier, http.MethodPatch, "/session-pools/linux/suppliers/manager-a",
		map[string]any{"weight": 0}, map[string]string{"pool": "linux", "id": "manager-a"}, nil)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("zero weight patch status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	updated := callSessionPoolHandler(t, controller.PatchPoolSupplier, http.MethodPatch, "/session-pools/linux/suppliers/manager-a",
		map[string]any{"weight": 3}, map[string]string{"pool": "linux", "id": "manager-a"}, nil)
	if updated.Code != http.StatusOK {
		t.Fatalf("patch weighted supplier status=%d body=%s", updated.Code, updated.Body.String())
	}
	decodeRecorder(t, updated, &supplier)
	if supplier.Weight != 3 {
		t.Fatalf("updated supplier weight=%d, want 3", supplier.Weight)
	}
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (l *testManagerLiveness) TouchManager(_ context.Context, managerID, _ string) error {
	l.connected[managerID] = true
	return nil
}

func (l *testManagerLiveness) IsManagerConnected(_ context.Context, managerID string) (bool, error) {
	return l.connected[managerID], nil
}

func TestSessionManagerHeartbeatUsesSharedLivenessWithoutPersistingManager(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(context.Background(), manager); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetManager(context.Background(), manager.ID)
	if err != nil {
		t.Fatal(err)
	}
	liveness := &testManagerLiveness{connected: map[string]bool{}}
	controller := NewSessionPoolController(store, nil).WithManagerLiveness(liveness)

	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	after, err := store.GetManager(context.Background(), manager.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !liveness.connected[manager.ID] {
		t.Fatal("manager liveness was not refreshed")
	}
	if after.UpdatedAt != before.UpdatedAt || !after.LastHeartbeatAt.IsZero() {
		t.Fatalf("manager was unexpectedly persisted: before=%+v after=%+v", before, after)
	}
}

func TestSessionManagerHeartbeatRejectsStaleManagerID(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "generated-manager-id", Name: "Manager", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(context.Background(), manager); err != nil {
		t.Fatal(err)
	}
	controller := NewSessionPoolController(store, nil)

	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/stale-manager-id/heartbeat",
		nil, map[string]string{"id": "stale-manager-id"}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusUnauthorized {
		t.Fatal(result.Code)
	}
}

func TestSessionManagerHeartbeatCreatesDiagnosticSpans(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		requireNoError(t, provider.Shutdown(context.Background()))
	})

	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	requireNoError(t, store.CreateManager(context.Background(), manager))

	result := callSessionPoolHandler(t, NewSessionPoolController(store, nil).HeartbeatManager, http.MethodPost,
		"/internal/session-managers/manager-a/heartbeat", map[string]any{"local_runner_ids": []string{}},
		map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}

	spanNames := make(map[string]bool)
	for _, span := range recorder.Ended() {
		spanNames[span.Name()] = true
	}
	for _, want := range []string{
		"controllers.SessionPoolController.HeartbeatManager",
		"session_pool.heartbeat.update_manager_liveness",
		"session_pool.heartbeat.reconcile_missing_runners",
		"session_pool.heartbeat.find_orphaned_sessions",
		"session_pool.heartbeat.list_pool_suppliers",
		"session_pool.heartbeat.list_logical_pools",
		"session_pool.heartbeat.list_runners",
		"session_pool.heartbeat.list_manager_allocations",
		"session_pool.heartbeat.repair_manager_routes",
	} {
		if !spanNames[want] {
			t.Errorf("diagnostic span %q was not emitted; got %v", want, spanNames)
		}
	}
}

func TestSessionManagerHeartbeatRetiresStaleIdleRunners(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunner(ctx, &core.Runner{ID: "stale", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerIdle}); err != nil {
		t.Fatal(err)
	}
	controller := NewSessionPoolController(store, nil)
	controller.now = func() time.Time { return time.Now().UTC().Add(sessionRunnerHeartbeatTTL + time.Minute) }

	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	if runners, err := store.ListRunners(ctx, "linux"); err != nil || len(runners) != 1 || runners[0].Status != core.RunnerDraining {
		t.Fatalf("stale runner must remain fenced: runners=%+v err=%v", runners, err)
	}
	var heartbeat struct {
		Pools []*core.PoolSupplier `json:"pools"`
	}
	decodeRecorder(t, result, &heartbeat)
	if len(heartbeat.Pools) != 1 || heartbeat.Pools[0].TotalRunners != 0 || heartbeat.Pools[0].IdleRunners != 0 {
		t.Fatalf("unexpected heartbeat pools: %+v", heartbeat.Pools)
	}
}

func TestSessionManagerHeartbeatDisablesSupplierForDisabledLogicalPool(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true, MinIdle: 2}); err != nil {
		t.Fatal(err)
	}

	controller := NewSessionPoolController(store, nil)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	var heartbeat struct {
		Pools []*core.PoolSupplier `json:"pools"`
	}
	decodeRecorder(t, result, &heartbeat)
	if len(heartbeat.Pools) != 1 || heartbeat.Pools[0].Enabled {
		t.Fatalf("disabled logical pool remained enabled in heartbeat: %+v", heartbeat.Pools)
	}
}

func TestSessionManagerHeartbeatReportsPendingRunnerDemand(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, allocation := range []*core.Allocation{
		{SessionID: "plain", Pool: "linux", AuthorizedManagerIDs: []string{"manager-a"}},
		{SessionID: "dind", Pool: "linux", AuthorizedManagerIDs: []string{"manager-a"}, Requirements: map[string]string{"dind": "true"}},
		{SessionID: "other-manager", Pool: "linux", AuthorizedManagerIDs: []string{"manager-b"}},
	} {
		if err := store.Enqueue(ctx, allocation); err != nil {
			t.Fatal(err)
		}
	}

	controller := NewSessionPoolController(store, nil)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	var heartbeat struct {
		Pools []*core.PoolSupplier `json:"pools"`
	}
	decodeRecorder(t, result, &heartbeat)
	if len(heartbeat.Pools) != 1 || heartbeat.Pools[0].PendingRunners["false"] != 1 || heartbeat.Pools[0].PendingRunners["true"] != 1 {
		t.Fatalf("pending runner demand = %+v, want false=1 true=1", heartbeat.Pools)
	}
}

func TestSessionManagerHeartbeatReportsAllocatedRunnerIDs(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, runner := range []*core.Runner{
		{ID: "idle-runner", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerIdle},
		{ID: "allocated-runner", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerRunning},
	} {
		if err := store.CreateRunner(ctx, runner); err != nil {
			t.Fatal(err)
		}
	}
	controller := NewSessionPoolController(store, nil)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	var heartbeat struct {
		AllocatedRunnerIDs []string `json:"allocated_runner_ids"`
	}
	decodeRecorder(t, result, &heartbeat)
	if len(heartbeat.AllocatedRunnerIDs) != 1 || heartbeat.AllocatedRunnerIDs[0] != "allocated-runner" {
		t.Fatalf("allocated_runner_ids = %v", heartbeat.AllocatedRunnerIDs)
	}
}

func TestSessionManagerHeartbeatReportsPoliciesOnlyForActiveAllocations(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"active-runner", "missing-active-runner", "inactive-runner"} {
		if err := store.CreateRunner(ctx, &core.Runner{ID: id, ManagerID: manager.ID, Pool: "linux", Status: core.RunnerIdle}); err != nil {
			t.Fatal(err)
		}
	}
	settings, err := json.Marshal(sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{AgentType: "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Enqueue(ctx, &core.Allocation{SessionID: "active-session", Pool: "linux", ProvisionSettings: settings}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "active-runner"), "linux", "active-runner", time.Minute); err != nil || !found {
		t.Fatalf("claim active allocation: found=%v err=%v", found, err)
	}
	if err := store.Enqueue(ctx, &core.Allocation{SessionID: "missing-active-session", Pool: "linux", ProvisionSettings: settings}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "missing-active-runner"), "linux", "missing-active-runner", time.Minute); err != nil || !found {
		t.Fatalf("claim missing active allocation: found=%v err=%v", found, err)
	}
	if err := store.Enqueue(ctx, &core.Allocation{
		SessionID: "inactive-session", Pool: "linux", ManagerID: manager.ID,
		RunnerID: "inactive-runner", ProvisionSettings: settings,
	}); err != nil {
		t.Fatal(err)
	}

	controller := NewSessionPoolController(store, nil)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"local_runner_ids": []string{"active-runner", "inactive-runner"}}, map[string]string{"id": manager.ID},
		map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	var heartbeat struct {
		AllocatedRunnerPolicies map[string]sessionsettings.SessionMeta `json:"allocated_runner_policies"`
	}
	decodeRecorder(t, result, &heartbeat)
	if _, ok := heartbeat.AllocatedRunnerPolicies["active-runner"]; !ok {
		t.Fatalf("active runner policy missing: %v", heartbeat.AllocatedRunnerPolicies)
	}
	if _, ok := heartbeat.AllocatedRunnerPolicies["inactive-runner"]; ok {
		t.Fatalf("inactive runner policy was reported: %v", heartbeat.AllocatedRunnerPolicies)
	}
	if _, ok := heartbeat.AllocatedRunnerPolicies["missing-active-runner"]; ok {
		t.Fatalf("missing active runner policy was reported: %v", heartbeat.AllocatedRunnerPolicies)
	}
}

func TestSessionManagerHeartbeatReconcilesSuspendedSessionStatus(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	route := &portrepos.SessionRoute{SessionID: "public-a", RemoteSessionID: "remote-a", ManagerID: manager.ID, Status: "active"}
	if err := routes.Save(ctx, route); err != nil {
		t.Fatal(err)
	}
	controller := NewSessionPoolController(store, routes)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"session_statuses": map[string]string{"remote-a": "suspended"}}, map[string]string{"id": manager.ID},
		map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	updated, err := routes.Get(ctx, "public-a")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "suspended" || updated.StatusUpdatedAt.IsZero() {
		t.Fatalf("route status=%q updated_at=%v", updated.Status, updated.StatusUpdatedAt)
	}
}

func TestSessionManagerHeartbeatReturnsOnlySessionsAbsentFromParentRoutes(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	token, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	manager := &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}
	requireNoError(t, store.CreateManager(ctx, manager))
	requireNoError(t, routes.Save(ctx, &portrepos.SessionRoute{
		SessionID: "public-a", RemoteSessionID: "remote-a", ManagerID: manager.ID, Status: "active",
	}))
	requireNoError(t, routes.Save(ctx, &portrepos.SessionRoute{
		SessionID: "other", RemoteSessionID: "other-remote", ManagerID: "manager-b", Status: "active",
	}))

	result := callSessionPoolHandler(t, NewSessionPoolController(store, routes).HeartbeatManager,
		http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"session_statuses": map[string]string{
			"public-a": "", "remote-a": "", "other": "", "orphan-b": "", "orphan-a": "error",
		}}, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	var response struct {
		OrphanedSessionIDs []string `json:"orphaned_session_ids"`
	}
	decodeRecorder(t, result, &response)
	if got, want := response.OrphanedSessionIDs, []string{"orphan-a", "orphan-b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orphaned_session_ids=%v, want %v", got, want)
	}
}

func TestHeartbeatDoesNotDeleteNativeRunnerBeforeAllocationAckCreatesRoute(t *testing.T) {
	statuses := map[string]string{
		"leased-runner":    "creating",
		"claimed-runner":   "creating",
		"running-runner":   "running",
		"completed-runner": "stopped",
		"other-manager":    "creating",
		"unknown-runner":   "creating",
	}
	allocations := []*core.Allocation{
		{ManagerID: "manager-a", RunnerID: "leased-runner", Status: core.AllocationLeased},
		{ManagerID: "manager-a", RunnerID: "claimed-runner", Status: core.AllocationClaimed},
		{ManagerID: "manager-a", RunnerID: "running-runner", Status: core.AllocationRunning},
		{ManagerID: "manager-a", RunnerID: "completed-runner", Status: core.AllocationCompleted},
		{ManagerID: "manager-b", RunnerID: "other-manager", Status: core.AllocationLeased},
	}

	got := findOrphanedManagerSessionIDsInRoutes("manager-a", statuses, nil, allocations)
	want := []string{"completed-runner", "other-manager", "unknown-runner"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("orphaned session IDs = %v, want %v", got, want)
	}
}

type countingSessionRouteRepository struct {
	portrepos.SessionRouteRepository
	listCalls atomic.Int32
}

func (r *countingSessionRouteRepository) List(ctx context.Context, userID string) ([]*portrepos.SessionRoute, error) {
	r.listCalls.Add(1)
	return r.SessionRouteRepository.List(ctx, userID)
}

func TestSessionManagerHeartbeatSharesRouteSnapshot(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	baseRoutes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	routes := &countingSessionRouteRepository{SessionRouteRepository: baseRoutes}
	token, tokenHash, err := newSessionRunnerToken()
	requireNoError(t, err)
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}))
	requireNoError(t, baseRoutes.Save(ctx, &portrepos.SessionRoute{
		SessionID: "public-a", RemoteSessionID: "remote-a", ManagerID: "manager-a", Status: "active",
	}))

	result := callSessionPoolHandler(t, NewSessionPoolController(store, routes).HeartbeatManager,
		http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"session_statuses": map[string]string{"remote-a": "running"}},
		map[string]string{"id": "manager-a"}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	if calls := routes.listCalls.Load(); calls != 1 {
		t.Fatalf("route List calls=%d, want 1", calls)
	}
}

func TestSessionManagerHeartbeatDoesNotOverwriteSuspendedRouteWithStopped(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	statusUpdatedAt := time.Now().Add(-time.Minute)
	route := &portrepos.SessionRoute{
		SessionID: "public-a", RemoteSessionID: "remote-a", ManagerID: manager.ID,
		Status: "suspended", StatusUpdatedAt: statusUpdatedAt,
	}
	if err := routes.Save(ctx, route); err != nil {
		t.Fatal(err)
	}
	controller := NewSessionPoolController(store, routes)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"session_statuses": map[string]string{"remote-a": "stopped"}}, map[string]string{"id": manager.ID},
		map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	updated, err := routes.Get(ctx, "public-a")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "suspended" || !updated.StatusUpdatedAt.Equal(statusUpdatedAt) {
		t.Fatalf("route status=%q updated_at=%v, want suspended at %v", updated.Status, updated.StatusUpdatedAt, statusUpdatedAt)
	}
}

func TestSessionManagerHeartbeatDoesNotOverwriteResumingRouteWithStopped(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	route := &portrepos.SessionRoute{SessionID: "public-a", RemoteSessionID: "remote-a", ManagerID: manager.ID, Status: "resuming"}
	if err := routes.Save(ctx, route); err != nil {
		t.Fatal(err)
	}
	controller := NewSessionPoolController(store, routes)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"session_statuses": map[string]string{"remote-a": "stopped"}}, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	updated, err := routes.Get(ctx, "public-a")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "resuming" {
		t.Fatalf("route status=%q, want resuming", updated.Status)
	}
}

func TestSessionManagerHeartbeatPreservesAllocatedRunnersMissingFromLocalInventory(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, runner := range []*core.Runner{
		{ID: "live-running", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerRunning},
		{ID: "missing-running", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerRunning},
		{ID: "missing-idle", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerIdle},
	} {
		if err := store.CreateRunner(ctx, runner); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Enqueue(ctx, &core.Allocation{SessionID: "stale-session", Pool: "linux", RunnerID: "missing-running"}); err != nil {
		t.Fatal(err)
	}

	controller := NewSessionPoolController(store, nil)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		map[string]any{"local_runner_ids": []string{"live-running", "missing-idle"}}, map[string]string{"id": manager.ID},
		map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	if _, err := store.GetRunner(ctx, "missing-running"); err != nil {
		t.Fatalf("missing running runner was deleted: %v", err)
	}
	if _, err := store.GetAllocation(ctx, "stale-session"); err != nil {
		t.Fatalf("allocation recovery data was deleted: %v", err)
	}
	for _, id := range []string{"live-running", "missing-idle"} {
		if _, err := store.GetRunner(ctx, id); err != nil {
			t.Fatalf("runner %s was unexpectedly deleted: %v", id, err)
		}
	}
}

func TestSessionManagerHeartbeatRepairsMissingRunnerRoute(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := infra.NewStore(kvstore.NewKubernetesStore(client), "test")
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(ctx, manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: manager.ID, Pool: "linux", Status: core.RunnerIdle}); err != nil {
		t.Fatal(err)
	}
	if err := store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux"}); err != nil {
		t.Fatal(err)
	}
	allocation, found, err := store.ClaimNext(testRunnerClaim(ctx, store, "runner-a"), "linux", "runner-a", time.Minute)
	if err != nil || !found {
		t.Fatalf("claim allocation: found=%v err=%v", found, err)
	}
	if _, err := store.Acknowledge(testRunnerResult(ctx, store, "runner-a", allocation, core.AllocationClaimed), allocation.SessionID, "runner-a", allocation.LeaseID); err != nil {
		t.Fatal(err)
	}
	if err := routes.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a", ManagerID: "manager-a"}); err != nil {
		t.Fatal(err)
	}

	controller := NewSessionPoolController(store, routes)
	result := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
	if result.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", result.Code, result.Body.String())
	}
	route, err := routes.Get(ctx, "session-a")
	if err != nil || route.RemoteSessionID != "runner-a" {
		t.Fatalf("route was not repaired: route=%+v err=%v", route, err)
	}
}

func TestRunnerPollRefreshesLastSeen(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	now := time.Now().UTC().Add(time.Hour)
	controller.now = func() time.Time { return now }
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux", TokenHash: tokenHash, Status: core.RunnerIdle}); err != nil {
		t.Fatal(err)
	}
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Session-Runner-ID", "runner-a")
	if _, err := controller.authenticateRunner(e.NewContext(req, httptest.NewRecorder())); err != nil {
		t.Fatal(err)
	}
	runner, err := store.GetRunner(ctx, "runner-a")
	if err != nil || !runner.LastSeen.Equal(now) {
		t.Fatalf("runner last seen was not refreshed: runner=%+v err=%v", runner, err)
	}
}

func TestSessionPoolRunnerClaimLifecycle(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)

	token, hash, err := newSessionRunnerToken()
	requireNoError(t, err)
	requireNoError(t, store.CreateManager(context.Background(), &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: hash}))
	created := struct{ ConnectionToken string }{token}
	previousVersion := buildinfo.Version
	buildinfo.Version = "v2.4.0"
	t.Cleanup(func() { buildinfo.Version = previousVersion })
	heartbeatResult := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": "manager-a"}, map[string]string{"Authorization": "Bearer " + created.ConnectionToken})
	if heartbeatResult.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", heartbeatResult.Code, heartbeatResult.Body.String())
	}
	var heartbeat struct {
		UpstreamVersion string `json:"upstream_version"`
	}
	decodeRecorder(t, heartbeatResult, &heartbeat)
	if heartbeat.UpstreamVersion != "v2.4.0" {
		t.Fatalf("upstream_version = %q", heartbeat.UpstreamVersion)
	}
	if _, err := store.GetManager(context.Background(), "manager-a"); err != nil {
		t.Fatalf("created manager not persisted: %v", err)
	}

	manager, err := store.GetManager(context.Background(), "manager-a")
	requireNoError(t, err)
	manager.Scope = core.ManagerScopeSystem
	requireNoError(t, store.UpdateManager(context.Background(), manager))
	logicalPoolResult := callSessionPoolHandler(t, controller.CreateLogicalPool, http.MethodPost, "/admin/session-pools",
		map[string]any{"name": "linux"}, nil, nil)
	if logicalPoolResult.Code != http.StatusCreated {
		t.Fatalf("create logical pool status=%d body=%s", logicalPoolResult.Code, logicalPoolResult.Body.String())
	}
	poolResult := callSessionPoolHandler(t, controller.CreatePoolSupplier, http.MethodPost, "/session-pools/linux/suppliers/manager-a",
		map[string]any{"pool": "linux", "min_idle": 1, "max_runners": 2}, map[string]string{"id": "manager-a", "pool": "linux"}, nil)
	if poolResult.Code != http.StatusCreated {
		t.Fatalf("create pool status=%d body=%s", poolResult.Code, poolResult.Body.String())
	}
	pool, err := store.GetPoolSupplier(context.Background(), "manager-a", "linux")
	if err != nil || !pool.Enabled {
		t.Fatalf("pool should default enabled: pool=%+v err=%v", pool, err)
	}

	bindingResult := callSessionPoolHandler(t, controller.CreateBinding, http.MethodPost, "/admin/session-pools/linux/bindings",
		map[string]any{"subject_type": "team", "subject_id": "acme/platform"}, map[string]string{"pool": "linux"}, nil)
	if bindingResult.Code != http.StatusCreated {
		t.Fatalf("create binding status=%d body=%s", bindingResult.Code, bindingResult.Body.String())
	}
	bindings, err := store.ListBindings(context.Background(), "linux")
	if err != nil || len(bindings) != 2 || !bindings[0].Enabled || !bindings[1].Enabled {
		t.Fatalf("binding should default enabled: bindings=%+v err=%v", bindings, err)
	}

	registerResult := callSessionPoolHandler(t, controller.RegisterRunner, http.MethodPost, "/internal/session-runners/register",
		map[string]any{"runner_id": "runner-a", "pool": "linux", "pod_name": "pod-a", "capabilities": map[string]string{"dind": "true"}}, nil,
		map[string]string{"Authorization": "Bearer " + created.ConnectionToken, "X-Session-Manager-ID": "manager-a"})
	if registerResult.Code != http.StatusCreated {
		t.Fatalf("register runner status=%d body=%s", registerResult.Code, registerResult.Body.String())
	}
	var registered struct {
		RunnerToken string `json:"runner_token"`
	}
	decodeRecorder(t, registerResult, &registered)
	runner, err := store.GetRunner(context.Background(), "runner-a")
	if err != nil || runner.Capabilities["dind"] != "true" {
		t.Fatalf("runner capabilities not persisted: runner=%+v err=%v", runner, err)
	}

	if err := store.Enqueue(context.Background(), &core.Allocation{SessionID: "session-a", Pool: "linux", RuntimeToken: "runtime-secret", Requirements: map[string]string{"dind": "true"}}); err != nil {
		t.Fatal(err)
	}
	claimResult := callSessionPoolHandler(t, controller.ClaimRunnerAllocation, http.MethodGet, "/internal/session-runners/allocations/next?wait=0s",
		nil, nil, map[string]string{"Authorization": "Bearer " + registered.RunnerToken, "X-Session-Runner-ID": "runner-a"})
	if claimResult.Code != http.StatusOK {
		t.Fatalf("claim status=%d body=%s", claimResult.Code, claimResult.Body.String())
	}
	type claimResponse struct {
		Allocation   core.Allocation `json:"allocation"`
		LeaseID      string          `json:"lease_id"`
		RuntimeToken string          `json:"runtime_token"`
	}
	var claim claimResponse
	decodeRecorder(t, claimResult, &claim)
	if claim.LeaseID == "" || claim.RuntimeToken != "runtime-secret" {
		t.Fatalf("invalid claim response: %+v", claim)
	}

	// Simulate losing the successful response before acknowledging the lease.
	retry := callSessionPoolHandler(t, controller.ClaimRunnerAllocation, http.MethodGet, "/internal/session-runners/allocations/next?wait=0s",
		nil, nil, map[string]string{"Authorization": "Bearer " + registered.RunnerToken, "X-Session-Runner-ID": "runner-a"})
	if retry.Code != http.StatusOK {
		t.Fatalf("retry claim status=%d", retry.Code)
	}
	var replay claimResponse
	decodeRecorder(t, retry, &replay)
	if replay.LeaseID != claim.LeaseID || replay.RuntimeToken != claim.RuntimeToken || replay.Allocation.Generation != claim.Allocation.Generation || replay.Allocation.SessionID != claim.Allocation.SessionID {
		t.Fatal("retry did not return the original allocation")
	}

	ackResult := callSessionPoolHandler(t, controller.AckRunnerAllocation, http.MethodPost, "/internal/session-runners/allocations/session-a/ack",
		map[string]any{"lease_id": claim.LeaseID, "allocation_id": claim.Allocation.AllocationID, "generation": claim.Allocation.Generation}, map[string]string{"sessionId": "session-a"},
		map[string]string{"Authorization": "Bearer " + registered.RunnerToken, "X-Session-Runner-ID": "runner-a"})
	if ackResult.Code != http.StatusOK {
		t.Fatalf("ack status=%d body=%s", ackResult.Code, ackResult.Body.String())
	}
	runner, err = store.GetRunner(context.Background(), "runner-a")
	if err != nil || runner.Status != core.RunnerRunning {
		t.Fatalf("runner should be running: runner=%+v err=%v", runner, err)
	}
}

func TestRunnerCannotClaimWhileManagerHeartbeatIsStaleAndRecoversAutomatically(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	now := time.Now().UTC()
	controller.now = func() time.Time { return now }

	managerToken, managerTokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{
		ID: "manager-a", Name: "Manager A", Enabled: true,
		ConnectionTokenHash: managerTokenHash, LastHeartbeatAt: now.Add(-sessionManagerHeartbeatTTL - time.Second),
	}
	if err := store.CreateManager(context.Background(), manager); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(context.Background(), &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(context.Background(), &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	runnerToken, runnerTokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunner(context.Background(), &core.Runner{ID: "runner-a", ManagerID: manager.ID, Pool: "linux", TokenHash: runnerTokenHash, Status: core.RunnerIdle}); err != nil {
		t.Fatal(err)
	}
	if err := store.Enqueue(context.Background(), &core.Allocation{SessionID: "session-a", Pool: "linux"}); err != nil {
		t.Fatal(err)
	}

	headers := map[string]string{"Authorization": "Bearer " + runnerToken, "X-Session-Runner-ID": "runner-a"}
	stale := callSessionPoolHandler(t, controller.ClaimRunnerAllocation, http.MethodGet, "/internal/session-runners/allocations/next?wait=0s", nil, nil, headers)
	if stale.Code != http.StatusServiceUnavailable {
		t.Fatalf("stale manager claim status=%d body=%s", stale.Code, stale.Body.String())
	}

	heartbeat := callSessionPoolHandler(t, controller.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat",
		nil, map[string]string{"id": "manager-a"}, map[string]string{"Authorization": "Bearer " + managerToken})
	if heartbeat.Code != http.StatusOK {
		t.Fatalf("recovery heartbeat status=%d body=%s", heartbeat.Code, heartbeat.Body.String())
	}
	recovered := callSessionPoolHandler(t, controller.ClaimRunnerAllocation, http.MethodGet, "/internal/session-runners/allocations/next?wait=0s", nil, nil, headers)
	if recovered.Code != http.StatusOK {
		t.Fatalf("recovered manager claim status=%d body=%s", recovered.Code, recovered.Body.String())
	}
}

func TestCreateClusterWidePoolBinding(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	if err := store.CreateLogicalPool(context.Background(), &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	result := callSessionPoolHandler(t, controller.CreateBinding, http.MethodPost, "/admin/session-pools/linux/bindings",
		map[string]any{"subject_type": "all"}, map[string]string{"pool": "linux"}, nil)
	if result.Code != http.StatusCreated {
		t.Fatalf("create cluster-wide binding status=%d body=%s", result.Code, result.Body.String())
	}
	bindings, err := store.ListBindings(context.Background(), "linux")
	if err != nil || len(bindings) != 1 || bindings[0].SubjectType != core.SubjectAll || bindings[0].SubjectID != "" {
		t.Fatalf("unexpected cluster-wide binding: bindings=%+v err=%v", bindings, err)
	}
	duplicate := callSessionPoolHandler(t, controller.CreateBinding, http.MethodPost, "/admin/session-pools/linux/bindings",
		map[string]any{"subject_type": "all"}, map[string]string{"pool": "linux"}, nil)
	if duplicate.Code != http.StatusConflict {
		t.Fatalf("duplicate cluster-wide binding status=%d body=%s", duplicate.Code, duplicate.Body.String())
	}

	invalid := callSessionPoolHandler(t, controller.CreateBinding, http.MethodPost, "/admin/session-pools/linux/bindings",
		map[string]any{"subject_type": "all", "subject_id": "unexpected"}, map[string]string{"pool": "linux"}, nil)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("cluster-wide binding with subject ID status=%d body=%s", invalid.Code, invalid.Body.String())
	}
}

func TestBindingWeightAndMaxConcurrentValidationAndPatch(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	if err := store.CreateLogicalPool(context.Background(), &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	invalid := callSessionPoolHandler(t, controller.CreateBinding, http.MethodPost, "/admin/session-pools/linux/bindings",
		map[string]any{"subject_type": "user", "subject_id": "alice", "max_concurrent": -1}, map[string]string{"pool": "linux"}, nil)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("negative max_concurrent status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	invalid = callSessionPoolHandler(t, controller.CreateBinding, http.MethodPost, "/admin/session-pools/linux/bindings",
		map[string]any{"subject_type": "user", "subject_id": "alice", "weight": 0}, map[string]string{"pool": "linux"}, nil)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("non-positive weight status=%d body=%s", invalid.Code, invalid.Body.String())
	}

	created := callSessionPoolHandler(t, controller.CreateBinding, http.MethodPost, "/admin/session-pools/linux/bindings",
		map[string]any{"subject_type": "user", "subject_id": "alice", "weight": 10, "max_concurrent": 2}, map[string]string{"pool": "linux"}, nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create binding status=%d body=%s", created.Code, created.Body.String())
	}
	bindings, err := store.ListBindings(context.Background(), "linux")
	if err != nil || len(bindings) != 1 || bindings[0].Weight != 10 || bindings[0].MaxConcurrent != 2 {
		t.Fatalf("created binding quota: bindings=%+v err=%v", bindings, err)
	}

	patched := callSessionPoolHandler(t, controller.PatchBinding, http.MethodPatch, "/admin/session-pools/linux/bindings/"+bindings[0].ID,
		map[string]any{"weight": 20, "max_concurrent": 4}, map[string]string{"pool": "linux", "bindingId": bindings[0].ID}, nil)
	if patched.Code != http.StatusOK {
		t.Fatalf("patch binding status=%d body=%s", patched.Code, patched.Body.String())
	}
	bindings, err = store.ListBindings(context.Background(), "linux")
	if err != nil || bindings[0].Weight != 20 || bindings[0].MaxConcurrent != 4 {
		t.Fatalf("patched binding quota: bindings=%+v err=%v", bindings, err)
	}
}

func TestPoolCreatorReceivesManageAndUseBinding(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	alice := entities.NewUser(entities.UserID("alice"), entities.UserTypeAdmin, "alice")
	requireNoError(t, alice.SetRoles([]entities.Role{entities.RoleAdmin}))
	bob := entities.NewUser(entities.UserID("bob"), entities.UserTypeAPIKey, "bob")

	created := callSessionPoolHandlerAs(t, controller.CreateLogicalPool, http.MethodPost, "/session-pools",
		map[string]any{"name": "linux"}, nil, nil, alice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create pool status=%d body=%s", created.Code, created.Body.String())
	}
	bindings, err := store.ListBindings(context.Background(), "linux")
	if err != nil || len(bindings) != 1 || bindings[0].SubjectType != core.SubjectUser || bindings[0].SubjectID != "alice" || bindings[0].Role != core.BindingRoleManageAndUse {
		t.Fatalf("creator manage-and-use binding missing: bindings=%+v err=%v", bindings, err)
	}

	denied := callSessionPoolHandlerAs(t, controller.PatchLogicalPool, http.MethodPatch, "/session-pools/linux",
		map[string]any{"enabled": false}, map[string]string{"pool": "linux"}, nil, bob)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("non-manager patch status=%d body=%s", denied.Code, denied.Body.String())
	}

	granted := callSessionPoolHandlerAs(t, controller.CreateBinding, http.MethodPost, "/session-pools/linux/bindings",
		map[string]any{"subject_type": "user", "subject_id": "bob", "role": "manage"}, map[string]string{"pool": "linux"}, nil, alice)
	if granted.Code != http.StatusCreated {
		t.Fatalf("grant manage status=%d body=%s", granted.Code, granted.Body.String())
	}
	allowed := callSessionPoolHandlerAs(t, controller.PatchLogicalPool, http.MethodPatch, "/session-pools/linux",
		map[string]any{"enabled": false}, map[string]string{"pool": "linux"}, nil, bob)
	if allowed.Code != http.StatusOK {
		t.Fatalf("manager patch status=%d body=%s", allowed.Code, allowed.Body.String())
	}
}

func TestCreateLogicalPoolRequiresAdministratorOrTeamMembership(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	member := entities.NewUser(entities.UserID("member"), entities.UserTypeAPIKey, "member")

	result := callSessionPoolHandlerAs(t, controller.CreateLogicalPool, http.MethodPost, "/session-pools",
		map[string]any{"name": "shared"}, nil, nil, member)
	if result.Code != http.StatusForbidden {
		t.Fatalf("create pool status=%d body=%s", result.Code, result.Body.String())
	}

	teamMember := entities.NewUser(entities.UserID("alice"), entities.UserTypeGitHub, "alice")
	teamMember.SetGitHubInfo(entities.NewGitHubUserInfo(1, "alice", "", "", "", "", ""), []entities.GitHubTeamMembership{{Organization: "org", TeamSlug: "platform"}})
	result = callSessionPoolHandlerAs(t, controller.CreateLogicalPool, http.MethodPost, "/session-pools",
		map[string]any{"name": "team-pool", "team_id": "org/platform"}, nil, nil, teamMember)
	if result.Code != http.StatusCreated {
		t.Fatalf("team member create pool status=%d body=%s", result.Code, result.Body.String())
	}
	bindings, err := store.ListBindings(context.Background(), "team-pool")
	if err != nil || len(bindings) != 1 || bindings[0].SubjectType != core.SubjectTeam || bindings[0].SubjectID != "org/platform" || bindings[0].Role != core.BindingRoleManageAndUse {
		t.Fatalf("team manage-and-use binding missing: bindings=%+v err=%v", bindings, err)
	}

	result = callSessionPoolHandlerAs(t, controller.CreateLogicalPool, http.MethodPost, "/session-pools",
		map[string]any{"name": "other-team-pool", "team_id": "org/security"}, nil, nil, teamMember)
	if result.Code != http.StatusForbidden {
		t.Fatalf("other team create pool status=%d body=%s", result.Code, result.Body.String())
	}
}

func TestListAvailablePoolsUsesSelectedTeamBinding(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	requireNoError(t, store.CreateManager(ctx, &core.Manager{
		ID: "manager-a", Name: "Manager A", Enabled: true, LastHeartbeatAt: time.Now().UTC(),
	}))
	requireNoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "team-linux", Enabled: true}))
	requireNoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{
		Pool: "team-linux", ManagerID: "manager-a", Enabled: true,
	}))
	requireNoError(t, store.CreateBinding(ctx, &core.Binding{
		Pool: "team-linux", SubjectType: core.SubjectTeam, SubjectID: "acme/platform",
		Role: core.BindingRoleManageAndUse, Enabled: true,
	}))

	member := entities.NewUser(entities.UserID("alice"), entities.UserTypeGitHub, "alice")
	member.SetGitHubInfo(entities.NewGitHubUserInfo(1, "alice", "", "", "", "", ""), []entities.GitHubTeamMembership{
		{Organization: "acme", TeamSlug: "platform"},
	})

	personal := callSessionPoolHandlerAs(t, controller.ListAvailablePools, http.MethodGet,
		"/available-session-pools", nil, nil, nil, member)
	if personal.Code != http.StatusOK || bytes.Contains(personal.Body.Bytes(), []byte(`"name":"team-linux"`)) {
		t.Fatalf("personal pools status=%d body=%s", personal.Code, personal.Body.String())
	}

	team := callSessionPoolHandlerAs(t, controller.ListAvailablePools, http.MethodGet,
		"/available-session-pools?team_id=acme%2Fplatform", nil, nil, nil, member)
	if team.Code != http.StatusOK || !bytes.Contains(team.Body.Bytes(), []byte(`"name":"team-linux"`)) {
		t.Fatalf("team pools status=%d body=%s", team.Code, team.Body.String())
	}

	forbidden := callSessionPoolHandlerAs(t, controller.ListAvailablePools, http.MethodGet,
		"/available-session-pools?team_id=acme%2Fsecurity", nil, nil, nil, member)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("other team pools status=%d body=%s", forbidden.Code, forbidden.Body.String())
	}
}

func TestCreateBindingAcceptsMultipleRoles(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	alice := entities.NewUser(entities.UserID("alice"), entities.UserTypeAdmin, "alice")
	requireNoError(t, alice.SetRoles([]entities.Role{entities.RoleAdmin}))
	created := callSessionPoolHandlerAs(t, controller.CreateLogicalPool, http.MethodPost, "/session-pools",
		map[string]any{"name": "linux"}, nil, nil, alice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create pool status=%d body=%s", created.Code, created.Body.String())
	}

	result := callSessionPoolHandlerAs(t, controller.CreateBinding, http.MethodPost, "/session-pools/linux/bindings",
		map[string]any{"subject_type": "user", "subject_id": "bob", "roles": []string{"manage", "use"}}, map[string]string{"pool": "linux"}, nil, alice)
	if result.Code != http.StatusCreated {
		t.Fatalf("create multi-role binding status=%d body=%s", result.Code, result.Body.String())
	}
	var binding core.Binding
	if err := json.Unmarshal(result.Body.Bytes(), &binding); err != nil {
		t.Fatal(err)
	}
	if !binding.GrantsManage() || !binding.GrantsUse() || len(binding.Roles) != 2 {
		t.Fatalf("multi-role binding not preserved: %+v", binding)
	}
}

func TestLastEnabledManageBindingCannotBeRemoved(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	alice := entities.NewUser(entities.UserID("alice"), entities.UserTypeAdmin, "alice")
	requireNoError(t, alice.SetRoles([]entities.Role{entities.RoleAdmin}))
	created := callSessionPoolHandlerAs(t, controller.CreateLogicalPool, http.MethodPost, "/session-pools",
		map[string]any{"name": "linux"}, nil, nil, alice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create pool status=%d body=%s", created.Code, created.Body.String())
	}
	bindings, err := store.ListBindings(context.Background(), "linux")
	if err != nil || len(bindings) != 1 {
		t.Fatalf("creator binding: bindings=%+v err=%v", bindings, err)
	}
	binding := bindings[0]

	for name, patch := range map[string]map[string]any{
		"disable": {"enabled": false},
		"demote":  {"role": "use"},
	} {
		t.Run(name, func(t *testing.T) {
			result := callSessionPoolHandlerAs(t, controller.PatchBinding, http.MethodPatch, "/session-pools/linux/bindings/"+binding.ID,
				patch, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, alice)
			if result.Code != http.StatusConflict {
				t.Fatalf("status=%d body=%s", result.Code, result.Body.String())
			}
		})
	}
	deleted := callSessionPoolHandlerAs(t, controller.DeleteBinding, http.MethodDelete, "/session-pools/linux/bindings/"+binding.ID,
		nil, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, alice)
	if deleted.Code != http.StatusConflict {
		t.Fatalf("delete last manage binding status=%d body=%s", deleted.Code, deleted.Body.String())
	}

	second := &core.Binding{Pool: "linux", SubjectType: core.SubjectUser, SubjectID: "bob", Role: core.BindingRoleManage, Enabled: true}
	if err := store.CreateBinding(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	deleted = callSessionPoolHandlerAs(t, controller.DeleteBinding, http.MethodDelete, "/session-pools/linux/bindings/"+binding.ID,
		nil, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, alice)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete manage binding with successor status=%d body=%s", deleted.Code, deleted.Body.String())
	}
}

func TestAllBindingCannotManagePool(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	alice := entities.NewUser(entities.UserID("alice"), entities.UserTypeAdmin, "alice")
	requireNoError(t, alice.SetRoles([]entities.Role{entities.RoleAdmin}))
	created := callSessionPoolHandlerAs(t, controller.CreateLogicalPool, http.MethodPost, "/session-pools",
		map[string]any{"name": "linux"}, nil, nil, alice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create pool status=%d body=%s", created.Code, created.Body.String())
	}
	result := callSessionPoolHandlerAs(t, controller.CreateBinding, http.MethodPost, "/session-pools/linux/bindings",
		map[string]any{"subject_type": "all", "role": "manage"}, map[string]string{"pool": "linux"}, nil, alice)
	if result.Code != http.StatusBadRequest {
		t.Fatalf("all manage binding status=%d body=%s", result.Code, result.Body.String())
	}
}

func TestUseBindingCanListPoolAndOnlyToggleOwnUsage(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	if err := store.CreateLogicalPool(context.Background(), &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	binding := &core.Binding{Pool: "linux", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleUse, Enabled: true}
	if err := store.CreateBinding(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	alice := entities.NewUser(entities.UserID("alice"), entities.UserTypeAPIKey, "alice")

	pools := callSessionPoolHandlerAs(t, controller.ListPools, http.MethodGet, "/session-pools", nil, nil, nil, alice)
	if pools.Code != http.StatusOK {
		t.Fatalf("list pools status=%d body=%s", pools.Code, pools.Body.String())
	}
	listed := callSessionPoolHandlerAs(t, controller.ListBindings, http.MethodGet, "/session-pools/linux/bindings", nil, map[string]string{"pool": "linux"}, nil, alice)
	if listed.Code != http.StatusOK {
		t.Fatalf("list bindings status=%d body=%s", listed.Code, listed.Body.String())
	}

	patched := callSessionPoolHandlerAs(t, controller.PatchBinding, http.MethodPatch, "/session-pools/linux/bindings/"+binding.ID,
		map[string]any{"enabled": false}, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, alice)
	if patched.Code != http.StatusOK {
		t.Fatalf("toggle use binding status=%d body=%s", patched.Code, patched.Body.String())
	}
	forbidden := callSessionPoolHandlerAs(t, controller.PatchBinding, http.MethodPatch, "/session-pools/linux/bindings/"+binding.ID,
		map[string]any{"weight": 10}, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, alice)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("patch use binding weight status=%d body=%s", forbidden.Code, forbidden.Body.String())
	}
	forbidden = callSessionPoolHandlerAs(t, controller.PatchBinding, http.MethodPatch, "/session-pools/linux/bindings/"+binding.ID,
		map[string]any{"roles": []string{"manage"}}, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, alice)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("patch use binding roles status=%d body=%s", forbidden.Code, forbidden.Body.String())
	}

	pools = callSessionPoolHandlerAs(t, controller.ListPools, http.MethodGet, "/session-pools", nil, nil, nil, alice)
	if pools.Code != http.StatusOK || !bytes.Contains(pools.Body.Bytes(), []byte(`"name":"linux"`)) {
		t.Fatalf("disabled use pool remains configurable: status=%d body=%s", pools.Code, pools.Body.String())
	}
}

func TestUseBindingCanCreateDisabledOverrideForGlobalPool(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	if err := store.CreateLogicalPool(context.Background(), &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateBinding(context.Background(), &core.Binding{Pool: "linux", SubjectType: core.SubjectAll, Role: core.BindingRoleUse, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	alice := entities.NewUser(entities.UserID("alice"), entities.UserTypeAPIKey, "alice")
	created := callSessionPoolHandlerAs(t, controller.CreateBinding, http.MethodPost, "/session-pools/linux/bindings",
		map[string]any{"subject_type": "user", "subject_id": "alice", "role": "use", "enabled": false}, map[string]string{"pool": "linux"}, nil, alice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create use override status=%d body=%s", created.Code, created.Body.String())
	}
	denied := callSessionPoolHandlerAs(t, controller.CreateBinding, http.MethodPost, "/session-pools/linux/bindings",
		map[string]any{"subject_type": "user", "subject_id": "bob", "role": "use", "enabled": false}, map[string]string{"pool": "linux"}, nil, alice)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("create another user's override status=%d body=%s", denied.Code, denied.Body.String())
	}
}

func TestTeamUseBindingCanBeToggledByTeamMember(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	if err := store.CreateLogicalPool(context.Background(), &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	binding := &core.Binding{Pool: "linux", SubjectType: core.SubjectTeam, SubjectID: "org/platform", Role: core.BindingRoleUse, Enabled: true}
	if err := store.CreateBinding(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	member := entities.NewUser(entities.UserID("alice"), entities.UserTypeGitHub, "alice")
	member.SetGitHubInfo(entities.NewGitHubUserInfo(1, "alice", "", "", "", "", ""), []entities.GitHubTeamMembership{{Organization: "org", TeamSlug: "platform"}})

	patched := callSessionPoolHandlerAs(t, controller.PatchBinding, http.MethodPatch, "/session-pools/linux/bindings/"+binding.ID,
		map[string]any{"enabled": false}, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, member)
	if patched.Code != http.StatusOK {
		t.Fatalf("toggle team use binding status=%d body=%s", patched.Code, patched.Body.String())
	}

	outsider := entities.NewUser(entities.UserID("bob"), entities.UserTypeAPIKey, "bob")
	denied := callSessionPoolHandlerAs(t, controller.PatchBinding, http.MethodPatch, "/session-pools/linux/bindings/"+binding.ID,
		map[string]any{"enabled": true}, map[string]string{"pool": "linux", "bindingId": binding.ID}, nil, outsider)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("outsider toggle team binding status=%d body=%s", denied.Code, denied.Body.String())
	}
}

func TestDeleteLogicalPoolCascadesRelatedResources(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	if err := store.CreateManager(ctx, &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePoolSupplier(ctx, &core.PoolSupplier{ManagerID: "manager-a", Pool: "linux", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunner(ctx, &core.Runner{ID: "runner-a", ManagerID: "manager-a", Pool: "linux", Status: core.RunnerIdle}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateBinding(ctx, &core.Binding{Pool: "linux", SubjectType: core.SubjectUser, SubjectID: "alice", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.Enqueue(ctx, &core.Allocation{SessionID: "session-a", Pool: "linux"}); err != nil {
		t.Fatal(err)
	}

	result := callSessionPoolHandler(t, controller.DeleteLogicalPool, http.MethodDelete, "/admin/session-pools/linux", nil, map[string]string{"pool": "linux"}, nil)
	if result.Code != http.StatusNoContent {
		t.Fatalf("delete logical pool status=%d body=%s", result.Code, result.Body.String())
	}
	if _, err := store.GetLogicalPool(ctx, "linux"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("logical pool still exists: %v", err)
	}
	if suppliers, _ := store.ListPoolSuppliers(ctx); len(suppliers) != 0 {
		t.Fatalf("suppliers remain: %+v", suppliers)
	}
	if runners, _ := store.ListRunners(ctx, "linux"); len(runners) != 0 {
		t.Fatalf("runners remain: %+v", runners)
	}
	if bindings, _ := store.ListBindings(ctx, "linux"); len(bindings) != 0 {
		t.Fatalf("bindings remain: %+v", bindings)
	}
	if _, err := store.GetAllocation(ctx, "session-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("allocation still exists: %v", err)
	}
}

func callSessionPoolHandler(t *testing.T, handler echo.HandlerFunc, method, target string, body any, params, headers map[string]string) *httptest.ResponseRecorder {
	var user *entities.User
	if strings.Contains(target, "/session-pools") {
		user = entities.NewUser("fixture-admin", entities.UserTypeAdmin, "admin")
		requireNoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	}
	return callSessionPoolHandlerAs(t, handler, method, target, body, params, headers, user)
}

func callSessionPoolHandlerAs(t *testing.T, handler echo.HandlerFunc, method, target string, body any, params, headers map[string]string, user *entities.User) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	if headers["Authorization"] == "Bearer fixture-runtime" {
		target += "?generation=1"
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(raw))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(req, recorder)
	if user == nil && strings.HasPrefix(target, "/admin/session-managers/") {
		user = entities.NewUser("admin-fixture", entities.UserTypeAdmin, "admin")
		requireNoError(t, user.SetRoles([]entities.Role{entities.RoleAdmin}))
	}
	if user != nil {
		if len(user.Permissions()) == 0 {
			user.SetPermissions(entities.SessionManagerPermissions())
		}
		req.Header.Set("X-API-Key", "fixture")
		requireNoError(t, auth.AuthMiddleware(&config.Config{}, managerFixtureAuth{user: user})(func(echo.Context) error { return nil })(ctx))
	}
	names := make([]string, 0, len(params))
	values := make([]string, 0, len(params))
	for key, value := range params {
		names = append(names, key)
		values = append(values, value)
	}
	ctx.SetParamNames(names...)
	ctx.SetParamValues(values...)
	if err := handler(ctx); err != nil {
		echo.New().HTTPErrorHandler(err, ctx)
	}
	return recorder
}

func decodeRecorder(t *testing.T, recorder *httptest.ResponseRecorder, out any) {
	t.Helper()
	if err := json.Unmarshal(recorder.Body.Bytes(), out); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
}

func TestManagerHeartbeatUpdatesLegacyOneshotStatusNormally(t *testing.T) {
	for _, reported := range []string{"active", "stable", "running", "starting", "creating"} {
		t.Run(reported, func(t *testing.T) {
			ctx := context.Background()
			client := fake.NewSimpleClientset()
			routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
			completedAt := time.Now().Add(-2 * time.Minute).UTC()
			route := &portrepos.SessionRoute{
				SessionID: "oneshot", RemoteSessionID: "runtime", ManagerID: "manager",
				Transport: portrepos.SessionRouteTransportDirectRuntime,
				Tags:      map[string]string{"oneshot": "true"}, Status: "stopped", StatusUpdatedAt: completedAt,
			}
			if err := routes.Save(ctx, route); err != nil {
				t.Fatal(err)
			}
			controller := NewSessionPoolController(nil, routes)
			if err := controller.reconcileManagerSessionStatuses(ctx, "manager", map[string]string{"runtime": reported}); err != nil {
				t.Fatal(err)
			}
			got, err := routes.Get(ctx, "oneshot")
			if err != nil {
				t.Fatal(err)
			}
			expected := reported
			if reported == "stable" {
				expected = "active"
			}
			if got.Status != expected || !got.StatusUpdatedAt.After(completedAt) {
				t.Fatalf("heartbeat %q was not recorded normally: status=%s updated=%s", reported, got.Status, got.StatusUpdatedAt)
			}
		})
	}
}

func TestManagerHeartbeatPreservesInteractiveTTLCompletion(t *testing.T) {
	for _, status := range []string{"running", "active"} {
		for _, reported := range []string{"active", "stable", "running", "starting", "creating"} {
			t.Run(status+"/"+reported, func(t *testing.T) {
				ctx := context.Background()
				routes := repositories.NewKubernetesSessionRouteRepository(fake.NewSimpleClientset(), "test")
				updatedAt := time.Now().Add(-2 * time.Hour).UTC()
				route := &portrepos.SessionRoute{
					SessionID: "interactive", RemoteSessionID: "runtime", ManagerID: "manager",
					Transport: portrepos.SessionRouteTransportDirectRuntime,
					Tags:      map[string]string{"session_ttl": "1h"}, Status: status, StatusUpdatedAt: updatedAt,
				}
				if err := routes.Save(ctx, route); err != nil {
					t.Fatal(err)
				}
				controller := NewSessionPoolController(nil, routes)
				if err := controller.reconcileManagerSessionStatuses(ctx, "manager", map[string]string{"runtime": reported}); err != nil {
					t.Fatal(err)
				}
				got, err := routes.Get(ctx, route.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != status || !got.StatusUpdatedAt.Equal(updatedAt) {
					t.Fatalf("heartbeat replaced runtime TTL state: status=%s updated=%s", got.Status, got.StatusUpdatedAt)
				}
			})
		}
	}
}

func TestManagerHeartbeatWaitsForDirectRuntimeReadiness(t *testing.T) {
	for _, current := range []string{"creating", "starting", "resuming"} {
		t.Run(current, func(t *testing.T) {
			ctx := context.Background()
			routes := repositories.NewKubernetesSessionRouteRepository(fake.NewSimpleClientset(), "test")
			at := time.Now().Add(-time.Minute)
			route := &portrepos.SessionRoute{
				SessionID: "public", RemoteSessionID: "runtime", ManagerID: "manager",
				Transport: portrepos.SessionRouteTransportDirectRuntime,
				Status:    current, StatusUpdatedAt: at,
			}
			if err := routes.Save(ctx, route); err != nil {
				t.Fatal(err)
			}
			pools := NewSessionPoolController(nil, routes)
			for _, status := range []string{"active", "stable", "running"} {
				if err := pools.reconcileManagerSessionStatuses(ctx, "manager", map[string]string{"runtime": status}); err != nil {
					t.Fatal(err)
				}
				got, err := routes.Get(ctx, route.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != current || !got.StatusUpdatedAt.Equal(at) {
					t.Fatalf("manager observation %q changed %q to %q", status, current, got.Status)
				}
			}
			sessions := NewSessionController(nil, nil, WithSessionRouteRepository(routes))
			if err := sessions.RecordRemoteSessionStatus(ctx, route, "stable"); err != nil {
				t.Fatal(err)
			}
			got, err := routes.Get(ctx, route.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != "active" || !got.StatusUpdatedAt.After(at) {
				t.Fatalf("runtime observation did not advance the route: %q at %v", got.Status, got.StatusUpdatedAt)
			}
		})
	}
}

func TestManagerHeartbeatPreservesLiveDirectRuntimeStatus(t *testing.T) {
	for _, current := range []string{"active", "running"} {
		for _, reported := range []string{"starting", "creating", "running", "active", "stable", ""} {
			t.Run(current+"/"+reported, func(t *testing.T) {
				ctx := context.Background()
				routes := repositories.NewKubernetesSessionRouteRepository(fake.NewSimpleClientset(), "test")
				updatedAt := time.Now().Add(-time.Minute).UTC()
				route := &portrepos.SessionRoute{
					SessionID: "interactive", RemoteSessionID: "runtime", ManagerID: "manager",
					Transport: portrepos.SessionRouteTransportDirectRuntime,
					Status:    current, StatusUpdatedAt: updatedAt,
				}
				if err := routes.Save(ctx, route); err != nil {
					t.Fatal(err)
				}
				controller := NewSessionPoolController(nil, routes)
				if err := controller.reconcileManagerSessionStatuses(ctx, "manager", map[string]string{"runtime": reported}); err != nil {
					t.Fatal(err)
				}
				got, err := routes.Get(ctx, route.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != current || !got.StatusUpdatedAt.Equal(updatedAt) {
					t.Fatalf("heartbeat regressed live runtime: status=%s updated=%s", got.Status, got.StatusUpdatedAt)
				}
			})
		}
	}
}

func TestManagerHeartbeatPreservesDirectRuntimeError(t *testing.T) {
	for _, reported := range []string{"active", "stable", "running", "starting", "creating", "unhealthy"} {
		t.Run(reported, func(t *testing.T) {
			ctx := context.Background()
			routes := repositories.NewKubernetesSessionRouteRepository(fake.NewSimpleClientset(), "test")
			failedAt := time.Now().Add(-time.Minute).UTC()
			route := &portrepos.SessionRoute{
				SessionID: "public", RemoteSessionID: "runtime", ManagerID: "manager",
				Transport: portrepos.SessionRouteTransportDirectRuntime,
				Status:    "error", StatusUpdatedAt: failedAt,
			}
			if err := routes.Save(ctx, route); err != nil {
				t.Fatal(err)
			}
			controller := NewSessionPoolController(nil, routes)
			if err := controller.reconcileManagerSessionStatuses(ctx, "manager", map[string]string{"runtime": reported}); err != nil {
				t.Fatal(err)
			}
			got, err := routes.Get(ctx, "public")
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != "error" || !got.StatusUpdatedAt.Equal(failedAt) {
				t.Fatalf("heartbeat %q replaced runtime error: status=%s updated=%s", reported, got.Status, got.StatusUpdatedAt)
			}
		})
	}
}

func TestManagerHeartbeatMovesDirectRuntimeErrorWhenWorkloadIsGone(t *testing.T) {
	for _, reported := range []string{"suspended", "stopped"} {
		t.Run(reported, func(t *testing.T) {
			ctx := context.Background()
			routes := repositories.NewKubernetesSessionRouteRepository(fake.NewSimpleClientset(), "test")
			route := &portrepos.SessionRoute{
				SessionID: "public", RemoteSessionID: "runtime", ManagerID: "manager",
				Transport: portrepos.SessionRouteTransportDirectRuntime,
				Status:    "error", StatusUpdatedAt: time.Now().Add(-time.Minute).UTC(),
			}
			if err := routes.Save(ctx, route); err != nil {
				t.Fatal(err)
			}
			controller := NewSessionPoolController(nil, routes)
			if err := controller.reconcileManagerSessionStatuses(ctx, "manager", map[string]string{"runtime": reported}); err != nil {
				t.Fatal(err)
			}
			got, err := routes.Get(ctx, "public")
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != reported {
				t.Fatalf("heartbeat %q was not recorded: status=%s", reported, got.Status)
			}
		})
	}
}

func TestManagerHeartbeatStillReplacesErrorOfNonDirectRoute(t *testing.T) {
	ctx := context.Background()
	routes := repositories.NewKubernetesSessionRouteRepository(fake.NewSimpleClientset(), "test")
	route := &portrepos.SessionRoute{
		SessionID: "public", RemoteSessionID: "runtime", ManagerID: "manager",
		Status: "error", StatusUpdatedAt: time.Now().Add(-time.Minute).UTC(),
	}
	if err := routes.Save(ctx, route); err != nil {
		t.Fatal(err)
	}
	controller := NewSessionPoolController(nil, routes)
	if err := controller.reconcileManagerSessionStatuses(ctx, "manager", map[string]string{"runtime": "active"}); err != nil {
		t.Fatal(err)
	}
	got, err := routes.Get(ctx, "public")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "active" {
		t.Fatalf("status=%s, want active", got.Status)
	}
}

type managerFixtureAuth struct {
	services.AuthService
	user *entities.User
}

func (a managerFixtureAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}

type persistenceFixture struct {
	core.Store
	allocations map[string]*core.Allocation
}

func newPersistenceFixture(s core.Store) *persistenceFixture {
	return &persistenceFixture{s, map[string]*core.Allocation{}}
}
func (f *persistenceFixture) GetAllocation(_ context.Context, id string) (*core.Allocation, error) {
	return f.allocations[id], nil
}
func (f *persistenceFixture) add(t *testing.T, routes portrepos.SessionRouteRepository, r *portrepos.SessionRoute) {
	t.Helper()
	hash := sha256.Sum256([]byte("fixture-runtime"))
	r.RuntimeTokenHash = hex.EncodeToString(hash[:])
	r.Generation = 1
	r.Pool = "fixture"
	r.Transport = portrepos.SessionRouteTransportDirectRuntime
	requireNoError(t, routes.Save(context.Background(), r))
	requireNoError(t, f.CreateRunner(context.Background(), &core.Runner{ID: r.RemoteSessionID, ManagerID: r.ManagerID, Pool: r.Pool, Status: core.RunnerRunning}))
	runner, err := f.GetRunner(t.Context(), r.RemoteSessionID)
	requireNoError(t, err)
	f.allocations[r.SessionID] = &core.Allocation{AllocationID: "allocation-" + r.SessionID, RunnerRegistration: core.RegistrationDigest(runner), SessionID: r.SessionID, ManagerID: r.ManagerID, Pool: r.Pool, RunnerID: r.RemoteSessionID, RuntimeTokenHash: r.RuntimeTokenHash, Generation: 1, Status: core.AllocationRunning}
}

func TestManagerGrantRequestOperationAndOwner(t *testing.T) {
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetPermissions(entities.SessionManagerPermissions())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("id")
	ctx.SetParamValues("mine")
	m := &core.Manager{ID: "mine", Scope: core.ManagerScopeUser, OwnerID: "alice"}
	op := entities.PermissionSessionManagerRead
	ctx.Set("internal_user", user)
	if _, err := grantManager(ctx, op, m); err == nil {
		t.Fatal("accepted mutable user")
	}
	req.Header.Set("X-API-Key", "fixture")
	requireNoError(t, auth.AuthMiddleware(&config.Config{}, managerFixtureAuth{user: user})(func(echo.Context) error { return nil })(ctx))
	g, err := grantManager(ctx, op, m)
	requireNoError(t, err)
	if !g.matches(ctx, op, m) || g.matches(ctx, entities.PermissionSessionManagerUpdate, m) {
		t.Fatal("operation mismatch")
	}
	m.OwnerID = "bob"
	if g.matches(ctx, op, m) {
		t.Fatal("owner mismatch")
	}
	m.OwnerID = "alice"
	ctx.SetRequest(ctx.Request().Clone(ctx.Request().Context()))
	if g.matches(ctx, op, m) {
		t.Fatal("request mismatch")
	}
	m.Scope = core.ManagerScopeSystem
	m.OwnerID = ""
	if _, err = grantManager(ctx, entities.PermissionSessionManagerAdminLogs, m); err == nil {
		t.Fatal("permission alone conferred admin")
	}
}

func TestManagerPersistenceRejectsStaleRunner(t *testing.T) {
	client := fake.NewSimpleClientset()
	f := newPersistenceFixture(infra.NewStore(kvstore.NewKubernetesStore(client), "test"))
	requireNoError(t, f.CreateManager(context.Background(), &core.Manager{ID: "m", Enabled: true}))
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	f.add(t, routes, &portrepos.SessionRoute{SessionID: "s", RemoteSessionID: "runner", ManagerID: "m", UserID: "alice"})
	c := NewSessionPoolController(f, routes)
	req := httptest.NewRequest(http.MethodGet, "/?generation=1", nil)
	req.Header.Set("Authorization", "Bearer fixture-runtime")
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("id", "sessionId")
	ctx.SetParamValues("m", "s")
	_, err := c.persistenceRoute(ctx)
	requireNoError(t, err)
	for _, change := range []func(*core.Allocation){
		func(a *core.Allocation) { a.AllocationID = "" }, func(a *core.Allocation) { a.RunnerRegistration = "" }, func(a *core.Allocation) { a.RunnerRegistration = "other" }, func(a *core.Allocation) {
			a.Status = core.AllocationLeased
			a.LeaseExpiresAt = time.Now().Add(time.Minute)
		},
		func(a *core.Allocation) { a.Generation++ }, func(a *core.Allocation) { a.ManagerID = "other" }, func(a *core.Allocation) { a.SessionID = "other" }, func(a *core.Allocation) { a.Pool = "other" }, func(a *core.Allocation) { a.RunnerID = "other" }, func(a *core.Allocation) { a.Status = core.AllocationCompleted }, func(a *core.Allocation) { a.RuntimeTokenHash = "" }} {
		a := f.allocations["s"]
		original := *a
		change(a)
		if _, err := c.persistenceRoute(ctx); err == nil {
			t.Fatal("stale assignment")
		}
		*a = original
	}
}

func TestPoolGrantRequestBoundary(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	c := NewSessionPoolController(store, nil)
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPatch, "/session-pools/p", nil), httptest.NewRecorder())
	ctx.SetParamNames("pool")
	ctx.SetParamValues("p")
	ctx.Set("internal_user", &entities.User{})
	if c.PatchLogicalPool(ctx) == nil {
		t.Fatal("mutable identity accepted")
	}
	authenticateSecret(t, ctx, "alice", nil, entities.PermissionSessionRead, entities.PermissionSessionCreate)
	if c.ListPools(ctx) == nil {
		t.Fatal("generic permission accepted")
	}
	authenticateSecret(t, ctx, "alice", nil, entities.PermissionSessionPoolUpdate)
	if err := store.CreateBinding(ctx.Request().Context(), &core.Binding{Pool: "p", SubjectType: core.SubjectUser, SubjectID: "alice", Role: core.BindingRoleManageAndUse, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var saved poolGrant[poolUpdate]
	var req *http.Request
	err := runPoolOperation(c, ctx, "p", func(e echo.Context, g poolGrant[poolUpdate]) error {
		saved, req = g, e.Request()
		if !g.matches(c, e, "p") || g.matches(c, e, "q") {
			t.Fatal("target mismatch")
		}
		e.SetRequest(req.Clone(req.Context()))
		if g.matches(c, e, "p") {
			t.Fatal("replay")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx.SetRequest(req)
	if saved.matches(c, ctx, "p") {
		t.Fatal("lock expired")
	}
}

func TestManagerCheckpointDoesNotAuthorizeExecution(t *testing.T) {
	client := fake.NewSimpleClientset()
	f := newPersistenceFixture(infra.NewStore(kvstore.NewKubernetesStore(client), "test"))
	requireNoError(t, f.CreateManager(context.Background(), &core.Manager{ID: "m", Enabled: true}))
	routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
	route := &portrepos.SessionRoute{SessionID: "s", RemoteSessionID: "runner", ManagerID: "m", UserID: "alice"}
	f.add(t, routes, route)
	c := NewSessionRuntimeController(&runtimeControllerStore{}, routes).WithRunnerStore(f)
	req := httptest.NewRequest(http.MethodPost, "/?generation=1", nil)
	proof := sessionsettings.CheckpointCredential(route.RuntimeTokenHash, "m", "s", 1)
	req.Header.Set("X-Checkpoint-Token", proof)
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("s")
	if _, status := c.checkpointRoute(ctx); status != http.StatusOK {
		t.Fatal(status)
	}
	req.Header.Set("Authorization", "Bearer "+proof)
	if _, status := AuthorizeSessionRuntimeCredential(ctx, routes); status == http.StatusOK {
		t.Fatal("checkpoint authorized execution")
	}
	req.Header.Del("Authorization")
	f.allocations["s"].Generation++
	if _, status := c.checkpointRoute(ctx); status == http.StatusOK {
		t.Fatal("stale checkpoint")
	}
}

// The first read authenticates a valid assignment. Before the second read,
// replace only the allocation, or register the same runner name again and
// update the allocation to its new registration. Both new pairs are valid.
type replacingPersistenceStore struct {
	*persistenceFixture
	reads        int
	registration bool
}

func (s *replacingPersistenceStore) GetRunner(ctx context.Context, id string) (*core.Runner, error) {
	r, err := s.persistenceFixture.GetRunner(ctx, id)
	if err != nil || !s.registration || s.reads < 2 {
		return r, err
	}
	copy := *r
	copy.TokenHash = "replacement"
	return &copy, nil
}
func (s *replacingPersistenceStore) GetAllocation(ctx context.Context, id string) (*core.Allocation, error) {
	s.reads++
	a, err := s.persistenceFixture.GetAllocation(ctx, id)
	if err != nil || s.reads < 2 {
		return a, err
	}
	copy := *a
	if s.registration {
		runner, e := s.GetRunner(ctx, a.RunnerID)
		if e != nil {
			return nil, e
		}
		copy.RunnerRegistration = core.RegistrationDigest(runner)
	} else {
		copy.AllocationID = "replacement"
	}
	return &copy, nil
}

func TestPersistenceAssignmentPinned(t *testing.T) {
	for _, change := range []string{"allocation", "registration", "route-mismatch"} {
		for _, op := range []string{"managed-files", "upload", "download"} {
			t.Run(change+"/"+op, func(t *testing.T) {
				client := fake.NewSimpleClientset()
				store := newPersistenceFixture(infra.NewStore(kvstore.NewKubernetesStore(client), "test"))
				requireNoError(t, store.CreateManager(t.Context(), &core.Manager{ID: "manager", Enabled: true}))
				routes := repositories.NewKubernetesSessionRouteRepository(client, "test")
				route := &portrepos.SessionRoute{ManagerID: "manager", SessionID: "session", RemoteSessionID: "runtime", UserID: "alice", Scope: "user", ContextTemplateID: "tpl_fixture"}
				if change == "route-mismatch" {
					route.AllocationID = "stale"
				}
				store.add(t, routes, route)
				replacing := &replacingPersistenceStore{persistenceFixture: store, registration: change == "registration"}
				files := &managedFilesStoreStub{}
				snapshot := &importedWorkspaceStore{values: map[string][]byte{}}
				tpl := &entities.SessionContextTemplate{ID: "tpl_fixture", SnapshotID: "tpl_fixture", SourceSessionID: "session", OwnerUserID: "alice", Scope: entities.ScopeUser, Status: entities.SessionContextTemplatePreparing}
				controller := NewSessionPoolController(replacing, routes).WithManagedFileStore(files).WithSessionStateStore(snapshot).WithSessionContextTemplates(&contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{tpl}})
				handler, method := controller.SaveManagerManagedFiles, http.MethodPut
				want := http.StatusForbidden
				switch op {
				case "upload":
					handler = controller.SaveManagerTemplateSnapshot
					if change != "route-mismatch" {
						want = http.StatusServiceUnavailable
					}
				case "download":
					handler, method = controller.LoadManagerTemplateSnapshot, http.MethodGet
					snapshot.values[tpl.ID] = []byte("private-fixture")
					tpl.Status = entities.SessionContextTemplateReady
				}
				rec := callSessionPoolHandler(t, handler, method, "/fixture", map[string]any{"owner": "alice", "files": []map[string]string{{"path": "/home/agentapi/.codex/auth.json", "content": "fixture"}}}, map[string]string{"id": "manager", "sessionId": "session", "snapshotId": tpl.ID}, map[string]string{"Authorization": "Bearer fixture-runtime"})
				if rec.Code != want || files.owner != "" || op == "upload" && len(snapshot.values) != 0 || strings.Contains(rec.Body.String(), "private-fixture") {
					t.Fatalf("stale %s status %d, wanted %d", op, rec.Code, want)
				}
				if change != "route-mismatch" && replacing.reads < 2 {
					t.Fatal("missing final verification")
				}
			})
		}
	}
}

func TestManagerHeartbeatUnauthorizedCorrelation(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	const id = "abcd1234-1234-4321-8012-123456789abc"
	rec := callSessionPoolHandler(t, NewSessionPoolController(store, nil).HeartbeatManager, http.MethodPost,
		"/internal/session-managers/"+id+"/heartbeat", nil, map[string]string{"id": id}, map[string]string{"X-Heartbeat-Request-ID": id})
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("X-Heartbeat-Request-ID") != id {
		t.Fatalf("expected a correlated 401, got status %d", rec.Code)
	}
}

func TestNativeIsolationRunnerSupply(t *testing.T) {
	for _, policy := range []string{"linux-v1", "darwin-v1"} {
		t.Run(policy, func(t *testing.T) {
			ctx := context.Background()
			store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
			controller := NewSessionPoolController(store, nil)
			labels := map[string]string{core.NativeIsolationLabel: policy}
			manager := &core.Manager{ID: "manager", Enabled: true, LastHeartbeatAt: time.Now()}
			runner := &core.Runner{ManagerID: manager.ID, Pool: "linux", Capabilities: labels}
			pool := &core.LogicalPool{Name: runner.Pool, Enabled: true, Labels: labels}
			for _, err := range []error{store.CreateManager(ctx, manager), store.CreateLogicalPool(ctx, pool), store.CreatePoolSupplier(ctx, &core.PoolSupplier{ManagerID: manager.ID, Pool: pool.Name, Enabled: true})} {
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, poll := range []bool{false, true} {
				if controller.runnerSupply(ctx, runner, "", poll) {
					t.Fatal("runner capabilities bypassed manager policy")
				}
			}
			pool.Labels = nil
			if err := store.UpdateLogicalPool(ctx, pool); err != nil {
				t.Fatal(err)
			}
			if controller.runnerSupplyForAllocation(ctx, runner, "", true, labels) {
				t.Fatal("pool edit discarded pinned isolation")
			}
			manager.Labels = labels
			if err := store.UpdateManager(ctx, manager); err != nil {
				t.Fatal(err)
			}
			if !controller.runnerSupplyForAllocation(ctx, runner, "", true, labels) {
				t.Fatal("matching manager denied")
			}
		})
	}
}

func TestNativeIsolationEnrollmentRejectsDowngrade(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSessionPoolController(store, nil)
	token, hash, err := newSessionRunnerToken()
	requireNoError(t, err)
	labels := map[string]string{core.NativeIsolationLabel: "darwin-v1", "os": "darwin"}
	requireNoError(t, store.CreateManager(context.Background(), &core.Manager{ID: "native", Labels: labels, RegistrationTokenHash: hash, RegistrationExpiresAt: time.Now().Add(time.Hour)}))
	enroll := func(input map[string]string) int {
		return callSessionPoolHandler(t, controller.EnrollManager, http.MethodPost, "/session-managers/enroll", map[string]any{"registration_token": token, "instance_id": "native", "labels": input}, nil, nil).Code
	}
	for _, bad := range []map[string]string{nil, {}, {core.NativeIsolationLabel: ""}, {core.NativeIsolationLabel: "unknown"}, {core.NativeIsolationLabel: "linux-v1"}, {core.NativeIsolationLabel: "darwin-v1", "os": "linux"}} {
		if got := enroll(bad); got != http.StatusBadRequest {
			t.Fatalf("invalid labels %v: status %d", bad, got)
		}
	}
	if got := enroll(labels); got != http.StatusOK {
		t.Fatalf("valid enrollment status %d", got)
	}
}

type unavailableRegistrationStore struct {
	core.Store
	err error
}

func (s unavailableRegistrationStore) GetRunner(context.Context, string) (*core.Runner, error) {
	return nil, s.err
}
func (s unavailableRegistrationStore) GetManager(context.Context, string) (*core.Manager, error) {
	return nil, s.err
}

func TestRegistrationLookupErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{core.ErrNotFound, http.StatusUnauthorized},
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
	} {
		controller := NewSessionPoolController(unavailableRegistrationStore{err: tc.err}, nil)
		headers := map[string]string{"Authorization": "Bearer test", "X-Session-Runner-ID": "runner", "X-Session-Manager-ID": "manager"}
		for _, endpoint := range []struct {
			method, path string
			handler      echo.HandlerFunc
		}{
			{http.MethodGet, "/internal/session-runners/allocations/next", controller.ClaimRunnerAllocation},
			{http.MethodPost, "/internal/session-runners/register", controller.RegisterRunner},
			{http.MethodPost, "/internal/session-managers/manager/heartbeat", controller.HeartbeatManager},
		} {
			result := callSessionPoolHandler(t, endpoint.handler, endpoint.method, endpoint.path, nil, map[string]string{"id": "manager"}, headers)
			if result.Code != tc.want {
				t.Errorf("%s lookup %v: got %d, want %d", endpoint.path, tc.err, result.Code, tc.want)
			}
		}
	}
}

func TestRunnerDisabledSupplyRetiresOnlyIdle(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		poolEnabled, supplierEnabled, draining bool
	}{
		{"poll_supplier_disabled", true, false, false},
		{"poll_supplier_draining", true, true, true},
		{"poll_pool_disabled", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
			token, hash, err := newSessionRunnerToken()
			requireNoError(t, err)
			manager := &core.Manager{ID: "manager-a", Enabled: true, ConnectionTokenHash: hash, LastHeartbeatAt: time.Now()}
			requireNoError(t, store.CreateManager(ctx, manager))
			requireNoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "linux", Enabled: tc.poolEnabled}))
			requireNoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "linux", ManagerID: manager.ID, Enabled: tc.supplierEnabled, Draining: tc.draining}))
			c := NewSessionPoolController(store, nil)
			for _, status := range []core.RunnerStatus{core.RunnerIdle, core.RunnerClaiming, core.RunnerRunning} {
				r := &core.Runner{ID: string(status), ManagerID: manager.ID, Pool: "linux", Status: status, TokenHash: hash}
				requireNoError(t, store.CreateRunner(ctx, r))
			}
			req := httptest.NewRequest(http.MethodGet, "/internal/session-runners/allocations/next?wait=0s", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Session-Runner-ID", "idle")
			stage := ""
			err = c.claimRunnerAllocation(echo.New().NewContext(req, httptest.NewRecorder()), &stage)
			var he *echo.HTTPError
			if !errors.As(err, &he) || he.Code != http.StatusForbidden || stage != tc.name {
				t.Fatalf("poll stage=%s error=%v", stage, err)
			}
			result := callSessionPoolHandler(t, c.HeartbeatManager, http.MethodPost, "/internal/session-managers/manager-a/heartbeat", nil, map[string]string{"id": manager.ID}, map[string]string{"Authorization": "Bearer " + token})
			if result.Code != http.StatusOK {
				t.Fatal(result.Body.String())
			}
			for id, want := range map[string]core.RunnerStatus{"idle": core.RunnerDraining, "claiming": core.RunnerClaiming, "running": core.RunnerRunning} {
				runner, err := store.GetRunner(ctx, id)
				requireNoError(t, err)
				if runner.Status != want {
					t.Fatalf("%s got %s, want %s", id, runner.Status, want)
				}
			}
		})
	}
}
