package provisioner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

func TestRestoreSessionStateFromWorkdirVolume(t *testing.T) {
	sourceHome := t.TempDir()
	sourceCWD := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sourceHome, ".session"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceHome, ".session", "acp-history.jsonl"), []byte("history\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceCWD, ".acp-session-id"), []byte("thread-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "session-state.tar.zst")
	archive, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessionstate.Pack(archive, "codex-acp", "thread-1", sourceHome, sourceCWD); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	staleTemp := filepath.Join(filepath.Dir(archivePath), ".session-state-123.tmp")
	if err := os.WriteFile(staleTemp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	oldRuntimeHome := runtimeHome
	runtimeHome = t.TempDir()
	t.Cleanup(func() { runtimeHome = oldRuntimeHome })
	restoreCWD := t.TempDir()
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", archivePath)
	t.Setenv("PROVISIONER_PROXY_URL", "http://must-not-be-used.invalid")

	found, err := (&Server{}).restoreSessionState(context.Background(), "session-1", restoreCWD, false)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("volume snapshot was not restored")
	}
	got, err := os.ReadFile(filepath.Join(runtimeHome, ".session", "acp-history.jsonl"))
	if err != nil || string(got) != "history\n" {
		t.Fatalf("restored history = %q, err=%v", got, err)
	}
	if _, err := os.Stat(staleTemp); !os.IsNotExist(err) {
		t.Fatalf("stale temporary archive still present after restore: err=%v", err)
	}
}

func TestRestoreSessionStateKeepsWorkspaceOnRestoredVolume(t *testing.T) {
	sourceHome := t.TempDir()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "notes.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".acp-session-id"), []byte("thread-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sourceHome, ".session"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceHome, ".session", "acp-history.jsonl"), []byte("history\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "session-state.tar.zst")
	archive, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessionstate.Pack(archive, "codex-acp", "thread-1", sourceHome, cwd); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "notes.txt"), []byte("v1\nv2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	oldRuntimeHome := runtimeHome
	runtimeHome = t.TempDir()
	t.Cleanup(func() { runtimeHome = oldRuntimeHome })
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", archivePath)
	t.Setenv("PROVISIONER_PROXY_URL", "http://must-not-be-used.invalid")

	found, err := (&Server{}).restoreSessionState(context.Background(), "session-1", cwd, true)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if got, _ := os.ReadFile(filepath.Join(cwd, "notes.txt")); string(got) != "v1\nv2\n" {
		t.Fatalf("workspace = %q, want newer content", got)
	}
	if got, _ := os.ReadFile(filepath.Join(runtimeHome, ".session", "acp-history.jsonl")); string(got) != "history\n" {
		t.Fatalf("restored history = %q", got)
	}
}

func TestWorkspaceAlreadyRestored(t *testing.T) {
	oldRepoPath := workdirRepoPath
	workdirRepoPath = filepath.Join(t.TempDir(), "repo")
	t.Cleanup(func() { workdirRepoPath = oldRepoPath })
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", "")

	if workspaceAlreadyRestored("session-1") {
		t.Fatal("fresh volume was treated as restored")
	}
	if err := recordWorkspaceRestored("session-1"); err != nil {
		t.Fatal(err)
	}
	if !workspaceAlreadyRestored("session-1") {
		t.Fatal("recorded volume was not treated as restored")
	}
	if workspaceAlreadyRestored("tpl_other") {
		t.Fatal("volume restored from another source was treated as restored")
	}

	archivePath := filepath.Join(t.TempDir(), "session-state.tar.zst")
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", archivePath)
	if workspaceAlreadyRestored("tpl_other") {
		t.Fatal("missing volume archive was treated as restored")
	}
	if err := os.WriteFile(archivePath, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !workspaceAlreadyRestored("tpl_other") {
		t.Fatal("volume holding its own archive was not treated as restored")
	}
}

func TestRestoreSessionStateNotFoundIsAnEmptyInitialSnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/session-state/session-1/download-url" {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		if r.URL.Path != "/internal/session-state/session-1" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer provisioner-token" {
			t.Fatalf("authorization header was not propagated")
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	t.Setenv("SESSION_STATE_PROXY_URL", "")
	t.Setenv("PROVISIONER_PROXY_URL", server.URL)
	t.Setenv("PROVISIONER_TOKEN", "provisioner-token")

	found, err := (&Server{httpClient: server.Client()}).restoreSessionState(context.Background(), "session-1", t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("missing initial snapshot was reported as restored")
	}
}

func TestVolumeBackedTemplateFallsBackToPortableSnapshot(t *testing.T) {
	var requested atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested.Store(true)
		if r.URL.Query().Get("snapshot_id") != "tpl_one" {
			t.Fatalf("snapshot_id = %q", r.URL.Query().Get("snapshot_id"))
		}
		if r.URL.Path == "/internal/session-state/runtime-one/download-url" {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		if r.URL.Path != "/internal/session-state/runtime-one" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", filepath.Join(t.TempDir(), "missing.tar.zst"))
	t.Setenv("SESSION_STATE_PROXY_URL", server.URL)
	t.Setenv("PROVISIONER_TOKEN", "provisioner-token")
	t.Setenv("AGENTAPI_SESSION_ID", "runtime-one")
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "")

	found, err := (&Server{httpClient: server.Client()}).restoreSessionState(context.Background(), "tpl_one", t.TempDir(), false)
	if err != nil || found || !requested.Load() {
		t.Fatalf("found=%v requested=%v err=%v", found, requested.Load(), err)
	}
}

func TestRestoreSessionStateUnavailableCanBeSkipped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	t.Setenv("SESSION_STATE_PROXY_URL", "")
	t.Setenv("PROVISIONER_PROXY_URL", server.URL)
	t.Setenv("PROVISIONER_TOKEN", "provisioner-token")

	found, err := (&Server{httpClient: server.Client()}).restoreSessionState(context.Background(), "session-1", t.TempDir(), false)
	if found {
		t.Fatal("unavailable backend was reported as restored")
	}
	if !errors.Is(err, errSessionStateBackendUnavailable) {
		t.Fatalf("error = %v, want errSessionStateBackendUnavailable", err)
	}
}

