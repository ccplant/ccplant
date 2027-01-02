package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestRestoreObjectStorages(t *testing.T) {
	content := []byte("shared value")
	digestBytes := sha256.Sum256(content)
	digest := hex.EncodeToString(digestBytes[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		require.Equal(t, "Bearer secret", request.Header.Get("Authorization"))
		require.Equal(t, "/storages/storage-1/files/dir/value.txt", request.URL.Path)
		_, _ = w.Write(content)
	}))
	defer server.Close()

	mount := t.TempDir()
	settings := &sessionsettings.SessionSettings{
		Env:           map[string]string{"AGENTAPI_KEY": "secret"},
		ParentRuntime: &sessionsettings.ParentRuntimeConfig{Endpoint: server.URL},
		Storages: []sessionsettings.StorageAttachment{{
			StorageID: "storage-1", MountPath: mount, Kind: "object_snapshot",
			Files: []sessionsettings.StorageFile{{Path: "dir/value.txt", Digest: digest, Mode: 0o600}},
		}},
	}
	provisioner := NewWithHost("127.0.0.1", 0, "")
	provisioner.ConfigureCLIBroker(server.URL, "session-1")
	provisioner.brokerKey = "secret"
	delete(settings.Env, "AGENTAPI_KEY")
	require.NoError(t, provisioner.restoreObjectStorages(context.Background(), settings))
	data, err := os.ReadFile(filepath.Join(mount, "dir", "value.txt"))
	require.NoError(t, err)
	require.Equal(t, content, data)
	info, err := os.Stat(filepath.Join(mount, "dir", "value.txt"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestRestoreObjectStorageUsesStoragePath(t *testing.T) {
	content := []byte("rollout")
	digestBytes := sha256.Sum256(content)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		require.Equal(t, "/storages/state/files/session-state/codex/sessions/rollout.jsonl", request.URL.Path)
		_, _ = w.Write(content)
	}))
	defer server.Close()

	mount := t.TempDir()
	settings := &sessionsettings.SessionSettings{
		Env: map[string]string{"AGENTAPI_KEY": "secret"}, ParentRuntime: &sessionsettings.ParentRuntimeConfig{Endpoint: server.URL},
		Storages: []sessionsettings.StorageAttachment{{
			StorageID: "state", StoragePath: "session-state/codex", MountPath: mount, Kind: "object_snapshot",
			Files: []sessionsettings.StorageFile{{Path: "sessions/rollout.jsonl", Digest: hex.EncodeToString(digestBytes[:])}},
		}},
	}
	provisioner := NewWithHost("127.0.0.1", 0, "")
	provisioner.ConfigureCLIBroker(server.URL, "session-1")
	provisioner.brokerKey = "secret"
	delete(settings.Env, "AGENTAPI_KEY")
	require.NoError(t, provisioner.restoreObjectStorages(context.Background(), settings))
	data, err := os.ReadFile(filepath.Join(mount, "sessions", "rollout.jsonl"))
	require.NoError(t, err)
	require.Equal(t, content, data)
}

func TestSafeStorageTargetRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	_, err := safeStorageTarget(root, "../outside")
	require.Error(t, err)
	target, err := safeStorageTarget(root, "dir/file")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "dir", "file"), target)
}

