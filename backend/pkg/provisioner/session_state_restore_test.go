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

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/bridge"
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

func TestVolumeRecoveryBeforeFirstSave(t *testing.T) {
	oldHome := runtimeHome
	runtimeHome = t.TempDir()
	t.Cleanup(func() { runtimeHome = oldHome })
	cwd := filepath.Join(runtimeHome, "workdir", "repo")
	require.NoError(t, os.MkdirAll(cwd, 0o700))
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", filepath.Join(runtimeHome, "workdir", ".agentapi", "session-state.tar.zst"))
	found, err := (&Server{}).restoreSessionState(t.Context(), "session-1", cwd, true)
	require.NoError(t, err)
	require.False(t, found)
	for agent, path := range map[string]string{
		"codex-acp":  ".codex/sessions/2026/01/02/rollout-thread-1.jsonl",
		"claude-acp": ".claude/projects/project/thread-1.jsonl",
	} {
		t.Run(agent, func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(cwd, ".acp-session-id"), []byte("thread-1"), 0o600))
			settings := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{AgentType: agent}}
			resume, _, err := volumeConversationState(cwd, settings, found)
			require.NoError(t, err)
			require.False(t, resume, "an unprompted thread has no durable transcript")
			transcript := filepath.Join(runtimeHome, path)
			require.NoError(t, os.MkdirAll(filepath.Dir(transcript), 0o700))
			require.NoError(t, os.WriteFile(transcript, []byte("{}\n"), 0o600))
			resume, _, err = volumeConversationState(cwd, settings, found)
			require.NoError(t, err)
			require.True(t, resume, "recover the live thread even without a saved archive")
		})
	}
}

func TestVolumeShutdownBeforeFirstCodexPrompt(t *testing.T) {
	oldHome := runtimeHome
	runtimeHome = t.TempDir()
	t.Cleanup(func() { runtimeHome = oldHome })
	cwd := t.TempDir()
	volume := filepath.Join(cwd, ".agentapi", "session-state.tar.zst")
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", volume)
	settings := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{AgentType: "codex-acp", ID: "session-1"}}
	require.NoError(t, os.WriteFile(filepath.Join(cwd, ".acp-session-id"), []byte("thread-1"), 0o600))
	marker := sessionstate.UnpromptedCodexPath(volume)
	b := bridge.New(nil, "thread-1", false, "", false)
	require.NoError(t, b.TrackUnprompted(marker, false))
	settings.Session.ResumeFrom = settings.Session.ID
	resume, empty, err := volumeConversationState(cwd, settings, false)
	require.NoError(t, err)
	require.True(t, resume && empty, "the marker also survives a crash before the first checkpoint")
	archive, err := os.Create(volume)
	require.NoError(t, err)
	require.NoError(t, sessionstate.PackConversation(archive, "codex-acp", "thread-1", runtimeHome, cwd))
	require.NoError(t, archive.Close())

	// Replace the ephemeral home, retaining only the original PVC.
	runtimeHome = t.TempDir()
	check := func(wantEmpty bool) {
		t.Helper()
		found, err := (&Server{}).restoreSessionState(t.Context(), "session-1", cwd, true)
		require.NoError(t, err)
		require.True(t, found)
		resume, empty, err := volumeConversationState(cwd, settings, found)
		require.NoError(t, err)
		require.True(t, resume, "must still suppress repeated initial instructions")
		require.Equal(t, wantEmpty, empty)
	}
	check(true)
	settings.Restart = true
	check(false)
	settings.Restart = false
	require.NoError(t, os.Remove(marker))
	check(false) // an old checkpoint alone cannot prove the thread was unused
	require.NoError(t, os.WriteFile(marker, []byte("other"), 0o600))
	check(false)
	require.NoError(t, os.WriteFile(marker, []byte("thread-1"), 0o600))
	history := filepath.Join(runtimeHome, ".session", "acp-history.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(history), 0o700))
	const commands = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"older-unused-thread","update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}}`
	const models = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"thread-1","update":{"sessionUpdate":"config_option_update","configOptions":[]}}}`
	const prompt = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"thread-1","update":{"sessionUpdate":"user_message_chunk"}}}`
	require.NoError(t, os.WriteFile(history, []byte(commands+"\n"+models+"\n"), 0o600))
	check(true)
	require.NoError(t, os.WriteFile(history, []byte(commands+"\n"+prompt+"\n"), 0o600))
	check(false)
	require.NoError(t, os.WriteFile(history, []byte("partial"), 0o600))
	check(false)
	require.NoError(t, os.Remove(history))
	rollout := filepath.Join(runtimeHome, ".codex", "sessions", "rollout-thread-1.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(rollout), 0o700))
	require.NoError(t, os.WriteFile(rollout, []byte("{}\n"), 0o600))
	check(false)
}

