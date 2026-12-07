package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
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
	if err := uploadVolumeTemplateSnapshot(server.URL, "session-token", "runtime-session", "tpl_snapshot", archive); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/internal/session-state/runtime-session" || gotSnapshot != "tpl_snapshot" || gotAuth != "Bearer session-token" {
		t.Fatalf("path=%q snapshot=%q auth=%q", gotPath, gotSnapshot, gotAuth)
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

// Workspace-only managers (session persistence backend "") reject the
// per-session checkpoint key. A template checkpoint must therefore upload
// straight to its tpl_* key and never start a per-session multipart upload.
func TestBackupSessionStateUploadsTemplateSnapshotWithoutVolume(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	var gotSnapshot, gotAuth string
	var gotBody int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.Method != http.MethodPut || r.URL.Path != "/internal/session-state/runtime-session" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		gotSnapshot, gotAuth = r.URL.Query().Get("snapshot_id"), r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotBody = len(body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if err := os.WriteFile(filepath.Join(tmp, "agentapi-session-restore-complete-runtime-session"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, ".acp-session-id"), []byte("thread-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "notes.txt"), []byte("workspace"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SESSION_STATE_PROXY_URL", server.URL)
	t.Setenv("PROVISIONER_TOKEN", "session-token")
	t.Setenv("AGENTAPI_SESSION_ID", "runtime-session")
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "")
	t.Setenv("AGENTAPI_AGENT_TYPE", "claude-acp")
	t.Setenv("AGENTAPI_CLONE_DIR", "")
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", "")
	t.Setenv("AGENTAPI_REQUIRE_SESSION_STATE_BACKUP", "1")
	t.Setenv("AGENTAPI_SESSION_TEMPLATE_SNAPSHOT_ID", "tpl_snapshot")

	err := runBackupSessionState(nil, nil)
	mu.Lock()
	defer mu.Unlock()
	if err != nil {
		t.Fatalf("runBackupSessionState() error = %v (requests=%v)", err, requests)
	}
	if len(requests) != 1 || gotSnapshot != "tpl_snapshot" || gotAuth != "Bearer session-token" || gotBody == 0 {
		t.Fatalf("requests=%v snapshot=%q auth=%q body=%d", requests, gotSnapshot, gotAuth, gotBody)
	}
}

func TestBackupSessionStateRejectsInvalidTemplateSnapshotID(t *testing.T) {
	if err := uploadPackedTemplateSnapshot("http://127.0.0.1:0", "token", "runtime", "not-a-template", "claude-acp", "", t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("expected invalid template snapshot ID to be rejected")
	}
}
