package repositories

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func newCredentialsRepoWithLibSQL(t *testing.T) (*KubernetesCredentialsRepository, func()) {
	t.Helper()
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "creds.db"), "")
	if err != nil {
		t.Fatalf("new libsql store: %v", err)
	}
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	return NewKubernetesCredentialsRepository(client, "default"), func() { _ = store.Close() }
}

func TestKubernetesCredentialsRepository_SaveUpdateCodexAuth(t *testing.T) {
	repo, cleanup := newCredentialsRepoWithLibSQL(t)
	defer cleanup()

	// First save (Create path).
	first := entities.NewCredentials("takutakahashi", json.RawMessage(`{"auth_mode":"chatgpt","v":1}`))
	first.SetFileType(sessionsettings.FileTypeCodexAuth)
	if err := repo.Save(credentialTestGrant(t, "takutakahashi", entities.PermissionCredentialsWrite), first); err != nil {
		t.Fatalf("initial save: %v", err)
	}

	// Second save of the same file type must Update the existing Secret.
	// This is the case that previously failed with "kv record version conflict"
	// because ResourceVersion was not propagated to the Update call.
	second := entities.NewCredentials("takutakahashi", json.RawMessage(`{"auth_mode":"chatgpt","v":2}`))
	second.SetFileType(sessionsettings.FileTypeCodexAuth)
	if err := repo.Save(credentialTestGrant(t, "takutakahashi", entities.PermissionCredentialsWrite), second); err != nil {
		t.Fatalf("update save: %v", err)
	}

	loaded, err := repo.FindByName(credentialTestGrant(t, "takutakahashi", entities.PermissionCredentialsUse), "takutakahashi")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	var got map[string]any
	for _, f := range loaded.Files() {
		if f.Path == sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth] {
			if err := json.Unmarshal([]byte(f.Content), &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
		}
	}
	if got["v"] != float64(2) {
		t.Fatalf("codex auth content = %v, want v=2", got)
	}
}

func TestKubernetesCredentialsRepository_SavePreservesOtherFileTypes(t *testing.T) {
	repo, cleanup := newCredentialsRepoWithLibSQL(t)
	defer cleanup()

	codex := entities.NewCredentials("takutakahashi", json.RawMessage(`{"auth_mode":"chatgpt"}`))
	codex.SetFileType(sessionsettings.FileTypeCodexAuth)
	if err := repo.Save(credentialTestGrant(t, "takutakahashi", entities.PermissionCredentialsWrite), codex); err != nil {
		t.Fatalf("save codex: %v", err)
	}

	claude := entities.NewCredentials("takutakahashi", json.RawMessage(`{"mcpOAuth":{}}`))
	claude.SetFileType(sessionsettings.FileTypeClaudeCredentials)
	if err := repo.Save(credentialTestGrant(t, "takutakahashi", entities.PermissionCredentialsWrite), claude); err != nil {
		t.Fatalf("save claude: %v", err)
	}

	loaded, err := repo.FindByName(credentialTestGrant(t, "takutakahashi", entities.PermissionCredentialsUse), "takutakahashi")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	paths := map[string]bool{}
	for _, f := range loaded.Files() {
		paths[f.Path] = true
	}
	wantCodex := sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth]
	wantClaude := sessionsettings.ManagedFileTypes[sessionsettings.FileTypeClaudeCredentials]
	if !paths[wantCodex] || !paths[wantClaude] {
		t.Fatalf("expected both file types present, got %v", paths)
	}
}

