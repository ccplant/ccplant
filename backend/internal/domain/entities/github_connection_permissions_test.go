package entities

import (
	"slices"
	"testing"
)

// Exhaustively compare the migration against the former exact permission
// check and administrator-role override for each GitHub operation.
func TestGitHubConnectionLegacyPermissionModel(t *testing.T) {
	bits := []Permission{PermissionSessionRead, PermissionSessionCreate, PermissionAdmin, "*"}
	for mask := 0; mask < 1<<len(bits); mask++ {
		var old []Permission
		for bit, permission := range bits {
			if mask&(1<<bit) != 0 {
				old = append(old, permission)
			}
		}
		for _, adminRole := range []bool{false, true} {
			migrated := InheritLegacyGitHubConnectionPermissions(old, adminRole)
			if !slices.Equal(migrated, InheritLegacyGitHubConnectionPermissions(migrated, adminRole)) {
				t.Fatalf("permissions %v, adminRole %t: migration was not idempotent", old, adminRole)
			}
			for operation, legacy := range githubConnectionLegacyPermissions {
				want := adminRole || slices.Contains(old, legacy)
				user := NewUser("actor", UserTypeRegular, "actor")
				user.SetPermissions(migrated)
				user.MarkNamedAPIToken()
				if adminRole {
					if err := user.SetRoles([]Role{RoleAdmin}); err != nil {
						t.Fatal(err)
					}
				}
				if got := user.HasPermission(operation); got != want {
					t.Errorf("permissions %v, adminRole %t, operation %s: got %t, want %t", old, adminRole, operation, got, want)
				}
				user.SetPermissions(old)
				if user.HasPermission(operation) {
					t.Errorf("new token with old permissions %v was allowed %s", old, operation)
				}
			}
		}
	}
}

func TestGitHubConnectionMigrationIgnoresPreviouslyUnusedPermission(t *testing.T) {
	permissions := []Permission{PermissionGitHubListAvailable, PermissionGitHubIdentityUnlink}
	if got := InheritLegacyGitHubConnectionPermissions(permissions, false); len(got) != 0 {
		t.Fatalf("previously unused permissions were preserved: %v", got)
	}
}
