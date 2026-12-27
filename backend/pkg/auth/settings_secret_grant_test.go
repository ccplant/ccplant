package auth

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSettingsSecretGrant(t *testing.T) {
	for _, op := range entities.SettingsSecretPermissions() {
		id := "secret"
		if op == entities.PermissionSettingsSecretList {
			id = ""
		}
		for _, tc := range []struct {
			owner                  string
			admin, teamOnly, allow bool
		}{
			{"alice", false, false, true}, {"alice", false, true, false}, {"bob", true, false, false},
			{"org/team", false, true, true}, {"org/team", false, false, true}, {"org/other", false, false, false},
			{"org/other", true, false, true}, {"base", false, false, false}, {"base", true, false, true},
		} {
			principal := authzscope.Principal{ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/team"}, Admin: tc.admin}
			request := func() context.Context {
				return withScopedAuthenticatedPrincipal(context.Background(), principal, tc.teamOnly, op)
			}
			ctx, cancel := context.WithCancel(request())
			grant, ok := AuthorizeSettingsSecret(ctx, tc.owner, id, op)
			require.Equal(t, tc.allow, ok, "%s %s", tc.owner, op)
			require.Equal(t, tc.allow, grant.Matches(ctx, tc.owner, id, op))
			require.False(t, grant.Matches(request(), tc.owner, id, op))
			require.False(t, grant.Matches(ctx, tc.owner, "other", op))
			require.False(t, grant.Matches(ctx, "other", id, op))
			for _, other := range entities.SettingsSecretPermissions() {
				if op != other {
					require.False(t, grant.Matches(ctx, tc.owner, id, other))
				}
			}
			cancel()
			require.False(t, grant.Matches(ctx, tc.owner, id, op))
			_, ok = AuthorizeSettingsSecret(withAuthenticatedPrincipal(context.Background(), principal, entities.PermissionSessionCreate, entities.PermissionSessionRead), tc.owner, id, op)
			require.False(t, ok)
		}
	}
}

func TestSettingsSecretMutation(t *testing.T) {
	identity := authzscope.Principal{ActorID: "alice", UserID: "alice"}
	ctx := withAuthenticatedPrincipal(context.Background(), identity, entities.PermissionSettingsSecretUpdate, entities.PermissionSettingsSecretDelete)
	settings := entities.NewSettings("alice")
	old := entities.SecretSetting{ID: "id", Version: 1, CreatedAt: time.Now(), Values: map[string]string{"a": "fixture"}}
	settings.SetSecretSettings([]entities.SecretSetting{old})
	grant, ok := AuthorizeSettingsSecret(ctx, "alice", "id", entities.PermissionSettingsSecretUpdate)
	require.True(t, ok)
	mutation := grant.Observe(old)
	next := old
	next.Version++
	next.Values = nil
	require.True(t, mutation.Apply(ctx, settings, next))
	require.Equal(t, old.Values, settings.SecretSettings()[0].Values)
	require.False(t, mutation.Apply(ctx, settings, next))
	recreated := old
	recreated.CreatedAt = old.CreatedAt.Add(time.Second)
	settings.SetSecretSettings([]entities.SecretSetting{recreated})
	require.False(t, mutation.Apply(ctx, settings, next))
	del, _ := AuthorizeSettingsSecret(ctx, "alice", "id", entities.PermissionSettingsSecretDelete)
	require.False(t, del.Observe(recreated).Apply(ctx, settings, recreated))
}
