package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadVolumeTemplateSnapshotAuthenticatesRuntimeID(t *testing.T) {
	var gotPath, gotSnapshot, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotSnapshot, gotAuth = r.URL.Path, r.URL.Query().Get("snapshot_id"), r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	archive := filepath.Join(t.TempDir(), "state.tar.zst")
	if err := os.WriteFile(archive, []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := uploadVolumeTemplateSnapshot(server.URL, "session-token", "runtime-session", "tpl_snapshot", file); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/internal/session-state/runtime-session" || gotSnapshot != "tpl_snapshot" || gotAuth != "Bearer session-token" {
		t.Fatalf("path=%q snapshot=%q auth=%q", gotPath, gotSnapshot, gotAuth)
	}
}

func TestSessionStateUploadURLTargetsImmutableTemplateSnapshot(t *testing.T) {
	got, err := sessionStateUploadURL("https://manager.example/api/v1/", "runtime/session", "tpl_snapshot")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://manager.example/api/v1/internal/session-state/runtime%2Fsession?snapshot_id=tpl_snapshot" {
		t.Fatalf("upload URL = %q", got)
	}
	if _, err := sessionStateUploadURL("https://manager.example/api/v1", "runtime", "session-snapshot"); err == nil {
		t.Fatal("non-template snapshot ID was accepted")
	}
}

func TestSessionStateHTTPClientBypassesWorkloadProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://agent-proxy.invalid")
	t.Setenv("HTTPS_PROXY", "http://agent-proxy.invalid")
	transport, ok := sessionStateHTTPClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", sessionStateHTTPClient().Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("session state client inherited workload proxy settings")
	}
}

func TestSessionStateRuntimeIDPrefersAllocatedWorkload(t *testing.T) {
	t.Setenv("AGENTAPI_SESSION_ID", "public-session")
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "allocated-workload")
	if got := sessionStateRuntimeID(); got != "allocated-workload" {
		t.Fatalf("sessionStateRuntimeID() = %q, want allocated-workload", got)
	}
}

func TestBackupSessionStateRejectsCheckpointBeforeRestoreCompletes(t *testing.T) {
	complete, err := sessionRestoreCompletedInDir(t.TempDir(), "restore-pending-"+t.Name())
	if err != nil || complete {
		t.Fatalf("complete=%v error=%v, want incomplete restore", complete, err)
	}
}

func TestSessionRestoreCompletedAcceptsPublicSessionMarker(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "agentapi-session-restore-complete-public-session")
	if err := os.WriteFile(marker, []byte("complete"), 0o600); err != nil {
		t.Fatal(err)
	}
	complete, err := sessionRestoreCompletedInDir(dir, "allocated-session")
	if err != nil || !complete {
		t.Fatalf("complete=%v err=%v", complete, err)
	}
}

func TestSessionStateCWDPrefersCloneDirectory(t *testing.T) {
	hookCWD := t.TempDir()
	cloneDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(cloneDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(hookCWD)
	t.Setenv("AGENTAPI_CLONE_DIR", cloneDir)

	got, err := sessionStateCWD()
	if err != nil {
		t.Fatal(err)
	}
	if got != cloneDir {
		t.Fatalf("sessionStateCWD() = %q, want %q", got, cloneDir)
	}
}

func TestSessionStateCWDFallsBackOutsideGitClone(t *testing.T) {
	hookCWD := t.TempDir()
	t.Chdir(hookCWD)
	t.Setenv("AGENTAPI_CLONE_DIR", t.TempDir())

	got, err := sessionStateCWD()
	if err != nil {
		t.Fatal(err)
	}
	if got != hookCWD {
		t.Fatalf("sessionStateCWD() = %q, want %q", got, hookCWD)
	}
}

func TestWriteSessionStateVolumeAtomicallyCreatesArchive(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, ".acp-session-id"), []byte("thread-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The production archive lives inside the persisted workdir. Packing a
	// non-Git workspace must not include the archive (or its temporary file).
	path := filepath.Join(cwd, ".agentapi", "session-state.tar.zst")
	if err := writeSessionStateVolume(path, "codex-acp", "thread-1", home, cwd); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("archive size=%d mode=%o", info.Size(), info.Mode().Perm())
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".session-state-*.tmp"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("temporary archives remain: %v (err=%v)", matches, err)
	}
}

func TestBackupWorkspaceSnapshot(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if err := os.WriteFile(filepath.Join(tmp, "agentapi-session-restore-complete-runtime"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("notes.txt", []byte("workspace"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PROVISIONER_TOKEN", "test-token")
	t.Setenv("AGENTAPI_SESSION_ID", "runtime")
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "")
	t.Setenv("AGENTAPI_AGENT_TYPE", "claude-acp")
	t.Setenv("AGENTAPI_CLONE_DIR", "")
	t.Setenv("CCPLANT_RUNTIME_FROM_STDIN", "")
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", "")
	t.Setenv("AGENTAPI_REQUIRE_SESSION_STATE_BACKUP", "")
	t.Setenv("AGENTAPI_SESSION_TEMPLATE_SNAPSHOT_ID", "tpl_snapshot")
	t.Run("missing ACP session", func(t *testing.T) {
		t.Setenv("SESSION_STATE_PROXY_URL", "http://127.0.0.1:0")
		t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", filepath.Join(t.TempDir(), "state"))
		if err := runBackupSessionState(nil, nil); err == nil || !strings.Contains(err.Error(), "ACP session id is empty") {
			t.Fatalf("pack error: %v", err)
		}
	})
	if err := os.WriteFile(".acp-session-id", []byte("thread-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Workspace-only managers cannot accept a multipart upload under the session ID.
	for _, status := range []int{http.StatusNoContent, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || r.URL.RequestURI() != "/internal/session-state/runtime?snapshot_id=tpl_snapshot" || r.Header.Get("Authorization") != "Bearer test-token" {
					t.Errorf("unexpected upload %s %s", r.Method, r.URL)
				}
				if n, err := io.Copy(io.Discard, r.Body); err != nil || n == 0 {
					t.Errorf("archive bytes=%d err=%v", n, err)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			t.Setenv("SESSION_STATE_PROXY_URL", server.URL)
			err := runBackupSessionState(nil, nil)
			if status == http.StatusNoContent && err != nil || status == http.StatusServiceUnavailable && (err == nil || !strings.Contains(err.Error(), "HTTP 503")) {
				t.Fatalf("upload HTTP %d: %v", status, err)
			}
		})
	}
}
