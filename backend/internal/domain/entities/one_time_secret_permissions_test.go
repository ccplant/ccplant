package entities

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOneTimeSecretDelegation(t *testing.T) {
	for _, op := range OneTimeSecretPermissions() {
		for _, permissions := range [][]Permission{{PermissionAdmin}, {PermissionSessionRead, PermissionSessionCreate}, SessionSecretPermissions(), {op}} {
			user := NewUser("owner", UserTypeRegular, "owner")
			user.SetPermissions(permissions)
			user.MarkNamedAPIToken()
			token := NewAPIToken("id", "fixture", "prefix", "test", APITokenScopeUser, "owner", "", permissions, nil, "owner")
			want := permissions[0] == op
			require.Equal(t, want, token.HasPermission(op))
			require.Equal(t, want, user.HasPermission(op))
			require.Equal(t, want, user.TokenDelegationCheck()(op))
		}
	}
}
