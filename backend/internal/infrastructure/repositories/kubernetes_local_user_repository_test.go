package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKubernetesLocalUserRepositoryCreateGetAndConflict(t *testing.T) {
	repo := NewKubernetesLocalUserRepository(fake.NewSimpleClientset(), "default")
	user, err := entities.NewLocalUser("alice", "Alice", "alice@example.com", entities.RoleUser, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := createLocalFixture(t, repo, user); err != nil {
		t.Fatal(err)
	}
	got, err := repo.LookupForAuthentication(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "alice" || got.DisplayName != "Alice" || got.ID != user.ID {
		t.Fatalf("unexpected user: %#v", got)
	}
	duplicate, err := entities.NewLocalUser("alice", "Another Alice", "", entities.RoleUser, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := createLocalFixture(t, repo, duplicate); !errors.Is(err, entities.ErrLocalUserAlreadyExists) {
		t.Fatalf("expected conflict, got %v", err)
	}
}

func TestKubernetesLocalUserRepositoryNotFound(t *testing.T) {
	repo := NewKubernetesLocalUserRepository(fake.NewSimpleClientset(), "default")
	_, err := repo.LookupForAuthentication(context.Background(), "missing")
	if !errors.Is(err, entities.ErrLocalUserNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
}

func TestKubernetesLocalUserRepositoryStatusTransitionRejectsStaleRestore(t *testing.T) {
	repo := NewKubernetesLocalUserRepository(fake.NewSimpleClientset(), "default")
	user, err := entities.NewLocalUser("alice", "Alice", "", entities.RoleUser, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := createLocalFixture(t, repo, user); err != nil {
		t.Fatal(err)
	}
	if _, err := transitionLocalFixture(t, repo, user.ID, entities.UserStatusActive, entities.UserStatusSuspended); err != nil {
		t.Fatal(err)
	}
	if _, err := transitionLocalFixture(t, repo, user.ID, entities.UserStatusSuspended, entities.UserStatusInactive); err != nil {
		t.Fatal(err)
	}
	if _, err := transitionLocalFixture(t, repo, user.ID, entities.UserStatusSuspended, entities.UserStatusActive); !errors.Is(err, entities.ErrInvalidUserStatusTransition) {
		t.Fatalf("stale restore error = %v", err)
	}
	got, err := repo.LookupForAuthentication(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != entities.UserStatusInactive {
		t.Fatalf("status = %s, want inactive", got.Status)
	}
}

func localAdminRequest(t *testing.T) context.Context {
	t.Helper()
	u := entities.NewUser("admin", entities.UserTypeRegular, "admin")
	require.NoError(t, u.SetRoles([]entities.Role{entities.RoleAdmin}))
	c := echo.New().NewContext(httptest.NewRequest("POST", "/admin/users", nil), httptest.NewRecorder())
	c.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxTestAuth{user: u})(func(echo.Context) error { return nil })(c))
	return c.Request().Context()
}
func createLocalFixture(t *testing.T, r *KubernetesLocalUserRepository, u *entities.LocalUser) error {
	t.Helper()
	ctx := localAdminRequest(t)
	g, ok := auth.AuthorizeLocalUser(ctx, u.ID, auth.LocalUserCreate{User: *u})
	require.True(t, ok)
	return r.Create(ctx, g)
}
func transitionLocalFixture(t *testing.T, r *KubernetesLocalUserRepository, id entities.UserID, from, to entities.UserStatus) (*entities.LocalUser, error) {
	t.Helper()
	ctx := localAdminRequest(t)
	g, ok := auth.AuthorizeLocalUser(ctx, id, auth.LocalUserTransition{From: from, To: to})
	require.True(t, ok)
	return r.TransitionStatus(ctx, g)
}

func TestLocalUserDeleteRecreateAndCAS(t *testing.T) {
	ctx := localAdminRequest(t)
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "users.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	r := NewKubernetesLocalUserRepository(kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store), "test")
	u, err := entities.NewLocalUser("fixture", "", "", entities.RoleUser, "admin")
	require.NoError(t, err)
	require.NoError(t, createLocalFixture(t, r, u))
	old, existing, err := r.find(ctx, u.ID)
	require.NoError(t, err)
	update, ok := auth.AuthorizeLocalUser(ctx, u.ID, auth.LocalUserUpdate{Expected: existing.Version, SetDisplayName: true, DisplayName: "Updated"})
	require.True(t, ok)
	_, err = r.Update(localAdminRequest(t), update)
	require.ErrorIs(t, err, entities.ErrLocalUserDenied)
	_, err = r.Update(ctx, update)
	require.NoError(t, err)
	_, err = r.Update(ctx, update)
	require.ErrorIs(t, err, entities.ErrLocalUserConflict)
	del, ok := auth.AuthorizeLocalUser(ctx, u.ID, auth.LocalUserDelete{})
	require.True(t, ok)
	require.NoError(t, r.Delete(ctx, del))
	replacement, err := entities.NewLocalUser("fixture", "", "", entities.RoleUser, "admin")
	require.NoError(t, err)
	require.NoError(t, createLocalFixture(t, r, replacement))
	require.ErrorIs(t, r.commit(ctx, old, existing), entities.ErrLocalUserConflict)
	_, err = r.LookupForAuthentication(ctx, u.ID)
	require.ErrorIs(t, err, entities.ErrLocalUserDeleted)
	_, err = r.LookupForAuthentication(ctx, replacement.ID)
	require.NoError(t, err)
}

func TestLocalUserInvalidProfileIsolation(t *testing.T) {
	ctx := localAdminRequest(t)
	client := fake.NewSimpleClientset()
	r := NewKubernetesLocalUserRepository(client, "test")
	bad, err := entities.NewLocalUser("oldfixture", "", "", entities.RoleUser, "admin")
	require.NoError(t, err)
	require.NoError(t, createLocalFixture(t, r, bad))
	row, _, err := r.find(ctx, bad.ID)
	require.NoError(t, err)
	bad.Role = "invalid"
	row.Data[localUserDataKey], err = json.Marshal(bad)
	require.NoError(t, err)
	_, err = client.CoreV1().Secrets("test").Update(ctx, row, metav1.UpdateOptions{})
	require.NoError(t, err)
	good, err := entities.NewLocalUser("newfixture", "", "", entities.RoleUser, "admin")
	require.NoError(t, err)
	require.NoError(t, createLocalFixture(t, r, good))
	_, err = r.LookupForAuthentication(ctx, bad.ID)
	require.Error(t, err)
	require.NotErrorIs(t, err, entities.ErrLocalUserNotFound)
	_, err = r.LookupForAuthentication(ctx, good.ID)
	require.NoError(t, err)
	grant, ok := auth.AuthorizeLocalUser(ctx, "", auth.LocalUserList{})
	require.True(t, ok)
	users, err := r.List(ctx, grant)
	require.NoError(t, err)
	require.Len(t, users, 1)
	require.Equal(t, good.ID, users[0].ID)
}