func TestCredentialSyncRejectsOlderSessionSnapshot(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesCredentialsRepository(client, "test")
	path := "/home/agentapi/.codex/auth.json"
	if err := repo.SaveFiles(credentialTestGrant(t, "alice", entities.PermissionCredentialsWrite), "alice", []sessionsettings.ManagedFile{{Path: path, Content: "new-token"}}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveFilesIfUnchanged(credentialTestGrant(t, "alice", entities.PermissionCredentialsWrite), "alice", []sessionsettings.ManagedFile{{Path: path, Content: "stale-token"}}, map[string]string{path: "old-hash"}); err == nil {
		t.Fatal("stale credential overwrote latest token")
	}
	credentials, err := repo.FindByName(credentialTestGrant(t, "alice", entities.PermissionCredentialsUse), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if credentials.Files()[0].Content != "new-token" {
		t.Fatal("latest token was changed")
	}
}

func TestCredentialGrantCollision(t *testing.T) {
	repo := NewKubernetesCredentialsRepository(fake.NewSimpleClientset(), "test")
	save := func(name string) error {
		return repo.SaveFiles(credentialTestGrant(t, name, entities.PermissionCredentialsWrite), name, nil)
	}
	if err := save("org/team"); err != nil {
		t.Fatal(err)
	}
	if save("org-team") == nil {
		t.Fatal("overwrote another owner")
	}
	if _, err := repo.FindByName(credentialTestGrant(t, "org-team", entities.PermissionCredentialsUse), "org-team"); err == nil {
		t.Fatal("read another owner")
	}
	if _, err := repo.FindByName(context.Background(), "org/team"); err == nil {
		t.Fatal("missing grant")
	}
	if repo.Delete(credentialTestGrant(t, "org/team", entities.PermissionCredentialsWrite), "org/team") == nil {
		t.Fatal("write grant allowed delete")
	}
}

func credentialTestGrant(t *testing.T, owner string, op entities.Permission) context.Context {
	t.Helper()
	ctx := sandboxTestRequest(t, owner)
	grant, ok := auth.AuthorizeCredentials(ctx, owner, op)
	if !ok {
		t.Fatal("missing grant")
	}
	return grant.Bind(ctx)
}

func TestCredentialRecreationRejectsStaleVersion(t *testing.T) {
	repo, cleanup := newCredentialsRepoWithLibSQL(t)
	defer cleanup()
	write := credentialTestGrant(t, "alice", entities.PermissionCredentialsWrite)
	save := func() {
		if err := repo.SaveFiles(write, "alice", []sessionsettings.ManagedFile{{Path: "file", Content: "fixture"}}); err != nil {
			t.Fatal(err)
		}
	}
	save()
	secrets := repo.client.CoreV1().Secrets(repo.namespace)
	old, err := secrets.Get(write, repo.secretName("alice"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(credentialTestGrant(t, "alice", entities.PermissionCredentialsDelete), "alice"); err != nil {
		t.Fatal(err)
	}
	save()
	if _, err := secrets.Update(write, old, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
		t.Fatal("stale update", err)
	}
	if err := secrets.Delete(write, old.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &old.ResourceVersion}}); !apierrors.IsConflict(err) {
		t.Fatal("stale delete", err)
	}
	read := credentialTestGrant(t, "alice", entities.PermissionCredentialsRead)
	creds, err := repo.FindByName(read, "alice")
	if err != nil || len(creds.Files()) != 1 || creds.Files()[0].Content != "" {
		t.Fatal("read must return metadata only")
	}
}

func TestCredentialListFiltersOwnersAndValues(t *testing.T) {
	repo := NewKubernetesCredentialsRepository(fake.NewSimpleClientset(), "test")
	for _, name := range []string{"alice", "team", "other"} {
		if err := repo.SaveFiles(credentialTestGrant(t, name, entities.PermissionCredentialsWrite), name, []sessionsettings.ManagedFile{{Path: "file", Content: "fixture"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.List(context.Background()); err == nil {
		t.Fatal("unauthenticated list")
	}
	list, err := repo.List(sandboxTestRequest(t, "team"))
	if err != nil || len(list) != 2 {
		t.Fatalf("list returned %d records, err=%v", len(list), err)
	}
	for _, item := range list {
		if item.Name() == "other" || len(item.Files()) != 1 || item.Files()[0].Content != "" {
			t.Fatal("unscoped record or value in list")
		}
	}
}
