package entities

import "testing"

func TestProfilePermissionAssignment(t *testing.T) {
	for _, user := range []*User{
		NewUser("alice", UserTypeRegular, "alice"),
		NewGitHubUser("alice", "alice", "", nil),
		NewServiceAccountUser("svc", "team", []Permission{PermissionSessionCreate, PermissionSessionRead}),
	} {
		if !user.HasPermission(PermissionProfileRead) || !user.HasPermission(PermissionProfileSecretDetach) || user.HasPermission(PermissionProfileTransfer) {
			t.Fatal("incorrect account defaults")
		}
		user.RemovePermission(PermissionSessionRead)
		if user.HasPermission(PermissionProfileRead) {
			t.Fatal("stale account defaults")
		}
		user.AddPermission(PermissionSessionRead)
		if !user.HasPermission(PermissionProfileRead) {
			t.Fatal("missing account default")
		}
		user.MarkNamedAPIToken()
		user.SetPermissions([]Permission{PermissionSessionRead, PermissionSessionCreate})
		user.AddPermission(PermissionProfileCopy)
		for _, p := range ProfilePermissions() {
			if user.HasPermission(p) != (p == PermissionProfileCopy) {
				t.Fatalf("unexpected named token access for %s", p)
			}
		}
	}
}
