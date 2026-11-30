package entities

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStorageApplyFilesUsesOneMonotonicBatchRevision(t *testing.T) {
	storage := NewStorage("storage-1", "shared", "", "alice", ScopeUser, "", StorageKindObjectSnapshot, "", "", "")

	revision, err := storage.ApplyFiles([]StorageFile{{Path: "a.txt", Digest: "a"}, {Path: "b.txt", Digest: "b"}})
	require.NoError(t, err)
	require.Equal(t, int64(1), revision)
	a, ok := storage.File("a.txt")
	require.True(t, ok)
	b, ok := storage.File("b.txt")
	require.True(t, ok)
	require.Equal(t, revision, a.Revision)
	require.Equal(t, revision, b.Revision)

	_, err = storage.ApplyFiles([]StorageFile{{Path: "a.txt", Deleted: true}})
	require.NoError(t, err)
	a, ok = storage.File("a.txt")
	require.True(t, ok)
	require.True(t, a.Deleted)
	require.Equal(t, int64(2), a.Revision)
	require.Equal(t, int64(1), b.Revision)
}

func TestStorageApplyFilesRejectsResurrectionWithoutAdvancingRevision(t *testing.T) {
	storage := NewStorage("storage-1", "shared", "", "alice", ScopeUser, "", StorageKindObjectSnapshot, "", "", "")
	_, err := storage.ApplyFiles([]StorageFile{{Path: "a.txt", Digest: "old"}})
	require.NoError(t, err)
	deletedRevision, err := storage.ApplyFiles([]StorageFile{{Path: "a.txt", Deleted: true}})
	require.NoError(t, err)

	revision, err := storage.ApplyFiles([]StorageFile{{Path: "a.txt", Digest: "stale"}})
	var deleted ErrStorageFileDeleted
	require.ErrorAs(t, err, &deleted)
	require.Equal(t, "a.txt", deleted.Path)
	require.Equal(t, deletedRevision, revision)
	require.Equal(t, deletedRevision, storage.Revision())
	file, ok := storage.File("a.txt")
	require.True(t, ok)
	require.True(t, file.Deleted)
	require.Empty(t, file.Digest)
}

func TestStorageApplyFilesRejectsResurrectionInsideBatchAtomically(t *testing.T) {
	storage := NewStorage("storage-1", "shared", "", "alice", ScopeUser, "", StorageKindObjectSnapshot, "", "", "")
	revision, err := storage.ApplyFiles([]StorageFile{
		{Path: "a.txt", Deleted: true},
		{Path: "a.txt", Digest: "late"},
	})
	require.ErrorIs(t, err, ErrStorageFileDeleted{Path: "a.txt"})
	require.Zero(t, revision)
	require.Zero(t, storage.Revision())
	_, ok := storage.File("a.txt")
	require.False(t, ok)
}

func TestValidateStoragePath(t *testing.T) {
	for _, valid := range []string{"file.txt", "dir/file.txt", ".config/value"} {
		require.NoError(t, ValidateStoragePath(valid), valid)
	}
	for _, invalid := range []string{"", "/etc/passwd", "../outside", "dir/../file", `dir\file`, ".ccplant-storage/state"} {
		require.Error(t, ValidateStoragePath(invalid), invalid)
	}
}

func TestStorageValidationRejectsUnknownKind(t *testing.T) {
	storage := NewStorage("storage-1", "shared", "", "alice", ScopeUser, "", StorageKind("other"), "", "", "")
	require.ErrorContains(t, storage.Validate(), "object_snapshot")
}
