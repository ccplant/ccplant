package repositories

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestUserFileRepositoryGrantAndCAS(t *testing.T) {
	ctx := sandboxTestRequest(t)
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "files.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	repo := NewKubernetesUserFileRepository(client, "test")
	file := entities.NewUserFile("id", "name", "/home/agentapi/file", "fixture", "0600")
	create, ok := auth.AuthorizeUserFile[auth.UserFileCreate](ctx, "alice", "id")
	require.True(t, ok)
	_, err = repo.Create(context.Background(), "alice", file, create)
	require.ErrorIs(t, err, portrepos.ErrUserFileDenied)
	v1, err := repo.Create(ctx, "alice", file, create)
	require.NoError(t, err)
	_, err = repo.Create(ctx, "alice", file, create)
	require.ErrorIs(t, err, portrepos.ErrUserFileConflict)
	read, _ := auth.AuthorizeUserFile[auth.UserFileRead](ctx, "alice", "id")
	_, _, err = repo.FindByID(ctx, "bob", "id", read)
	require.ErrorIs(t, err, portrepos.ErrUserFileDenied)
	metadata, etag, err := repo.FindByID(ctx, "alice", "id", read)
	require.NoError(t, err)
	require.Equal(t, v1, etag)
	require.Empty(t, metadata.Content())
	require.True(t, metadata.HasContent())
	old, err := repo.load(ctx, "alice")
	require.NoError(t, err)
	update, _ := auth.AuthorizeUserFile[auth.UserFileUpdate](ctx, "alice", "id")
	name := "updated"
	_, v2, err := repo.Update(ctx, "alice", "id", v1, update, entities.UserFilePatch{Name: &name})
	require.NoError(t, err)
	require.NotEqual(t, v1, v2)
	del, _ := auth.AuthorizeUserFile[auth.UserFileDelete](ctx, "alice", "id")
	require.ErrorIs(t, repo.Delete(ctx, "alice", "id", v1, del), portrepos.ErrUserFileConflict)
	_, err = repo.commit(ctx, "alice", old, nil)
	require.ErrorIs(t, err, portrepos.ErrUserFileConflict)
	use, ok := auth.AuthorizeUserFileUse(ctx, "s", &entities.RunServerRequest{UserID: "alice"})
	require.True(t, ok)
	files, err := repo.ForSession(ctx, "s", "alice", use)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, "fixture", files[0].Content())
	require.Equal(t, name, files[0].Name())
	require.NoError(t, repo.Delete(ctx, "alice", "id", v2, del))
	_, err = repo.Create(ctx, "alice", file, create)
	require.NoError(t, err)
	_, err = repo.commit(ctx, "alice", old, files)
	require.ErrorIs(t, err, portrepos.ErrUserFileConflict)
	_, err = client.CoreV1().Secrets("test").Get(ctx, repo.secretName("alice"), metav1.GetOptions{})
	require.NoError(t, err)
}

func TestUserFileOwnerCollisionAndLegacy(t *testing.T) {
	ctx := sandboxTestRequest(t)
	repo := NewKubernetesUserFileRepository(fake.NewSimpleClientset(), "test")
	file := entities.NewUserFile("id", "name", "/home/agentapi/file", "fixture", "0600")
	create, _ := auth.AuthorizeUserFile[auth.UserFileCreate](ctx, "alice", "id")
	_, err := repo.Create(ctx, "alice", file, create)
	require.NoError(t, err)
	_, err = repo.load(ctx, "ALICE")
	require.ErrorIs(t, err, portrepos.ErrUserFileDenied)
	secret, err := repo.load(ctx, "alice")
	require.NoError(t, err)
	delete(secret.Annotations, userFileOwner)
	_, err = repo.client.CoreV1().Secrets("test").Update(ctx, secret, metav1.UpdateOptions{})
	require.NoError(t, err)
	_, err = repo.load(ctx, "alice")
	require.NoError(t, err)
	_, err = repo.load(ctx, "ALICE")
	require.ErrorIs(t, err, portrepos.ErrUserFileDenied)
}
