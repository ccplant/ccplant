package entities

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettingsNamedTokenDefaults(t *testing.T) {
	for _, admin := range []bool{false, true} {
		u := NewUser("alice", UserTypeRegular, "alice")
		if admin {
			require.NoError(t, u.SetRoles([]Role{RoleAdmin}))
		}
		u.SetPermissions([]Permission{PermissionSessionRead, PermissionSessionCreate})
		for _, op := range SettingsPermissions() {
			require.True(t, u.HasPermission(op))
		}
		u.MarkNamedAPIToken()
		for _, op := range SettingsPermissions() {
			require.False(t, u.HasPermission(op))
		}
		u.SetPermissions([]Permission{PermissionSettingsRead})
		for _, op := range SettingsPermissions() {
			require.Equal(t, op == PermissionSettingsRead, u.HasPermission(op))
		}
	}
}
