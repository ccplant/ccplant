package webhook

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type webhookEditor struct{ webhookAuthFixture }

func (webhookEditor) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	u := entities.NewUser("alice", entities.UserTypeAPIKey, "alice")
	u.MarkNamedAPIToken()
	u.SetPermissions([]entities.Permission{entities.PermissionWebhookUpdate})
	return u, nil
}
func TestWebhookChangedReferences(t *testing.T) {
	c := echo.New().NewContext(httptest.NewRequest("PUT", "/webhooks/hook", nil), httptest.NewRecorder())
	c.Request().Header.Set("X-API-Key", "fixture")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, webhookEditor{})(func(echo.Context) error { return nil })(c))
	ctx := c.Request().Context()
	makeHook := func(profile string) *entities.Webhook {
		w := entities.NewWebhook("hook", "test", "alice", entities.WebhookTypeCustom)
		cfg := entities.NewWebhookSessionConfig()
		cfg.SetSessionProfileID(profile)
		w.SetSessionConfig(cfg)
		return w
	}
	ctl := NewWebhookController(nil)
	old, next := makeHook("existing"), makeHook("existing")
	next.SessionConfig().SetInitialMessageTemplate("different prompt")
	require.True(t, ctl.editsAllowed(ctx, old, next))
	require.False(t, ctl.editsAllowed(ctx, old, makeHook("other")))
	for _, tags := range []map[string]string{{"repository": "{{.repo}}"}, {"schedule_id": "other"}, {"username": "{{.actor}}"}, {"credential_source": "github_sender"}} {
		next.SessionConfig().SetTags(tags)
		require.False(t, ctl.editsAllowed(ctx, old, next))
	}
	next = makeHook("existing")
	tr := entities.NewWebhookTrigger("id", "test")
	next.SetTriggers([]entities.WebhookTrigger{tr, tr})
	require.False(t, ctl.editsAllowed(ctx, old, next))
}
func TestWebhookDeliveryIdentity(t *testing.T) {
	w := entities.NewWebhook("hook", "test", "alice", entities.WebhookTypeGitHub)
	w.SetRevision("a")
	g := entities.NewWebhookGitHubConfig()
	g.SetAllowedRepositories([]string{"org/repo"})
	g.SetAllowedEvents([]string{"push"})
	w.SetGitHub(g)
	p := &GitHubPayload{Repository: &GitHubRepository{FullName: "org/repo"}}
	require.True(t, allowedGitHub(w, "push", p))
	require.False(t, allowedGitHub(w, "issues", p))
	p.Repository.FullName = "other/repo"
	require.False(t, allowedGitHub(w, "push", p))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	grant := verifiedContext(ctx, w)
	require.True(t, verified(grant, w))
	w.SetRevision("b")
	require.False(t, verified(grant, w))
	w.SetRevision("a")
	cancel()
	require.False(t, verified(context.WithoutCancel(grant), w))
}