func TestVolumeRestoreKeepsLiveThreadAndWorkspace(t *testing.T) {
	oldHome := runtimeHome
	t.Cleanup(func() { runtimeHome = oldHome })
	source := t.TempDir()
	cwd := filepath.Join(source, "workdir", "repo")
	volume := filepath.Join(source, "workdir", ".agentapi", "session-state.tar.zst")
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", volume)
	for name, data := range map[string]string{
		"workdir/repo/.acp-session-id":            "thread-1",
		".session/acp-history.jsonl":              "history\n",
		".session/acp-history.jsonl.cursors.json": "{}",
		".session/initial-message-sent-session-1": "sent",
		".claude/projects/project/thread-1.jsonl": "{}\n",
	} {
		path := filepath.Join(source, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(volume), 0o700))
	archive, err := os.Create(volume)
	require.NoError(t, err)
	require.NoError(t, sessionstate.PackVolumeRecovery(archive, "thread-1", source))
	require.NoError(t, archive.Close())
	require.True(t, workspaceAlreadyRestored("session-1"))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "notes.txt"), []byte("pending"), 0o600))
	for _, live := range []string{"thread-2", "thread-1", ""} {
		t.Run("live="+live, func(t *testing.T) {
			runtimeHome = t.TempDir()
			idFile := filepath.Join(cwd, ".acp-session-id")
			if live == "" {
				require.NoError(t, os.Remove(idFile))
			} else {
				require.NoError(t, os.WriteFile(idFile, []byte(live), 0o600))
				require.NoError(t, os.MkdirAll(filepath.Join(runtimeHome, ".claude/projects/project"), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(runtimeHome, ".claude/projects/project", live+".jsonl"), []byte("newer\n"), 0o600))
			}
			found, err := (&Server{}).restoreSessionState(t.Context(), "session-1", cwd, true)
			require.NoError(t, err)
			require.True(t, found)
			require.FileExists(t, initialMessageMarkerPath(runtimeHome, "session-1"))
			require.FileExists(t, filepath.Join(cwd, "notes.txt"))
			id, err := sessionstate.ReadSessionID(cwd)
			require.NoError(t, err)
			if live == "" {
				require.Equal(t, "thread-1", id)
			} else {
				require.Equal(t, live, id)
				data, err := os.ReadFile(filepath.Join(runtimeHome, ".claude/projects/project", live+".jsonl"))
				require.NoError(t, err)
				require.Equal(t, "newer\n", string(data))
			}
			history := filepath.Join(runtimeHome, ".session", "acp-history.jsonl")
			if id == "thread-1" {
				require.FileExists(t, history)
				require.FileExists(t, history+".cursors.json")
			} else {
				require.NoFileExists(t, history)
				require.NoFileExists(t, history+".cursors.json")
			}
		})
	}
}

func TestVolumeRestoreCannotFallBackToFreshConversation(t *testing.T) {
	enabled := true
	archive := filepath.Join(t.TempDir(), "session-state.tar.zst")
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", archive)
	require.NoError(t, os.WriteFile(archive, []byte("truncated"), 0o600))
	found, err := (&Server{}).restoreSessionState(t.Context(), "session-1", t.TempDir(), true)
	require.Error(t, err)
	require.False(t, found)
	for _, agent := range []string{"claude-acp", "codex-acp"} {
		settings := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{AgentType: agent, AutoSuspendEnabled: &enabled}}
		require.False(t, ignoreStartupRestoreFailure(settings, err, found, false))
		settings.Session.ResumeFrom = "session-1"
		require.False(t, ignoreStartupRestoreFailure(settings, nil, false, true))
		require.Equal(t, "session-1", settings.Session.ResumeFrom)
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
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", "")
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
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", "")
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
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", "")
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
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", "")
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

func TestVolumeRestoreDirectoryUsesLiveMarker(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", filepath.Join(root, ".agentapi", "session-state.tar.zst"))
	require.NoError(t, os.MkdirAll(repo, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".acp-session-id"), []byte("thread"), 0600))
	require.Equal(t, repo, sessionRestoreDirectory("session", repo, false))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".acp-session-id"), []byte("other"), 0600))
	require.Equal(t, root, sessionRestoreDirectory("session", repo, false))
}

func TestReadyAgentFencesProvisioningAndExit(t *testing.T) {
	s := NewWithHost("127.0.0.1", 0, "")
	s.activeSettings = &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{AgentType: "codex-acp"}}
	s.status = StatusProvisioning
	s.agentExited = make(chan struct{})
	agent, generation := s.ReadyAgent()
	require.Empty(t, agent)
	require.Nil(t, generation)
	require.True(t, s.publishAgentReady(t.Context()))
	agent, generation = s.ReadyAgent()
	require.Equal(t, "codex-acp", agent)
	require.True(t, generation == s.agentExited)
	s.recordAgentExit(nil)
	agent, generation = s.ReadyAgent()
	require.Empty(t, agent)
	require.Nil(t, generation)
}