func TestRestoreSessionStatePrefersDedicatedStateProxy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/session-state/session-1/download-url" {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	t.Setenv("SESSION_STATE_PROXY_URL", server.URL)
	t.Setenv("PROVISIONER_PROXY_URL", "http://parent-api.invalid")
	t.Setenv("PROVISIONER_TOKEN", "provisioner-token")

	found, err := (&Server{httpClient: server.Client()}).restoreSessionState(context.Background(), "session-1", t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("missing snapshot was reported as restored")
	}
}

func TestNativeSessionDoesNotImplicitlyRestoreNewSession(t *testing.T) {
	t.Setenv("AGENTAPI_NATIVE_SESSION_ROOT", t.TempDir())
	settings := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{PersistenceEnabled: true}}
	if shouldImplicitlyRestoreSessionState(settings) {
		t.Fatal("native session unexpectedly enabled implicit restore")
	}
}

func TestKubernetesSessionImplicitlyRestoresPersistentSession(t *testing.T) {
	t.Setenv("AGENTAPI_NATIVE_SESSION_ROOT", "")
	settings := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{PersistenceEnabled: true}}
	if !shouldImplicitlyRestoreSessionState(settings) {
		t.Fatal("persistent Kubernetes session unexpectedly disabled implicit restore")
	}
}

func TestIgnoreStartupRestoreFailure(t *testing.T) {
	enabled := true
	disabled := false
	tests := []struct {
		name       string
		settings   *sessionsettings.SessionSettings
		restoreErr error
		found      bool
		required   bool
		want       bool
		wantSource string
	}{
		{
			name:       "auto suspend accepts restore error as fresh state",
			settings:   &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ResumeFrom: "session-1", AutoSuspendEnabled: &enabled}},
			restoreErr: errors.New("corrupt snapshot"),
			required:   true,
			want:       true,
		},
		{
			name:     "auto suspend accepts missing required snapshot as fresh state",
			settings: &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ResumeFrom: "session-1", AutoSuspendEnabled: &enabled}},
			required: true,
			want:     true,
		},
		{
			name:       "successful restore remains a resume",
			settings:   &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ResumeFrom: "session-1", AutoSuspendEnabled: &enabled}},
			found:      true,
			required:   true,
			wantSource: "session-1",
		},
		{
			name:       "disabled auto suspend remains fail closed",
			settings:   &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ResumeFrom: "session-1", AutoSuspendEnabled: &disabled}},
			restoreErr: errors.New("corrupt snapshot"),
			required:   true,
			wantSource: "session-1",
		},
		{
			name:       "restart remains fail closed",
			settings:   &sessionsettings.SessionSettings{Restart: true, Session: sessionsettings.SessionMeta{ResumeFrom: "session-1", AutoSuspendEnabled: &enabled}},
			restoreErr: errors.New("corrupt snapshot"),
			required:   true,
			wantSource: "session-1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ignoreStartupRestoreFailure(tt.settings, tt.restoreErr, tt.found, tt.required); got != tt.want {
				t.Fatalf("ignoreStartupRestoreFailure() = %v, want %v", got, tt.want)
			}
			if got := tt.settings.Session.ResumeFrom; got != tt.wantSource {
				t.Fatalf("ResumeFrom = %q, want %q", got, tt.wantSource)
			}
		})
	}
}

func TestTemplateRestoreRequiresConversationResume(t *testing.T) {
	tests := []struct {
		name     string
		settings *sessionsettings.SessionSettings
		want     bool
	}{
		{name: "new session", settings: &sessionsettings.SessionSettings{}, want: false},
		{name: "restart", settings: &sessionsettings.SessionSettings{Restart: true}, want: true},
		{name: "template", settings: &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{ResumeFrom: "tpl_context"}}, want: true},
		{name: "nil settings", settings: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRequireConversationResume(tt.settings); got != tt.want {
				t.Fatalf("shouldRequireConversationResume() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTemplateRestoreDirectory(t *testing.T) {
	workdir := t.TempDir()
	repo := filepath.Join(workdir, "repo")
	if sessionRestoreDirectory("tpl_fixture", repo, false) != workdir {
		t.Fatal("empty workspace should use its root")
	}
	if sessionRestoreDirectory("tpl_fixture", repo, true) != repo {
		t.Fatal("configured repository should use clone directory")
	}
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if sessionRestoreDirectory("tpl_fixture", repo, false) != repo {
		t.Fatal("template must restore ACP state to the existing startup directory")
	}
	if sessionRestoreDirectory("session", repo, false) != workdir {
		t.Fatal("ordinary volume resume changed")
	}
	if err := os.Remove(repo); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), repo); err != nil {
		t.Fatal(err)
	}
	if sessionRestoreDirectory("tpl_fixture", repo, false) != workdir {
		t.Fatal("must not follow a workspace symlink")
	}
}
