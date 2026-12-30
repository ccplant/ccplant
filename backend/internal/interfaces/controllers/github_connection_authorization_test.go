package controllers

import (
	"context"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"k8s.io/client-go/kubernetes/fake"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGitHubUseBoundToRequestAndLease(t *testing.T) {
	ctx := githubTestUse(t, nil)
	lease := githubBrokerLease{ConnectionID: "one", SessionID: "s", Repository: "org/a", Repositories: []string{"org/a"}, PrincipalID: "alice"}
	target := brokerTarget(lease)
	g, err := authorizeGitHubUse(ctx, nil, target)
	require.NoError(t, err)
	require.True(t, g.matches(ctx, target))
	for _, other := range []context.Context{githubTestUse(t, nil), authzscope.WithoutPrincipal(ctx), t.Context()} {
		require.False(t, g.matches(other, target))
	}
	for _, field := range []*string{&target.connection, &target.session, &target.repository, &target.purpose, &target.repositories, &target.principal} {
		old := *field
		*field = "other"
		require.False(t, g.matches(ctx, target))
		*field = old
	}
	c := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	require.ErrorIs(t, c.RevokeBrokerLeases(ctx, "s"), echo.ErrForbidden)
	require.ErrorIs(t, c.RevokeBrokerLeases(&githubRevocation{ctx, "other"}, "s"), echo.ErrForbidden)
	p := &entities.SessionParams{ConnectionID: "one"}
	require.True(t, auth.AllowsGitHubReference(ctx, nil, p))
	require.True(t, auth.AllowsGitHubReference(t.Context(), p, p))
	require.False(t, auth.AllowsGitHubReference(t.Context(), p, &entities.SessionParams{ConnectionID: "two"}))
}
func TestGitHubCallbackGrant(t *testing.T) {
	c := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	r := &githubCallback{t.Context()}
	state := githubOAuthState{ID: "a", Mode: "login", ConnectionID: "one", ExpiresAt: time.Now().Add(time.Minute)}
	require.NoError(t, c.createObject(r.ctx, stateSecretName("a"), githubOAuthStateLabel, state, nil))
	_, err := c.authorizeCallback(r, "a", "link")
	require.Error(t, err)
	g, err := c.authorizeCallback(r, "a", "login")
	require.NoError(t, err)
	_, err = c.consumeCallback(&githubCallback{r.ctx}, g, "a", "login")
	require.Error(t, err)
	_, err = c.consumeCallback(r, g, "a", "link")
	require.Error(t, err)
	_, err = c.consumeCallback(r, g, "a", "login")
	require.NoError(t, err)
	_, err = c.consumeCallback(r, g, "a", "login")
	require.Error(t, err)
}

type githubScheduleSource struct {
	schedule.Manager
	s *schedule.Schedule
}

func (src githubScheduleSource) Get(context.Context, string) (*schedule.Schedule, error) {
	return src.s, nil
}
func TestGitHubAutomationSourceRechecked(t *testing.T) {
	ctx := githubTestUse(t, nil)
	later := time.Now().Add(time.Minute)
	s := &schedule.Schedule{ID: "schedule", UserID: "alice", Scope: entities.ScopeUser, Status: schedule.ScheduleStatusActive, PendingExecution: &schedule.PendingExecution{ExecutionID: "e", SessionID: "s", ExpiresAt: later}}
	s.SessionConfig.Params = &entities.SessionParams{ConnectionID: "one", RepoFullName: "org/a"}
	c := SessionController{scheduleManager: githubScheduleSource{s: s}}
	claims := executiontoken.ExecutionClaims{UserID: "alice", ScheduleID: s.ID, Scope: s.Scope, ExecutionID: "e", SessionID: "s", ExpiresAt: later.Unix()}
	ctx = c.bindGitHubAutomation(ctx, claims, entities.StartRequest{}, "org/a", "one", nil)
	target := githubUseTarget{purpose: "broker", connection: "one", session: "s", repository: "org/a"}
	g, err := authorizeGitHubUse(ctx, nil, target)
	require.NoError(t, err)
	s.SessionConfig.Params.ConnectionID = "two"
	require.False(t, g.matches(ctx, target))
	s.SessionConfig.Params.ConnectionID = "one"
	s.UserID = "bob"
	require.False(t, g.matches(ctx, target))
	s.UserID = "alice"
	s.PendingExecution.ExpiresAt = time.Now().Add(-time.Second)
	require.False(t, g.matches(ctx, target))
}

func TestGitHubCleanupIsWorkerOnly(t *testing.T) {
	c := NewGitHubConnectionsController(fake.NewSimpleClientset(), "test", "")
	workers := serviceauth.NewWorkers("control", "slack")
	makeContext := func(token string) echo.Context {
		r := httptest.NewRequest("POST", "/internal/worker/github-broker/cleanup", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return echo.New().NewContext(r, httptest.NewRecorder())
	}
	require.ErrorIs(t, c.CleanupBrokerLeases(makeContext("control")), echo.ErrForbidden)
	require.ErrorIs(t, workers.Slack(c.CleanupBrokerLeases)(makeContext("slack")), echo.ErrForbidden)
	require.NoError(t, workers.Control(c.CleanupBrokerLeases)(makeContext("control")))
}

func TestWebhookBrokerRepositorySelector(t *testing.T) {
	const repo = "example/project"
	ctx := githubTestUse(t, nil)
	az := &auth.AuthorizationContext{User: entities.NewUser("alice", entities.UserTypeRegular, "alice"), PersonalScope: auth.PersonalScopeAuth{UserID: "alice", CanCreate: true, CanRead: true}}
	p := entities.NewSessionProfile("profile", "test", "alice")
	w := entities.NewWebhook("hook", "test", "alice", entities.WebhookTypeGitHub)
	w.SetRevision("r")
	tr := entities.NewWebhookTrigger("t", "merge")
	cfg := entities.NewWebhookSessionConfig()
	cfg.SetSessionProfileID(p.ID())
	tr.SetSessionConfig(cfg)
	w.SetTriggers([]entities.WebhookTrigger{tr})
	c := SessionController{githubWebhookRepo: &webhookStartFixture{w: w}, sessionProfileRepo: githubRoutingProfileRepo{profile: p}}
	req := entities.StartRequest{Scope: entities.ScopeUser, SessionProfileID: p.ID(), Tags: map[string]string{"repository": repo}}
	target := githubUseTarget{purpose: "broker", connection: "one", session: "s", repository: repo}
	for _, tc := range []struct {
		name, claim, selector, fixed string
		allowed                      bool
	}{
		{"signed match", repo, repo, "", true},
		{"unsigned", "", repo, "", false},
		{"different delivery", "example/other", repo, "", false},
		{"different selector", repo, "example/other", "", false},
		{"missing selector", repo, "", "", false},
		{"fixed destination conflict", repo, repo, "example/other", false},
		{"existing fixed destination", "", "", repo, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p.SetSelectorRepositories(nil)
			if tc.selector != "" {
				p.SetSelectorRepositories([]string{tc.selector})
			}
			cfg.SetTags(map[string]string{"repository": tc.fixed})
			x := executiontoken.ExecutionClaims{SessionID: "s", ExecutionID: "e", UserID: "alice", Scope: entities.ScopeUser, WebhookID: w.ID(), WebhookTriggerID: tr.ID(), WebhookRevision: w.Revision(), ExpiresAt: time.Now().Add(time.Minute).Unix(), VerifiedGitHubRepository: tc.claim}
			bound := c.bindGitHubAutomation(ctx, x, req, repo, "", az)
			_, err := authorizeGitHubUse(bound, nil, target)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, echo.ErrForbidden)
			}
		})
	}
}