func TestStorageSyncUploadsFilesPresentBeforeWorkerStarts(t *testing.T) {
	mount := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(mount, "initial.txt"), []byte("initial"), 0o640))

	var uploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		require.Equal(t, "Bearer secret", request.Header.Get("Authorization"))
		switch request.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"revision":0,"files":[]}`))
		case http.MethodPut:
			require.Equal(t, "/storages/storage-1/files/workspace/initial.txt", request.URL.Path)
			uploads.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request: %s %s", request.Method, request.URL.Path)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancellation performs a final sync without waiting for the ticker
	runOneStorageSync(ctx, server.Client(), server.URL, "secret", sessionsettings.StorageAttachment{
		StorageID: "storage-1", StoragePath: "workspace", MountPath: mount, Kind: "object_snapshot",
	})
	require.EqualValues(t, 1, uploads.Load())
}

func TestStorageSyncTombstoneWinsOverDirtyLocalFile(t *testing.T) {
	mount := t.TempDir()
	path := filepath.Join(mount, "shared.txt")
	require.NoError(t, os.WriteFile(path, []byte("locally changed"), 0o640))

	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"revision":2,"files":[{"path":"shared.txt","deleted":true,"revision":2}]}`))
		default:
			writes.Add(1)
			w.WriteHeader(http.StatusConflict)
		}
	}))
	defer server.Close()

	last := map[string]storageLocalFile{"shared.txt": {digest: "old", mode: 0o640}}
	knownRevision := int64(1)
	syncStorageOnce(context.Background(), server.Client(), server.URL, "secret", sessionsettings.StorageAttachment{
		StorageID: "storage-1", MountPath: mount, Kind: "object_snapshot",
	}, last, &knownRevision)

	require.NoFileExists(t, path)
	require.NotContains(t, last, "shared.txt")
	require.EqualValues(t, 2, knownRevision)
	require.Zero(t, writes.Load(), "a tombstoned dirty file must not be pushed or deleted again")
}

func TestStorageSyncRetriesFailedPullBeforeAdvancingRevision(t *testing.T) {
	mount := t.TempDir()
	path := filepath.Join(mount, "shared.txt")
	old := []byte("old")
	require.NoError(t, os.WriteFile(path, old, 0o640))
	oldDigest := sha256.Sum256(old)
	newContent := []byte("new")
	newDigest := sha256.Sum256(newContent)

	var fileReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.RawQuery == "include_deleted=true" {
			_, _ = w.Write([]byte(`{"revision":2,"files":[{"path":"shared.txt","digest":"` + hex.EncodeToString(newDigest[:]) + `","revision":2}]}`))
			return
		}
		if fileReads.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(newContent)
	}))
	defer server.Close()

	last := map[string]storageLocalFile{"shared.txt": {digest: hex.EncodeToString(oldDigest[:]), mode: 0o640}}
	knownRevision := int64(1)
	storage := sessionsettings.StorageAttachment{StorageID: "storage-1", MountPath: mount, Kind: "object_snapshot", ReadOnly: true}
	syncStorageOnce(context.Background(), server.Client(), server.URL, "secret", storage, last, &knownRevision)
	require.EqualValues(t, 1, knownRevision, "failed pull must remain eligible for reconciliation")

	syncStorageOnce(context.Background(), server.Client(), server.URL, "secret", storage, last, &knownRevision)
	require.EqualValues(t, 2, knownRevision)
	require.Equal(t, newContent, mustReadFile(t, path))
	require.EqualValues(t, 2, fileReads.Load())
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

func TestRegularRootStorageSyncExcludesManagedNamespaces(t *testing.T) {
	storage := sessionsettings.StorageAttachment{StorageID: "state", MountPath: "/home/agentapi/memory"}
	require.True(t, storageSyncPathAllowed(storage, "notes/todo.md"))
	require.False(t, storageSyncPathAllowed(storage, "session-state/codex/state.json"))
	require.False(t, storageSyncPathAllowed(storage, "workspace/repo/file.txt"))
	require.False(t, storageSyncPathAllowed(storage, ".ccplant/namespaces/v1/ab/value.txt"))

	storage.Managed = true
	require.True(t, storageSyncPathAllowed(storage, "session-state/codex/state.json"))
}

func TestStorageManifestUnauthorizedBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls int
		client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			status := http.StatusUnauthorized
			if calls == 7 {
				status = http.StatusOK
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}
		go runOneStorageSync(ctx, client, "https://storage.example", "key", sessionsettings.StorageAttachment{StorageID: "test", MountPath: t.TempDir(), ReadOnly: true})
		for i, seconds := range []int{10, 20, 40, 80, 160, 300, 300, 10} {
			time.Sleep(time.Duration(seconds)*time.Second - time.Millisecond)
			synctest.Wait()
			require.Equal(t, i, calls)
			time.Sleep(time.Millisecond)
			synctest.Wait()
			require.Equal(t, i+1, calls)
		}
		cancel()
		synctest.Wait()
		require.Equal(t, 9, calls, "shutdown still flushes immediately")
	})
}
