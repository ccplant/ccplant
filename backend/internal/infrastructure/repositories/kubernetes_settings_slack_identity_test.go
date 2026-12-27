package repositories

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/slackidentity"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func slackRequest(t *testing.T, owner string) context.Context {
	t.Helper()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPut, "/", nil), httptest.NewRecorder())
	c.Request().Header.Set("X-API-Key", "fixture")
	user := entities.NewUser(entities.UserID(owner), entities.UserTypeRegular, owner)
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxTestAuth{user: user})(func(echo.Context) error { return nil })(c))
	return c.Request().Context()
}
func issueChallenge(t *testing.T, repo *KubernetesSettingsRepository, owner string) string {
	t.Helper()
	ctx := slackRequest(t, owner)
	s := entities.NewSettings(owner)
	g, ok := auth.AuthorizeSlackIdentity[auth.SlackLink](ctx, s)
	require.True(t, ok)
	code, norm, lookup, err := slackidentity.NewCode()
	require.NoError(t, err)
	s.SetSlackChallenge(&entities.SlackIdentityChallenge{Lookup: lookup, WorkspaceID: "T1", Salt: "salt", Hash: slackidentity.Digest(owner, "T1", "salt", norm), ExpiresAt: time.Now().Add(time.Minute), AttemptsRemaining: 5})
	change, ok := auth.BindSlackLink(ctx, g, s)
	require.True(t, ok)
	require.Error(t, repo.SaveSlackIdentity(slackRequest(t, owner), s, change))
	require.NoError(t, repo.SaveSlackIdentity(ctx, s, change))
	return code
}
func TestSlackChallengeConsumeIsSingleUse(t *testing.T) {
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	code := issueChallenge(t, repo, "owner")
	ctx := t.Context()
	stale, err := repo.FindByName(settingsaccess.Launch(ctx, "owner"), "owner")
	require.NoError(t, err)
	_, err = slackidentity.Complete(ctx, repo, "T1", "U1", code)
	require.NoError(t, err)
	require.Error(t, repo.Save(settingsWriteRequest(t, stale), stale))
	_, err = slackidentity.Complete(ctx, repo, "T1", "U1", code)
	require.Error(t, err)
	stored, err := repo.FindByName(settingsaccess.Launch(ctx, "owner"), "owner")
	require.NoError(t, err)
	require.Nil(t, stored.SlackChallenge())
	require.Equal(t, "dm_verified", stored.SlackIdentity().Assurance)
	require.True(t, stored.SlackHomeChannelEnabled())
	require.Error(t, repo.Delete(ctx, "owner"))
}
func TestVerifiedSlackIdentityHasOneGlobalOwner(t *testing.T) {
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	ctx := slackRequest(t, "owner-a")
	a, b := issueChallenge(t, repo, "owner-a"), issueChallenge(t, repo, "owner-b")
	_, err := slackidentity.Complete(ctx, repo, "T1", "U1", a)
	require.NoError(t, err)
	_, err = slackidentity.Complete(ctx, repo, "T1", "U1", b)
	require.ErrorIs(t, err, slackidentity.ErrConflict)
	owner, err := repo.ResolveVerifiedSlackIdentity(ctx, "managed", "T1", "U1")
	require.NoError(t, err)
	require.Equal(t, "owner-a", owner)
	s, err := repo.FindByName(settingsaccess.Launch(ctx, owner), owner)
	require.NoError(t, err)
	stale := *s
	grant, ok := auth.AuthorizeSlackIdentity[auth.SlackUnlink](ctx, s)
	require.True(t, ok)
	change, ok := auth.BindSlackUnlink(ctx, grant, s)
	require.True(t, ok)
	s.SetSlackIdentity(nil)
	require.NoError(t, repo.SaveSlackIdentity(ctx, s, change))
	require.Error(t, repo.SaveSlackIdentity(ctx, s, change))
	require.Error(t, repo.Save(settingsWriteRequest(t, &stale), &stale))
	fresh, err := repo.FindByName(settingsaccess.Launch(ctx, owner), owner)
	require.NoError(t, err)
	require.Nil(t, fresh.SlackIdentity())
	_, err = slackidentity.Complete(ctx, repo, "T1", "U1", b)
	require.NoError(t, err)
	owner, err = repo.ResolveVerifiedSlackIdentity(ctx, "managed", "T1", "U1")
	require.NoError(t, err)
	require.Equal(t, "owner-b", owner)
}

func settingsWriteRequest(t *testing.T, s *entities.Settings) context.Context {
	t.Helper()
	ctx := slackRequest(t, s.Name())
	g, ok := auth.AuthorizeSettings(ctx, s.Name(), entities.PermissionSettingsWrite)
	require.True(t, ok)
	return g.Observe(s).Bind(ctx)
}
func settingsDeleteRequest(t *testing.T, s *entities.Settings) context.Context {
	t.Helper()
	ctx := slackRequest(t, s.Name())
	g, ok := auth.AuthorizeSettings(ctx, s.Name(), entities.PermissionSettingsDelete)
	require.True(t, ok)
	return g.Observe(s).Bind(ctx)
}
