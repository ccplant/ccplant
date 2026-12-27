package entities

import "testing"

func TestWorkspacePermissionsRequireExplicitGrant(t *testing.T) {
	for _, legacy := range [][]Permission{nil, {PermissionSessionRead}, {PermissionSessionCreate}} {
		user := NewUser("alice", UserTypeRegular, "alice")
		user.SetPermissions(legacy)
		for _, permission := range WorkspacePermissions() {
			if user.HasPermission(permission) {
				t.Fatalf("%v granted %s", legacy, permission)
			}
		}
		user.MarkNamedAPIToken()
		user.SetPermissions(InheritLegacyWorkspacePermissions(legacy))
		for _, permission := range WorkspacePermissions() {
			want := permission != PermissionWorkspaceImport && permission != PermissionWorkspaceUse || len(legacy) > 0 && legacy[0] == PermissionSessionCreate
			if user.HasPermission(permission) != want {
				t.Fatalf("restored %v: %s want %t", legacy, permission, want)
			}
		}
	}
}

func TestWorkspaceLegacyIgnoresUnknownFutureGrants(t *testing.T) {
	user := NewUser("alice", UserTypeRegular, "alice")
	user.MarkNamedAPIToken()
	user.SetPermissions(InheritLegacyWorkspacePermissions([]Permission{PermissionSessionRead, PermissionWorkspaceUse, PermissionWorkspaceImport}))
	if user.HasPermission(PermissionWorkspaceUse) || user.HasPermission(PermissionWorkspaceImport) {
		t.Fatal("old read-only token gained session launch or import")
	}
}
