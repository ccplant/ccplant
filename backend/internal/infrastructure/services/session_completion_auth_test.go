package services

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/apitoken"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func completionToken(id string, owner entities.UserID) *entities.APIToken {
	return entities.NewAPIToken(id, "apt_completion", "apt_comp", "completion", entities.APITokenScopeUser, owner, "",
		[]entities.Permission{entities.PermissionSessionStatus, entities.PermissionSessionSendMessage}, nil, owner)
}

func TestSessionCompletionCredentialAndRevocation(t *testing.T) {
	ctx := t.Context()
	repo := newMemTokenRepo()
	svc := NewSimpleAuthService()
	svc.SetAPITokenRepository(repo)
	token := completionToken("public-id", "alice")
	require.NoError(t, repo.Create(ctx, token))
	require.NoError(t, svc.LoadBootstrapAdmin("admin", "admin", "bootstrap-key"))

	checkCredential := func(header, value, expectedID string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/start", nil)
		req.Header.Set(header, value)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		require.NoError(t, auth.AuthMiddleware(&config.Config{}, svc)(func(echo.Context) error { return nil })(c))
		credential, ok := auth.GetCredentialContext(c)
		require.True(t, ok)
		require.Equal(t, auth.CredentialKindAPIKey, credential.Kind)
		require.Empty(t, credential.Token)
		require.Equal(t, expectedID, credential.TokenID)
	}
	checkCredential("X-API-Key", token.Secret(), token.ID())
	require.NoError(t, svc.LoadAPIToken(ctx, token))
	checkCredential("Authorization", "Bearer "+token.Secret(), token.ID())
	checkCredential("X-API-Key", "bootstrap-key", "")

	allowed, err := svc.AuthorizeSessionCompletion(ctx, "alice", token.ID())
	require.NoError(t, err)
	require.True(t, allowed)
	require.NoError(t, repo.Delete(ctx, token.ID()))
	require.True(t, svc.IsAPITokenLoaded(token.Secret()))
	allowed, err = svc.AuthorizeSessionCompletion(ctx, "alice", token.ID())
	require.NoError(t, err)
	require.False(t, allowed)
}

func TestSessionCompletionRejectsInvalidNamedCredentialID(t *testing.T) {
	ctx := t.Context()
	for _, id := range []string{"", "apt_completion"} {
		svc := NewSimpleAuthService()
		token := completionToken(id, "alice")
		require.NoError(t, svc.LoadAPIToken(ctx, token))
		_, tokenID, err := svc.ValidateAPIKeyWithTokenID(ctx, token.Secret())
		require.Error(t, err)
		require.Empty(t, tokenID)
	}
}

func TestSessionCompletionRequiresCurrentUserTokenAndPermissions(t *testing.T) {
	expired := time.Now().Add(-time.Minute)
	both := []entities.Permission{entities.PermissionSessionStatus, entities.PermissionSessionSendMessage}
	for _, tc := range []struct {
		name        string
		owner       entities.UserID
		team        string
		permissions []entities.Permission
		expires     *time.Time
	}{
		{"expired", "alice", "", both, &expired},
		{"other owner", "bob", "", both, nil},
		{"team", "alice", "org/team", both, nil},
		{"no status", "alice", "", []entities.Permission{entities.PermissionSessionSendMessage}, nil},
		{"no send", "alice", "", []entities.Permission{entities.PermissionSessionStatus}, nil},
		{"only admin", "alice", "", []entities.Permission{entities.PermissionAdmin}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := entities.APITokenScopeUser
			if tc.team != "" {
				scope = entities.APITokenScopeTeam
			}
			token := entities.NewAPIToken("id", "apt_test", "apt_", "test", scope, tc.owner, tc.team, tc.permissions, tc.expires, "admin")
			repo := newMemTokenRepo()
			require.NoError(t, repo.Create(t.Context(), token))
			svc := NewSimpleAuthService()
			svc.SetAPITokenRepository(repo)
			allowed, err := svc.AuthorizeSessionCompletion(t.Context(), "alice", token.ID())
			require.NoError(t, err)
			require.False(t, allowed)
		})
	}
}

type completionOwnerLookupError struct{ err error }

func (e completionOwnerLookupError) LookupForAuthentication(context.Context, entities.UserID) (*entities.LocalUser, error) {
	return nil, e.err
}

func TestSessionCompletionRechecksLocalOwner(t *testing.T) {
	ctx := t.Context()
	local, err := entities.NewLocalUser("alice", "Alice", "", entities.RoleUser, "admin")
	require.NoError(t, err)
	svc := NewSimpleAuthService()
	svc.SetLocalUserRepository(localUserRepoStub{user: local})
	repo := newMemTokenRepo()
	require.NoError(t, repo.Create(ctx, completionToken("token", local.ID)))
	svc.SetAPITokenRepository(repo)
	check := func(want bool) {
		t.Helper()
		for _, id := range []string{"", "token"} {
			allowed, err := svc.AuthorizeSessionCompletion(ctx, string(local.ID), id)
			require.NoError(t, err)
			require.Equal(t, want, allowed)
		}
	}
	check(true)
	local.Status = entities.UserStatusSuspended
	check(false)
	svc.SetLocalUserRepository(completionOwnerLookupError{entities.ErrLocalUserDeleted})
	check(false)
	transient := errors.New("temporarily unavailable")
	svc.SetLocalUserRepository(completionOwnerLookupError{transient})
	allowed, err := svc.AuthorizeSessionCompletion(ctx, string(local.ID), "token")
	require.ErrorIs(t, err, transient)
	require.False(t, allowed)
}

type completionKeys struct{ *fakePersonalRepo }

func (r completionKeys) FindBySecret(_ context.Context, secret string) (*entities.PersonalAPIKey, error) {
	for _, key := range r.keys {
		if key.APIKey() == secret {
			return key, nil
		}
	}
	return nil, entities.ErrPersonalAPIKeyNotFound
}

func TestSessionCompletionMigratedPersonalKeyRotation(t *testing.T) {
	ctx := t.Context()
	token := completionToken(apitoken.MigrationTokenID("personal-alice"), "alice")
	repo := newMemTokenRepo()
	require.NoError(t, repo.Create(ctx, token))
	keys := completionKeys{newFakePersonalRepo()}
	svc := NewSimpleAuthService()
	svc.SetPersonalAPIKeyLookup(keys)
	svc.SetAPITokenRepository(repo)
	check := func(want bool) {
		t.Helper()
		allowed, err := svc.AuthorizeSessionCompletion(ctx, "alice", token.ID())
		require.NoError(t, err)
		require.Equal(t, want, allowed)
	}
	require.NoError(t, keys.Save(ctx, entities.NewPersonalAPIKey("alice", token.Secret())))
	check(true)
	require.NoError(t, keys.Save(ctx, entities.NewPersonalAPIKey("alice", "new-key")))
	check(false)
	require.NoError(t, keys.Delete(ctx, "alice"))
	check(false)
}
