package settingsaccess

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestSettingsServiceGrants(t *testing.T) {
	ctx := t.Context()
	require.False(t, Allows(ctx, "alice"))
	require.False(t, List(ctx))
	for _, bind := range []func(context.Context, string) context.Context{Launch, Slack, Profile, Secret} {
		grant := bind(ctx, "alice")
		require.True(t, Allows(grant, "alice"))
		require.False(t, Allows(grant, "bob"))
		require.False(t, Allows(grant, "base"))
		require.False(t, List(grant))
		cancelled, cancel := context.WithCancel(grant)
		cancel()
		require.False(t, Allows(cancelled, "alice"))
	}
	require.False(t, Allows(Launch(ctx, "base"), "base"))
	require.True(t, Allows(Base(ctx), "base"))
	require.False(t, Allows(Base(ctx), "alice"))
	s := entities.NewSettings("alice")
	s.SetSlackIdentity(&entities.SlackMemberIdentity{MemberID: "member"})
	s.SetSlackChallenge(&entities.SlackIdentityChallenge{Lookup: "challenge"})
	s.SetExternalSessionManagers([]entities.ExternalSessionManagerEntry{{ID: "manager"}})
	s.SetSecretSettings([]entities.SecretSetting{{ID: "unrelated"}})
	for _, index := range []context.Context{HomeIndex(ctx), ManagerIndex(ctx), ChallengeIndex(ctx)} {
		require.True(t, List(index))
		require.True(t, Allows(index, "alice"))
		require.False(t, Allows(index, ""))
		got := ProjectIndex(index, s)
		require.Empty(t, got.SecretSettings())
		r := index.Value(key{}).(read)
		require.Equal(t, r.purpose == homeIndex, got.SlackIdentity() != nil)
		require.Equal(t, r.purpose == challengeIndex, got.SlackChallenge() != nil)
		require.Equal(t, r.purpose == managerIndex, len(got.ExternalSessionManagers()) > 0)
		require.Equal(t, r.purpose == managerIndex, Allows(index, "base"))
	}
}
